// Command alerts-to-ntfy sends a push notification through ntfy (https://ntfy.sh) for each new
// Frigate alert, with the snapshot attached. It polls the REST API, so it needs no MQTT broker.
//
//	FRIGATE_URL=http://frigate.local:5000 NTFY_URL=https://ntfy.sh/my-cameras go run ./examples/alerts-to-ntfy
//
// Optional:
//
//	FRIGATE_USER, FRIGATE_PASSWORD  for the authenticated port (8971). Go won't accept the self-signed
//	                                certificate Frigate makes, so give Frigate a real one, or use port
//	                                5000 on a network you trust.
//	NTFY_TOKEN                      access token, if the ntfy topic needs one
//	FRIGATE_PUBLIC_URL              where tapping the notification goes, e.g. https://nvr.example.com
//	CAMERAS                         comma separated, default all
//	POLL_SECONDS                    default 15
//
// The ntfy server needs attachments turned on (ntfy.sh has them). If it refuses the upload, the
// notification goes out without the picture. Alerts that were already there at start are skipped.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

// Ntfy is where notifications go.
type Ntfy struct {
	URL    string // topic URL, e.g. https://ntfy.sh/my-cameras
	Token  string
	Client *http.Client // nil means http.DefaultClient
}

// Options tune [NotifyNewAlerts].
type Options struct {
	Cameras   []string
	PublicURL string        // Frigate address for the click link; empty means no link
	Window    time.Duration // how far back to look; 0 means one hour
	Now       time.Time     // zero means time.Now()
}

func (o Options) window() time.Duration {
	if o.Window > 0 {
		return o.Window
	}
	return time.Hour
}

func (o Options) now() time.Time {
	if o.Now.IsZero() {
		return time.Now()
	}
	return o.Now
}

const pageLimit = 100

// NotifyNewAlerts sends one notification for each alert not in seen, and adds it there. Alerts that
// started before the window are ignored and dropped from seen. It returns the IDs it sent. On an
// error the alerts sent so far are already in seen, so the next call doesn't send them again.
func NotifyNewAlerts(ctx context.Context, c *frigate.Client, n Ntfy, seen map[string]frigate.Timestamp, opt Options) ([]string, error) {
	after := opt.now().Add(-opt.window())
	cut := frigate.TimestampOf(after)
	for id, start := range seen {
		if start < cut {
			delete(seen, id)
		}
	}
	alerts, err := c.Reviews(ctx, frigate.ReviewsQuery{Severity: frigate.SeverityAlert, Cameras: opt.Cameras, After: after, Limit: pageLimit})
	if err != nil {
		return nil, err
	}
	var sent []string
	// Frigate returns newest first; go oldest first so notifications arrive in order.
	for i := len(alerts) - 1; i >= 0; i-- {
		r := &alerts[i]
		if _, ok := seen[r.ID]; ok || r.StartTime < cut {
			continue
		}
		if err := send(ctx, c, n, r, opt.PublicURL); err != nil {
			return sent, fmt.Errorf("%s: %w", r.ID, err)
		}
		seen[r.ID] = r.StartTime
		sent = append(sent, r.ID)
	}
	return sent, nil
}

func send(ctx context.Context, c *frigate.Client, n Ntfy, r *frigate.ReviewSegment, publicURL string) error {
	// sub labels are recognized faces or plates, when Frigate has them
	var what []string
	seenName := map[string]bool{}
	for _, list := range [][]string{r.Data.SubLabels, r.Data.Objects, r.Data.Audio} {
		for _, s := range list {
			if s != "" && !seenName[s] {
				seenName[s] = true
				what = append(what, s)
			}
		}
	}
	objects := "Alert"
	if len(what) > 0 {
		objects = strings.Join(what, ", ")
	}
	message := "Detected on " + r.Camera
	if len(r.Data.Zones) > 0 {
		message = "Zones: " + strings.Join(r.Data.Zones, ", ")
	}
	h := http.Header{}
	h.Set("Title", header(objects+" on "+r.Camera))
	if n.Token != "" {
		h.Set("Authorization", "Bearer "+n.Token)
	}
	if publicURL != "" {
		// Frigate's own notifications open this page
		h.Set("Click", strings.TrimRight(publicURL, "/")+"/review?id="+url.QueryEscape(r.ID))
	}

	var jpg []byte
	if len(r.Data.Detections) > 0 {
		b, err := c.EventSnapshot(ctx, r.Data.Detections[0], &frigate.SnapshotOptions{Height: 480})
		switch {
		case err == nil:
			jpg = b
		case ctx.Err() != nil:
			return ctx.Err()
		case !frigate.IsNotFound(err):
			// 404 means this object has no snapshot. Anything else, send the text rather than hold up the alert.
			log.Printf("snapshot for %s: %v", r.ID, err)
		}
	}

	if len(jpg) > 0 {
		ph := h.Clone()
		ph.Set("Filename", "snapshot.jpg")
		ph.Set("Message", header(message))
		code, body, err := post(ctx, n, http.MethodPut, ph, jpg)
		if err != nil {
			return err
		}
		if code/100 == 2 {
			return nil
		}
		// 4xx: attachments off or too big, send the text alone
		if code < 400 || code >= 500 {
			return fmt.Errorf("ntfy: %d %s", code, body)
		}
	}
	code, body, err := post(ctx, n, http.MethodPost, h, []byte(message))
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return fmt.Errorf("ntfy: %d %s", code, body)
	}
	return nil
}

func post(ctx context.Context, n Ntfy, method string, h http.Header, body []byte) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, n.URL, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header = h
	hc := n.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	return resp.StatusCode, strings.TrimSpace(string(b)), nil
}

// header makes v safe for an HTTP header. Header values have to be ASCII; ntfy decodes RFC 2047, so
// non-ASCII text such as face names still works.
func header(v string) string {
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return "=?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
		}
	}
	return v
}

func main() {
	log.SetFlags(log.LstdFlags)
	furl, nurl := os.Getenv("FRIGATE_URL"), os.Getenv("NTFY_URL")
	if furl == "" || nurl == "" {
		fmt.Fprintln(os.Stderr, "set FRIGATE_URL and NTFY_URL")
		os.Exit(2)
	}
	seconds := 15
	if s := os.Getenv("POLL_SECONDS"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 {
			fmt.Fprintln(os.Stderr, "POLL_SECONDS must be a whole number, 1 or more")
			os.Exit(2)
		}
		seconds = v
	}
	// a stalled connection must not stop the notifier for good
	opts := []frigate.Option{frigate.WithHTTPClient(&http.Client{Timeout: 30 * time.Second})}
	if u := os.Getenv("FRIGATE_USER"); u != "" {
		opts = append(opts, frigate.WithLogin(u, os.Getenv("FRIGATE_PASSWORD")))
	}
	c, err := frigate.New(furl, opts...)
	if err != nil {
		log.Fatal(err)
	}
	n := Ntfy{URL: nurl, Token: os.Getenv("NTFY_TOKEN"), Client: &http.Client{Timeout: 60 * time.Second}}
	var cameras []string
	if s := os.Getenv("CAMERAS"); s != "" {
		for _, name := range strings.Split(s, ",") {
			if name = strings.TrimSpace(name); name != "" {
				cameras = append(cameras, name)
			}
		}
	}
	opt := Options{Cameras: cameras, PublicURL: os.Getenv("FRIGATE_PUBLIC_URL")}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var seen map[string]frigate.Timestamp
	tick := time.NewTicker(time.Duration(seconds) * time.Second)
	defer tick.Stop()
	for {
		if seen == nil {
			// first round that reaches Frigate: remember what is there now, send nothing
			alerts, err := c.Reviews(ctx, frigate.ReviewsQuery{Severity: frigate.SeverityAlert, Cameras: cameras, After: time.Now().Add(-time.Hour), Limit: pageLimit})
			if err != nil {
				log.Print(err) // try again next round
			} else {
				seen = map[string]frigate.Timestamp{}
				for _, r := range alerts {
					seen[r.ID] = r.StartTime
				}
				where := "all cameras"
				if len(cameras) > 0 {
					where = strings.Join(cameras, ", ")
				}
				log.Printf("watching %s, %d recent alerts skipped", where, len(seen))
			}
		} else {
			sent, err := NotifyNewAlerts(ctx, c, n, seen, opt)
			for _, id := range sent {
				log.Print("sent ", id)
			}
			if err != nil {
				log.Print(err) // try again next round
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
