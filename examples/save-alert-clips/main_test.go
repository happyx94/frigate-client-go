package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

var now = time.Unix(1798618502, 0)

type review struct {
	ID        string   `json:"id"`
	Camera    string   `json:"camera"`
	StartTime float64  `json:"start_time"`
	EndTime   *float64 `json:"end_time"`
	Severity  string   `json:"severity"`
}

// alert started startAgo seconds before now and ended endAgo seconds before now; endAgo < 0 means
// still going.
func alert(id, camera string, startAgo, endAgo float64) review {
	r := review{ID: id, Camera: camera, StartTime: float64(now.Unix()) - startAgo, Severity: "alert"}
	if endAgo >= 0 {
		e := float64(now.Unix()) - endAgo
		r.EndTime = &e
	}
	return r
}

type fakeFrigate struct {
	mu        sync.Mutex
	reviews   []review
	clip      map[string]int // id -> status; 0 is a good clip, -1 breaks off mid-stream
	clipHits  []string
	clipPaths []string
	marked    [][]string
	markCode  int
	lastQuery string
	onClip    func()
}

func (f *fakeFrigate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/api/review":
		f.lastQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(f.reviews)
	case strings.HasSuffix(r.URL.Path, "/clip.mp4") && strings.Contains(r.URL.Path, "/start/"):
		// /api/{camera}/start/{start}/end/{end}/clip.mp4: the recordings route every Frigate version has
		f.clipPaths = append(f.clipPaths, r.URL.EscapedPath())
		id := f.reviewFor(r.URL.Path)
		if id == "" {
			// a path or time format bug must fail the run, not pass as "no recording"
			http.Error(w, "unexpected clip path", http.StatusTeapot)
			return
		}
		f.clipHits = append(f.clipHits, id)
		if f.onClip != nil {
			f.onClip()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch code := f.clip[id]; code {
		case -2: // Frigate 0.15 and 0.16 with nothing recorded
		case -3: // Frigate 0.14 with nothing recorded
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"success":false,"message":"Could not create clip from recordings"}`))
		case 0:
			_, _ = w.Write([]byte("MP4:" + id))
		case -1:
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte("MP4"))
		default:
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"success":false,"message":"No recordings found"}`))
		}
	case r.URL.Path == "/api/reviews/viewed" && r.Method == http.MethodPost:
		var body struct {
			IDs []string `json:"ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if f.markCode != 0 {
			w.WriteHeader(f.markCode)
			_, _ = w.Write([]byte(`{"success":false,"message":"forbidden"}`))
			return
		}
		f.marked = append(f.marked, body.IDs)
		_, _ = w.Write([]byte(`{"success":true}`))
	default:
		http.NotFound(w, r)
	}
}

var wholeSeconds = regexp.MustCompile(`^[0-9]+$`)

// reviewFor finds the alert whose camera is in a recordings clip path, with its start and end
// widened to whole seconds. Frigate 0.14 only routes two whole times or two with a decimal point;
// the example always sends whole ones, so anything else is refused here.
func (f *fakeFrigate) reviewFor(path string) string {
	parts := strings.Split(strings.TrimPrefix(path, "/api/"), "/")
	if len(parts) != 6 || parts[1] != "start" || parts[3] != "end" ||
		!wholeSeconds.MatchString(parts[2]) || !wholeSeconds.MatchString(parts[4]) {
		return ""
	}
	s, err1 := strconv.ParseFloat(parts[2], 64)
	e, err2 := strconv.ParseFloat(parts[4], 64)
	if err1 != nil || err2 != nil {
		return ""
	}
	for _, r := range f.reviews {
		if r.Camera == parts[0] && r.EndTime != nil && math.Floor(r.StartTime) == s && math.Ceil(*r.EndTime) == e {
			return r.ID
		}
	}
	return ""
}

func setup(t *testing.T) (*fakeFrigate, *frigate.Client, string) {
	t.Helper()
	ff := &fakeFrigate{clip: map[string]int{}}
	s := httptest.NewServer(ff)
	t.Cleanup(s.Close)
	c, err := frigate.New(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	return ff, c, filepath.Join(t.TempDir(), "clips")
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func TestSavesFinishedAlertsAndSkipsExisting(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{alert("1798618000.5-abc", "front_door", 502, 300)}
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Saved, ",") != "1798618000.5-abc" {
		t.Fatalf("saved %v", res.Saved)
	}
	if !strings.Contains(ff.lastQuery, "severity=alert") || !strings.Contains(ff.lastQuery, "limit=1000") {
		t.Errorf("query %q", ff.lastQuery)
	}
	want := "front_door_2026-12-30T08-06-40Z_1798618000.5-abc.mp4"
	got := files(t, dir)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("files %v, want [%s]", got, want)
	}
	b, _ := os.ReadFile(filepath.Join(dir, want))
	if string(b) != "MP4:1798618000.5-abc" {
		t.Errorf("content %q", b)
	}

	res, err = SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil || len(res.Saved) != 0 || len(res.Skipped) != 1 || len(ff.clipHits) != 1 {
		t.Fatalf("second run: %+v, %v, %d downloads", res, err, len(ff.clipHits))
	}
}

func TestLeavesOngoingAndJustEndedAlerts(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{
		alert("going", "cam", 30, -1),
		alert("just-ended", "cam", 60, 10),
		alert("settled", "cam", 400, 121),
	}
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ff.clipHits, ",") != "settled" || strings.Join(res.Saved, ",") != "settled" {
		t.Fatalf("downloaded %v, saved %v; want only settled", ff.clipHits, res.Saved)
	}
}

func TestNoRecordingIsNotAFailure(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{alert("a", "cam", 600, 300)}
	ff.clip["a"] = http.StatusBadRequest
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.NoRecording) != 1 || len(res.Failed) != 0 {
		t.Fatalf("%+v", res)
	}
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("files left: %v", got)
	}
}

func TestFailedDownloadLeavesNoFile(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{alert("cut", "cam", 600, 300), alert("err", "cam", 900, 800), alert("lost", "cam", 1000, 950)}
	ff.clip["cut"] = -1
	ff.clip["err"] = http.StatusInternalServerError
	// no Frigate version answers 404 for an empty range: a wrong URL or proxy, so a failure
	ff.clip["lost"] = http.StatusNotFound
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) != 3 || len(res.Saved) != 0 || len(res.NoRecording) != 0 {
		t.Fatalf("%+v", res)
	}
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("files left: %v", got)
	}
}

func TestMarkReviewed(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{alert("a", "cam", 600, 300), alert("b", "cam", 900, 800)}
	ff.clip["b"] = http.StatusBadRequest
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now, MarkReviewed: true})
	if err != nil || res.MarkErr != nil {
		t.Fatal(err, res.MarkErr)
	}
	if len(ff.marked) != 1 || strings.Join(ff.marked[0], ",") != "a" {
		t.Fatalf("marked %v, want [[a]]", ff.marked)
	}

	// nothing new saved: no request at all, since an empty list is an error
	if _, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now, MarkReviewed: true}); err != nil {
		t.Fatal(err)
	}
	if len(ff.marked) != 1 {
		t.Errorf("marked again: %v", ff.marked)
	}
}

func TestMarkFailureIsReportedNotFatal(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{alert("a", "cam", 600, 300)}
	ff.markCode = http.StatusForbidden
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now, MarkReviewed: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.MarkErr == nil || len(res.Saved) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestNoMarkWithoutFlag(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{alert("a", "cam", 600, 300)}
	if _, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now}); err != nil {
		t.Fatal(err)
	}
	if len(ff.marked) != 0 {
		t.Errorf("marked %v without the flag", ff.marked)
	}
}

func TestTruncatedAtLimit(t *testing.T) {
	ff, c, dir := setup(t)
	for i := 0; i < limit; i++ {
		ff.reviews = append(ff.reviews, alert("x", "cam", 60, -1)) // all ongoing, nothing downloaded
	}
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil || !res.Truncated {
		t.Fatalf("truncated %v, err %v", res.Truncated, err)
	}
	ff.reviews = ff.reviews[1:]
	res, err = SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil || res.Truncated {
		t.Fatalf("%d alerts: truncated %v, err %v", limit-1, res.Truncated, err)
	}
}

func TestStalePartFileIsReplaced(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{alert("1798618000.5-abc", "front_door", 502, 300)}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dir, "front_door_2026-12-30T08-06-40Z_1798618000.5-abc.mp4")
	if err := os.WriteFile(final+".part", []byte("left over from a crash, longer than the clip"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil || len(res.Saved) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	b, _ := os.ReadFile(final)
	if string(b) != "MP4:1798618000.5-abc" {
		t.Errorf("content %q", b)
	}
	if got := files(t, dir); len(got) != 1 {
		t.Errorf("files %v, want only the clip", got)
	}
}

func TestCancelMidRun(t *testing.T) {
	ff, c, dir := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ff.reviews = []review{alert("a", "cam", 600, 300), alert("b", "cam", 900, 800)}
	ff.onClip = cancel
	res, err := SaveAlertClips(ctx, c, dir, Options{Now: now, MarkReviewed: true})
	if err == nil || res == nil {
		t.Fatalf("res %v, err %v; want a partial result and the context error", res, err)
	}
	if len(res.Failed) != 0 || len(res.Saved) != 0 || len(ff.clipHits) != 1 || len(ff.marked) != 0 {
		t.Errorf("%+v, %d downloads, marked %v", res, len(ff.clipHits), ff.marked)
	}
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("files left: %v", got)
	}
}

func TestFileNameIsSafe(t *testing.T) {
	ts := frigate.Timestamp(1798618502.123)
	r := &frigate.ReviewSegment{ID: "1798618502.123-a/b:c", Camera: "front door", StartTime: ts}
	if got, want := fileName(r), "front_door_2026-12-30T08-15-02Z_1798618502.123-a_b_c.mp4"; got != want {
		t.Errorf("fileName = %q, want %q", got, want)
	}
}

func TestCutsClipFromRecordingsOfEachAlertsCamera(t *testing.T) {
	ff, c, dir := setup(t)
	side := alert("side", "side yard", 600-0.123456, 590.25)
	zero := alert("zero", "front_door", 500, 500)
	ff.reviews = []review{side, zero}
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Saved, ",") != "side" || strings.Join(res.NoRecording, ",") != "zero" || len(res.Failed) != 0 {
		t.Fatalf("saved %v, no recording %v, failed %v", res.Saved, res.NoRecording, res.Failed)
	}
	// whole seconds, widened outward, so Frigate 0.14 takes the path
	want := fmt.Sprintf("/api/side%%20yard/start/%d/end/%d/clip.mp4", now.Unix()-600, now.Unix()-590)
	if len(ff.clipPaths) != 1 || ff.clipPaths[0] != want {
		t.Fatalf("clip requests %v, want [%s]", ff.clipPaths, want)
	}
}

func TestOlderFrigateEmptyRangeIsNoRecording(t *testing.T) {
	ff, c, dir := setup(t)
	ff.reviews = []review{alert("v15", "front_door", 600, 590), alert("v14", "front_door", 500, 490), alert("broke", "front_door", 400, 390)}
	ff.clip["v15"], ff.clip["v14"], ff.clip["broke"] = -2, -3, http.StatusInternalServerError
	res, err := SaveAlertClips(context.Background(), c, dir, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Saved) != 0 || strings.Join(res.NoRecording, ",") != "v15,v14" || len(res.Failed) != 1 || res.Failed[0].ID != "broke" {
		t.Fatalf("saved %v, no recording %v, failed %v", res.Saved, res.NoRecording, res.Failed)
	}
	if got := files(t, dir); len(got) != 0 {
		t.Fatalf("files left: %v", got)
	}
}
