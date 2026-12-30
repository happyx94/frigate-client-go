package main

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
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
	Data      struct {
		Detections []string `json:"detections"`
		Objects    []string `json:"objects"`
		SubLabels  []string `json:"sub_labels"`
		Zones      []string `json:"zones"`
		Audio      []string `json:"audio"`
	} `json:"data"`
}

func alert(id, camera string, agoSec float64) review {
	r := review{ID: id, Camera: camera, StartTime: float64(now.Unix()) - agoSec, Severity: "alert"}
	r.Data.Detections = []string{id + "-ev"}
	r.Data.Objects = []string{"person"}
	return r
}

type fakeFrigate struct {
	mu        sync.Mutex
	reviews   []review // newest first, as Frigate sends them
	snapshot  map[string]int
	lastQuery string
	snapQuery string
	onSnap    func()
}

func (f *fakeFrigate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/api/review":
		f.lastQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(f.reviews)
	case strings.HasPrefix(r.URL.Path, "/api/events/") && strings.HasSuffix(r.URL.Path, "/snapshot.jpg"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/events/"), "/snapshot.jpg")
		f.snapQuery = r.URL.RawQuery
		if f.onSnap != nil {
			f.onSnap()
		}
		if code := f.snapshot[id]; code != 0 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"success":false,"message":"nope"}`))
			return
		}
		_, _ = w.Write([]byte("JPEG:" + id))
	default:
		http.NotFound(w, r)
	}
}

type ntfyReq struct {
	Method string
	Header http.Header
	Body   string
}

type fakeNtfy struct {
	mu      sync.Mutex
	reqs    []ntfyReq
	putCode int
	code    int
}

func (n *fakeNtfy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.reqs = append(n.reqs, ntfyReq{r.Method, r.Header.Clone(), string(b)})
	switch {
	case r.Method == http.MethodPut && n.putCode != 0:
		w.WriteHeader(n.putCode)
	case n.code != 0:
		w.WriteHeader(n.code)
	}
}

func setup(t *testing.T) (*fakeFrigate, *fakeNtfy, *frigate.Client, Ntfy) {
	t.Helper()
	ff := &fakeFrigate{snapshot: map[string]int{}}
	fn := &fakeNtfy{}
	fs := httptest.NewServer(ff)
	ns := httptest.NewServer(fn)
	t.Cleanup(fs.Close)
	t.Cleanup(ns.Close)
	c, err := frigate.New(fs.URL)
	if err != nil {
		t.Fatal(err)
	}
	return ff, fn, c, Ntfy{URL: ns.URL + "/cams", Token: "tk_test"}
}

func TestSendsNewAlertsOldestFirstOnce(t *testing.T) {
	ff, fn, c, n := setup(t)
	ff.reviews = []review{alert("b", "garage", 10), alert("a", "front_door", 60)}
	seen := map[string]frigate.Timestamp{}
	opt := Options{Now: now, PublicURL: "https://nvr.example.com/"}

	sent, err := NotifyNewAlerts(context.Background(), c, n, seen, opt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(sent, ",") != "a,b" {
		t.Fatalf("sent %v, want a,b", sent)
	}
	if ff.snapQuery != "height=480" {
		t.Errorf("snapshot query %q, want height=480", ff.snapQuery)
	}
	if !strings.Contains(ff.lastQuery, "severity=alert") {
		t.Errorf("query %q has no severity=alert", ff.lastQuery)
	}
	r := fn.reqs[0]
	if r.Method != http.MethodPut || r.Body != "JPEG:a-ev" {
		t.Errorf("first request %s %q, want PUT with the snapshot", r.Method, r.Body)
	}
	for k, want := range map[string]string{
		"Title":         "person on front_door",
		"Message":       "Detected on front_door",
		"Filename":      "snapshot.jpg",
		"Authorization": "Bearer tk_test",
		"Click":         "https://nvr.example.com/review?id=a",
	} {
		if got := r.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}

	sent, err = NotifyNewAlerts(context.Background(), c, n, seen, opt)
	if err != nil || len(sent) != 0 || len(fn.reqs) != 2 {
		t.Fatalf("second round sent %v (%v), %d requests in all; want nothing new", sent, err, len(fn.reqs))
	}
}

func TestNoClickLinkWithoutPublicURL(t *testing.T) {
	ff, fn, c, n := setup(t)
	ff.reviews = []review{alert("a", "front_door", 5)}
	if _, err := NotifyNewAlerts(context.Background(), c, n, map[string]frigate.Timestamp{}, Options{Now: now}); err != nil {
		t.Fatal(err)
	}
	if v := fn.reqs[0].Header.Get("Click"); v != "" {
		t.Errorf("Click = %q, want none", v)
	}
}

func TestTitleUsesSubLabelsAudioAndZones(t *testing.T) {
	ff, fn, c, n := setup(t)
	r := alert("a", "front_door", 5)
	r.Data.SubLabels = []string{"Ana", "person"}
	r.Data.Zones = []string{"porch", "steps"}
	audio := alert("b", "yard", 4)
	audio.Data.Objects = nil
	audio.Data.Detections = nil
	audio.Data.Audio = []string{"bark"}
	ff.reviews = []review{audio, r}
	if _, err := NotifyNewAlerts(context.Background(), c, n, map[string]frigate.Timestamp{}, Options{Now: now}); err != nil {
		t.Fatal(err)
	}
	if got := fn.reqs[0].Header.Get("Title"); got != "Ana, person on front_door" {
		t.Errorf("Title = %q", got)
	}
	if got := fn.reqs[0].Header.Get("Message"); got != "Zones: porch, steps" {
		t.Errorf("Message = %q", got)
	}
	if got := fn.reqs[1]; got.Method != http.MethodPost || got.Header.Get("Title") != "bark on yard" {
		t.Errorf("audio alert: %s %q", got.Method, got.Header.Get("Title"))
	}
}

func TestNonASCIIIsEncoded(t *testing.T) {
	ff, fn, c, n := setup(t)
	r := alert("a", "front_door", 5)
	r.Data.SubLabels = []string{"José"}
	ff.reviews = []review{r}
	if _, err := NotifyNewAlerts(context.Background(), c, n, map[string]frigate.Timestamp{}, Options{Now: now}); err != nil {
		t.Fatal(err)
	}
	got := fn.reqs[0].Header.Get("Title")
	dec, err := new(mime.WordDecoder).DecodeHeader(got)
	if !strings.HasPrefix(got, "=?UTF-8?B?") || err != nil || dec != "José, person on front_door" {
		t.Errorf("Title = %q, decodes to %q (%v)", got, dec, err)
	}
}

func TestTextOnlyWhenNtfyRefusesAttachment(t *testing.T) {
	ff, fn, c, n := setup(t)
	fn.putCode = http.StatusRequestEntityTooLarge
	ff.reviews = []review{alert("a", "front_door", 5)}
	sent, err := NotifyNewAlerts(context.Background(), c, n, map[string]frigate.Timestamp{}, Options{Now: now, PublicURL: "https://nvr.example.com"})
	if err != nil || len(sent) != 1 {
		t.Fatalf("sent %v, err %v", sent, err)
	}
	if len(fn.reqs) != 2 {
		t.Fatalf("%d requests, want PUT then POST", len(fn.reqs))
	}
	p := fn.reqs[1]
	if p.Method != http.MethodPost || p.Body != "Detected on front_door" {
		t.Errorf("fallback %s %q", p.Method, p.Body)
	}
	if p.Header.Get("Filename") != "" || p.Header.Get("Authorization") != "Bearer tk_test" || p.Header.Get("Click") == "" {
		t.Errorf("fallback headers %v", p.Header)
	}
}

func TestNtfyServerErrorOnPutIsNotRetriedAsText(t *testing.T) {
	ff, fn, c, n := setup(t)
	fn.putCode = http.StatusInternalServerError
	ff.reviews = []review{alert("a", "front_door", 5)}
	seen := map[string]frigate.Timestamp{}
	if _, err := NotifyNewAlerts(context.Background(), c, n, seen, Options{Now: now}); err == nil {
		t.Fatal("want an error")
	}
	if len(fn.reqs) != 1 || len(seen) != 0 {
		t.Errorf("%d requests, seen %v; want one PUT and nothing marked sent", len(fn.reqs), seen)
	}
}

func TestSnapshotErrorsFallBackToText(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		ff, fn, c, n := setup(t)
		ff.snapshot["a-ev"] = code
		ff.reviews = []review{alert("a", "front_door", 5)}
		sent, err := NotifyNewAlerts(context.Background(), c, n, map[string]frigate.Timestamp{}, Options{Now: now})
		if err != nil || len(sent) != 1 {
			t.Fatalf("snapshot %d: sent %v, err %v", code, sent, err)
		}
		if len(fn.reqs) != 1 || fn.reqs[0].Method != http.MethodPost {
			t.Errorf("snapshot %d: want a single text POST, got %d requests", code, len(fn.reqs))
		}
	}
}

func TestFailedSendKeepsEarlierOnesAndRetries(t *testing.T) {
	ff, fn, c, n := setup(t)
	ff.reviews = []review{alert("b", "garage", 10), alert("a", "front_door", 60)}
	ff.reviews[0].Data.Detections = nil // b goes out as text
	fn.code = http.StatusTooManyRequests
	fn.putCode = http.StatusOK
	seen := map[string]frigate.Timestamp{}
	sent, err := NotifyNewAlerts(context.Background(), c, n, seen, Options{Now: now})
	if err == nil || strings.Join(sent, ",") != "a" {
		t.Fatalf("sent %v, err %v; want a sent and an error for b", sent, err)
	}
	fn.code = 0
	sent, err = NotifyNewAlerts(context.Background(), c, n, seen, Options{Now: now})
	if err != nil || strings.Join(sent, ",") != "b" {
		t.Fatalf("retry sent %v, err %v; want only b", sent, err)
	}
}

func TestOldAlertsAreSkippedAndPruned(t *testing.T) {
	ff, fn, c, n := setup(t)
	// still going, started before the window: Frigate returns it because it has no end yet
	old := alert("old", "front_door", 2*3600)
	ff.reviews = []review{old}
	seen := map[string]frigate.Timestamp{"gone": frigate.TimestampOf(now.Add(-3 * time.Hour))}
	sent, err := NotifyNewAlerts(context.Background(), c, n, seen, Options{Now: now})
	if err != nil || len(sent) != 0 || len(fn.reqs) != 0 {
		t.Fatalf("sent %v, err %v, %d requests; want nothing", sent, err, len(fn.reqs))
	}
	if _, ok := seen["gone"]; ok {
		t.Error("entry older than the window was kept")
	}
}

func TestCancelDuringSnapshotSendsNothing(t *testing.T) {
	ff, fn, c, n := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ff.onSnap = cancel
	ff.snapshot["a-ev"] = http.StatusInternalServerError
	ff.reviews = []review{alert("a", "front_door", 5)}
	seen := map[string]frigate.Timestamp{}
	sent, err := NotifyNewAlerts(ctx, c, n, seen, Options{Now: now})
	if err == nil || len(sent) != 0 || len(seen) != 0 {
		t.Fatalf("sent %v, err %v, seen %v; want a context error and nothing sent", sent, err, seen)
	}
	if len(fn.reqs) != 0 {
		t.Errorf("%d ntfy requests after cancel, want 0", len(fn.reqs))
	}
}
