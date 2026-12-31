// Command save-alert-clips saves the MP4 of every alert from the last day to a folder, one file per
// alert. Files already there are skipped, so it can run from cron to keep a copy of alerts off the
// Frigate box.
//
//	FRIGATE_URL=http://frigate.local:5000 go run ./examples/save-alert-clips ./clips
//	FRIGATE_URL=... go run ./examples/save-alert-clips -hours 6 -camera front_door -mark-reviewed ./clips
//
// Flags go before the folder. -camera can be given more than once. FRIGATE_USER and FRIGATE_PASSWORD
// log in on the authenticated port (8971). Go won't accept the self-signed certificate Frigate makes,
// so give Frigate a real one, or use port 5000 on a network you trust. -mark-reviewed marks each
// saved alert as reviewed for the user the program logs in as. Alerts still going, or over for less
// than 2 minutes (Frigate may not have written the last seconds yet), are left for the next run. Times in file names are UTC. Don't run two
// copies on the same folder at once.
//
// Clips are cut from the camera's recordings for the alert's time span, so this works on Frigate 0.14
// and later (the review clip route only arrived in 0.18). The span is widened to whole seconds, which
// every version accepts, and the clip starts at the keyframe at or before it, so clips can run a second
// or two long. When nothing was recorded, 0.17 and later answer 400, 0.14 answers 500 and 0.15 and
// 0.16 send an empty file; all three count as no recording. Anything else, 404 included, is a failure.
//
// It exits 1 if a clip failed to download or the marks failed, and 2 for bad arguments. Alerts with no
// recording (recording off for that camera, or already deleted) are counted but don't fail the run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

const (
	limit    = 1000
	settle   = 2 * time.Minute
	maxHours = 24 * 366
)

// Options tune [SaveAlertClips].
type Options struct {
	Hours        float64 // how far back to look; 0 means 24
	Cameras      []string
	MarkReviewed bool
	Now          time.Time // zero means time.Now()
}

// Failure is one alert whose clip could not be saved.
type Failure struct {
	ID  string
	Err error
}

// Result says what [SaveAlertClips] did with each alert it looked at.
type Result struct {
	Saved       []string
	Skipped     []string // file already there
	NoRecording []string
	Failed      []Failure
	Truncated   bool  // Frigate returned the limit, so older alerts in the window were not looked at
	MarkErr     error // marking the saved alerts reviewed failed
}

// SaveAlertClips downloads the clip of each finished alert in the window into dir. An error is
// returned only when dir can't be made or the alerts can't be listed; problems with single alerts are
// in the Result.
func SaveAlertClips(ctx context.Context, c *frigate.Client, dir string, opt Options) (*Result, error) {
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	hours := opt.Hours
	if hours <= 0 {
		hours = 24
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	alerts, err := c.Reviews(ctx, frigate.ReviewsQuery{
		Severity: frigate.SeverityAlert,
		Cameras:  opt.Cameras,
		After:    now.Add(-time.Duration(hours * float64(time.Hour))),
		Limit:    limit,
	})
	if err != nil {
		return nil, err
	}
	out := &Result{Truncated: len(alerts) >= limit}
	ready := frigate.TimestampOf(now.Add(-settle))
	for i := range alerts {
		r := &alerts[i]
		if r.InProgress() || *r.EndTime > ready {
			continue
		}
		if !r.EndTime.Time().After(r.StartTime.Time()) {
			out.NoRecording = append(out.NoRecording, r.ID) // zero length, nothing to cut
			continue
		}
		file := filepath.Join(dir, fileName(r))
		if _, err := os.Stat(file); err == nil {
			out.Skipped = append(out.Skipped, r.ID)
			continue
		}
		err := download(ctx, c, r, file)
		var ae *frigate.APIError
		switch {
		case err == nil:
			out.Saved = append(out.Saved, r.ID)
		case errors.Is(err, errEmptyClip), errors.As(err, &ae) && noRecording(ae):
			// no recording covers the alert (recording off, or already deleted)
			out.NoRecording = append(out.NoRecording, r.ID)
		case ctx.Err() != nil:
			return out, ctx.Err() // stopped, not a failure of this clip
		default:
			out.Failed = append(out.Failed, Failure{ID: r.ID, Err: err})
		}
	}
	if opt.MarkReviewed && len(out.Saved) > 0 {
		out.MarkErr = c.MarkReviewed(ctx, out.Saved...)
	}
	return out, nil
}

// errEmptyClip is what Frigate 0.15 and 0.16 send when nothing was recorded: a 200 with no body.
var errEmptyClip = errors.New("empty clip")

// noRecording reports whether Frigate's answer means nothing was recorded: 400, or the 500 that
// Frigate 0.14 sends. No version answers 404 for an empty range, so a 404 (a wrong URL or a proxy in
// the way) is a failure.
func noRecording(ae *frigate.APIError) bool {
	switch ae.StatusCode {
	case http.StatusBadRequest:
		return true
	case http.StatusInternalServerError:
		return strings.Contains(ae.Message, "Could not create clip") || strings.Contains(string(ae.Body), "Could not create clip")
	}
	return false
}

// download writes the clip to file+".part" and renames it when complete, so a cut-off download never
// sits under the final name.
func download(ctx context.Context, c *frigate.Client, r *frigate.ReviewSegment, file string) error {
	// Whole seconds, widened outward. Frigate 0.14 only takes two whole times or two with a decimal
	// point, and whole ones work on every version.
	start := time.Unix(int64(math.Floor(float64(r.StartTime))), 0)
	end := time.Unix(int64(math.Ceil(float64(*r.EndTime))), 0)
	body, err := c.RecordingClip(ctx, r.Camera, start, end)
	if err != nil {
		return err
	}
	defer body.Close()
	part := file + ".part"
	f, err := os.Create(part)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n == 0 {
		err = errEmptyClip
	}
	if err == nil {
		err = os.Rename(part, file)
	}
	if err != nil {
		os.Remove(part)
	}
	return err
}

var unsafeChars = regexp.MustCompile(`[^\w.-]`)

// fileName is like front_door_2026-12-30T08-15-02Z_1798618502.123-abc123.mp4, so files sort by
// camera, then time.
func fileName(r *frigate.ReviewSegment) string {
	when := r.StartTime.Time().UTC().Format("2006-01-02T15-04-05Z")
	return unsafeChars.ReplaceAllString(r.Camera, "_") + "_" + when + "_" + unsafeChars.ReplaceAllString(r.ID, "_") + ".mp4"
}

type cameraFlags []string

func (c *cameraFlags) String() string     { return strings.Join(*c, ",") }
func (c *cameraFlags) Set(v string) error { *c = append(*c, v); return nil }

func main() {
	fs := flag.NewFlagSet("save-alert-clips", flag.ContinueOnError)
	hours := fs.Float64("hours", 24, "how many hours back to look")
	var cameras cameraFlags
	fs.Var(&cameras, "camera", "only this camera (repeatable)")
	mark := fs.Bool("mark-reviewed", false, "mark each saved alert as reviewed")
	usage := "usage: FRIGATE_URL=... save-alert-clips [-hours 24] [-camera NAME] [-mark-reviewed] DIR\n-hours can be at most 8784 (a year)"
	fs.Usage = func() { fmt.Fprintln(os.Stderr, usage); fs.PrintDefaults() }
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(2)
	}
	furl := os.Getenv("FRIGATE_URL")
	if furl == "" || fs.NArg() != 1 || !(*hours > 0) || *hours > maxHours {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	var opts []frigate.Option
	if u := os.Getenv("FRIGATE_USER"); u != "" {
		opts = append(opts, frigate.WithLogin(u, os.Getenv("FRIGATE_PASSWORD")))
	}
	c, err := frigate.New(furl, opts...)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := SaveAlertClips(ctx, c, fs.Arg(0), Options{Hours: *hours, Cameras: cameras, MarkReviewed: *mark})
	if err != nil && res == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, id := range res.NoRecording {
		fmt.Printf("%s: no recording\n", id)
	}
	for _, f := range res.Failed {
		fmt.Fprintf(os.Stderr, "%s: %v\n", f.ID, f.Err)
	}
	if res.Truncated {
		fmt.Fprintf(os.Stderr, "more than %d alerts, the oldest were not looked at; use a smaller -hours\n", limit)
	}
	if res.MarkErr != nil {
		fmt.Fprintf(os.Stderr, "marking reviewed failed: %v\n", res.MarkErr)
	}
	fmt.Printf("saved %d, already there %d, no recording %d, failed %d\n",
		len(res.Saved), len(res.Skipped), len(res.NoRecording), len(res.Failed))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if err != nil || len(res.Failed) > 0 || res.MarkErr != nil {
		os.Exit(1)
	}
}
