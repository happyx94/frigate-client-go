package frigate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newTestClient(t *testing.T, h http.HandlerFunc, opts ...Option) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewBaseURL(t *testing.T) {
	cases := map[string]string{
		"http://frigate:5000":              "http://frigate:5000/api",
		"http://frigate:5000/":             "http://frigate:5000/api",
		"http://frigate:5000/api":          "http://frigate:5000/api",
		"https://nvr.example.com/frigate/": "https://nvr.example.com/frigate/api",
		" https://nvr.example.com:8971 ":   "https://nvr.example.com:8971/api",
	}
	for in, want := range cases {
		c, err := New(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got := c.BaseURL(); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"frigate:5000", "ftp://x", "http://", "::"} {
		if _, err := New(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestEventsQueryAndDecode(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/events" {
			t.Errorf("path %s", r.URL.Path)
		}
		q := r.URL.Query()
		want := map[string]string{
			"cameras":            "front_door,driveway",
			"labels":             "person",
			"after":              "1734567800",
			"limit":              "10",
			"has_snapshot":       "1",
			"in_progress":        "0",
			"include_thumbnails": "0",
			"min_score":          "0.7",
		}
		for k, v := range want {
			if got := q.Get(k); got != v {
				t.Errorf("query %s = %q, want %q", k, got, v)
			}
		}
		for _, k := range []string{"before", "zones", "offset", "favorites", "sort"} {
			if q.Has(k) {
				t.Errorf("query %s should be absent", k)
			}
		}
		w.Write(fixture(t, "events.json"))
	})
	evs, err := c.Events(context.Background(), EventsQuery{
		Cameras:     []string{"front_door", "driveway"},
		Labels:      []string{"person"},
		After:       time.Unix(1734567800, 0),
		Limit:       10,
		HasSnapshot: Bool(true),
		InProgress:  Bool(false),
		MinScore:    0.7,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("got %d events", len(evs))
	}
	e := evs[0]
	if e.ID != "1734567890.123456-abc123" || e.SubLabel != "delivery" || e.Data.SubLabelScore != 0.9 {
		t.Errorf("event 0: %+v", e)
	}
	if e.InProgress() || e.Duration().Round(time.Millisecond) != 22377*time.Millisecond {
		t.Errorf("duration %v", e.Duration())
	}
	if len(e.Data.Attributes) != 1 || e.Data.Attributes[0].Label != "face" {
		t.Errorf("attributes %+v", e.Data.Attributes)
	}
	if !strings.HasPrefix(e.Data.Description, "A person") || e.Data.MaxSeverity != "alert" {
		t.Errorf("data %+v", e.Data)
	}
	car := evs[1]
	if !car.InProgress() || car.SubLabel != "" || car.Data.RecognizedLicensePlate != "ABC123" || !car.RetainIndefinitely {
		t.Errorf("event 1: %+v", car)
	}
}

func TestEventNotFound(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		w.Write([]byte(`{"success": false, "message": "Event not found"}`))
	})
	_, err := c.Event(context.Background(), "nope")
	if !IsNotFound(err) {
		t.Fatalf("want 404, got %v", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Message != "Event not found" {
		t.Fatalf("message: %v", err)
	}
	if got := err.Error(); got != "frigate: 404 Not Found: Event not found" {
		t.Errorf("Error() = %q", got)
	}
}

func TestValidationErrorDetail(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		w.Write([]byte(`{"detail":[{"loc":["query","limit"],"msg":"bad"}]}`))
	})
	err := c.GetJSON(context.Background(), "/events", nil, &[]Event{})
	var ae *APIError
	if !errors.As(err, &ae) || ae.StatusCode != 422 || !strings.Contains(ae.Message, `"msg":"bad"`) {
		t.Fatalf("got %v", err)
	}
}

func TestLoginOn401AndRetry(t *testing.T) {
	var logins, calls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			logins.Add(1)
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["user"] != "viewer" || body["password"] != "pw" {
				w.WriteHeader(401)
				w.Write([]byte(`{"message":"Login failed"}`))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "frigate_token", Value: "aaa.bbb.ccc", HttpOnly: true})
			w.WriteHeader(200)
		case "/api/reviews/viewed":
			calls.Add(1)
			if r.Header.Get("Authorization") != "Bearer aaa.bbb.ccc" {
				w.WriteHeader(401)
				w.Write([]byte(`{"message":"No authorization headers."}`))
				return
			}
			var body struct {
				IDs      []string `json:"ids"`
				Reviewed bool     `json:"reviewed"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("body: %v", err)
			}
			if len(body.IDs) != 2 || !body.Reviewed {
				t.Errorf("body %+v", body)
			}
			w.Write([]byte(`{"success":true,"message":"Marked multiple items as reviewed"}`))
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}, WithLogin("viewer", "pw"))

	if err := c.MarkReviewed(context.Background(), "a", "b"); err != nil {
		t.Fatal(err)
	}
	if logins.Load() != 1 || calls.Load() != 2 {
		t.Errorf("logins %d calls %d", logins.Load(), calls.Load())
	}
	if c.Token() != "aaa.bbb.ccc" {
		t.Errorf("token %q", c.Token())
	}
	// Token is reused.
	if err := c.MarkReviewed(context.Background(), "a", "b"); err != nil {
		t.Fatal(err)
	}
	if logins.Load() != 1 || calls.Load() != 3 {
		t.Errorf("logins %d calls %d", logins.Load(), calls.Load())
	}
}

func TestLoginFailureSurfaces(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"message":"Login failed"}`))
	}, WithLogin("viewer", "wrong"))
	_, err := c.Version(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.StatusCode != 401 || ae.Message != "Login failed" {
		t.Fatalf("got %v", err)
	}
}

func TestNoLoginWithout401(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/login" {
			t.Error("login should not be called")
		}
		w.Write([]byte("0.18.4-e078001"))
	}, WithLogin("u", "p"))
	v, err := c.Version(context.Background())
	if err != nil || v != "0.18.4-e078001" {
		t.Fatalf("%q %v", v, err)
	}
}

func TestWithToken(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		w.Write([]byte(`"0.17.1-abc"`))
	}, WithToken("tok"))
	v, err := c.Version(context.Background())
	if err != nil || v != "0.17.1-abc" {
		t.Fatalf("%q %v", v, err)
	}
}

func TestCustomCookieName(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "other", Value: "x"})
		http.SetCookie(w, &http.Cookie{Name: "nvr_jwt", Value: "h.p.s"})
	}, WithCookieName("nvr_jwt"))
	tok, err := c.Login(context.Background(), "u", "p")
	if err != nil || tok != "h.p.s" {
		t.Fatalf("%q %v", tok, err)
	}
}

func TestLoginNoCookie(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})
	if _, err := c.Login(context.Background(), "u", "p"); err == nil {
		t.Fatal("want error")
	}
}

func TestReviews(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api/review" || q.Get("severity") != "alert" || q.Get("reviewed") != "0" || q.Get("cameras") != "front_door" {
			t.Errorf("request %s", r.URL)
		}
		w.Write(fixture(t, "review.json"))
	})
	rs, err := c.Reviews(context.Background(), ReviewsQuery{
		Cameras:  []string{"front_door"},
		Severity: SeverityAlert,
		Reviewed: Bool(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || rs[0].Severity != SeverityAlert || rs[0].InProgress() || !rs[1].InProgress() || !rs[1].HasBeenReviewed {
		t.Fatalf("%+v", rs)
	}
	if rs[0].Data.Detections[0] != "1734567890.123456-abc123" || rs[0].Data.ThumbTime != 1734567895.2 {
		t.Errorf("data %+v", rs[0].Data)
	}
	if got := rs[0].StartTime.Time().Unix(); got != 1734567889 {
		t.Errorf("start %d", got)
	}
}

func TestReviewISOTimes(t *testing.T) {
	// The OpenAPI spec says date-time strings; accept them too in case a build sends them.
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":"x","camera":"c","start_time":"2024-12-19T00:24:49.9Z","end_time":null,"severity":"detection","thumb_path":"","data":{},"has_been_reviewed":false}`))
	})
	r, err := c.Review(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if r.StartTime.Time().UTC().Format(time.RFC3339Nano) != "2024-12-19T00:24:49.9Z" {
		t.Errorf("start %v", r.StartTime.Time().UTC())
	}
}

func TestCreateAndEndEvent(t *testing.T) {
	var bodies []map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/events/front_door/doorbell/create":
			w.Write([]byte(`{"success":true,"message":"Successfully created event.","event_id":"1734568000.1-zz"}`))
		case r.Method == "PUT" && r.URL.Path == "/api/events/1734568000.1-zz/end":
			w.Write([]byte(`{"success":true,"message":"Event successfully ended."}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := context.Background()
	id, err := c.CreateEvent(ctx, "front_door", "doorbell", &CreateEventOptions{SubLabel: "ring", Open: true, PreCapture: 5 * time.Second})
	if err != nil || id != "1734568000.1-zz" {
		t.Fatalf("%q %v", id, err)
	}
	b := bodies[0]
	if v, ok := b["duration"]; !ok || v != nil {
		t.Errorf("duration should be null: %v", b)
	}
	if b["sub_label"] != "ring" || b["pre_capture"] != 5.0 || b["include_recording"] != true {
		t.Errorf("body %v", b)
	}
	if _, ok := b["score"]; ok {
		t.Errorf("score should be absent")
	}
	if err := c.EndEvent(ctx, id, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if v, ok := bodies[1]["end_time"]; !ok || v != nil {
		t.Errorf("end body %v", bodies[1])
	}

	// Fixed duration rounds up to whole seconds.
	bodies = nil
	if _, err := c.CreateEvent(ctx, "front_door", "doorbell", &CreateEventOptions{Duration: 1500 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if bodies[0]["duration"] != 2.0 {
		t.Errorf("duration %v", bodies[0]["duration"])
	}
}

func TestActionFailure(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"success":false,"message":"Event 1 is not in progress."}`))
	})
	err := c.RetainEvent(context.Background(), "1", true)
	if err == nil || !strings.Contains(err.Error(), "not in progress") {
		t.Fatalf("got %v", err)
	}
}

func TestSubLabelAndRetain(t *testing.T) {
	var got []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		w.Write([]byte(`{"success":true,"message":"ok"}`))
	})
	ctx := context.Background()
	if err := c.SetSubLabel(ctx, "e1", "Mail carrier", 0.88); err != nil {
		t.Fatal(err)
	}
	if err := c.SetSubLabel(ctx, "e1", "", 0); err != nil {
		t.Fatal(err)
	}
	if err := c.RetainEvent(ctx, "e1", false); err != nil {
		t.Fatal(err)
	}
	if err := c.SetDescription(ctx, "e1", "red car"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteEvent(ctx, "e1"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /api/events/e1/sub_label {"subLabel":"Mail carrier","subLabelScore":0.88}`,
		`POST /api/events/e1/sub_label {"subLabel":""}`,
		`DELETE /api/events/e1/retain `,
		`POST /api/events/e1/description {"description":"red car"}`,
		`DELETE /api/events/e1 `,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestMarkReviewedNeedsIDs(t *testing.T) {
	c, _ := New("http://frigate:5000")
	if err := c.MarkUnreviewed(context.Background()); err == nil {
		t.Fatal("want error")
	}
	if err := c.MarkReviewed(context.Background(), "a", ""); err == nil || !strings.Contains(err.Error(), "MarkReviewed got an empty ID") {
		t.Fatalf("empty ID: %v", err)
	}
}

func TestMarkReviewedSendsRepeatsOnce(t *testing.T) {
	var body string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Write([]byte(`{"success":true,"message":"ok"}`))
	})
	if err := c.MarkUnreviewed(context.Background(), "a", "b", "a"); err != nil {
		t.Fatal(err)
	}
	if body != `{"ids":["a","b"],"reviewed":false}` {
		t.Fatalf("body %s", body)
	}
}

func TestMedia(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/events/e1/snapshot.jpg":
			if r.URL.RawQuery != "bbox=1&crop=1&height=300" {
				t.Errorf("query %q", r.URL.RawQuery)
			}
			w.Write([]byte("JPEG"))
		case "/api/events/e1/thumbnail.webp":
			w.Write([]byte("WEBP"))
		case "/api/events/e1/clip.mp4":
			w.Write([]byte("MP4"))
		case "/api/front_door/latest.jpg":
			if r.URL.RawQuery != "height=480&timestamp=1" {
				t.Errorf("query %q", r.URL.RawQuery)
			}
			w.Write([]byte("FRAME"))
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	b, err := c.EventSnapshot(ctx, "e1", &SnapshotOptions{BoundingBox: true, Crop: true, Height: 300})
	if err != nil || string(b) != "JPEG" {
		t.Fatalf("%q %v", b, err)
	}
	b, err = c.EventThumbnail(ctx, "e1", "")
	if err != nil || string(b) != "WEBP" {
		t.Fatalf("%q %v", b, err)
	}
	rc, err := c.EventClip(ctx, "e1")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(rc)
	rc.Close()
	if string(b) != "MP4" {
		t.Fatalf("%q", b)
	}
	b, err = c.LatestFrame(ctx, "front_door", &SnapshotOptions{Timestamp: true, Height: 480, Crop: true})
	if err != nil || string(b) != "FRAME" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := c.EventSnapshot(ctx, "missing", nil); !IsNotFound(err) {
		t.Fatalf("want 404, got %v", err)
	}
}

func TestURLs(t *testing.T) {
	c, _ := New("https://nvr.example.com:8971")
	if got := c.SnapshotURL("1.2-ab", &SnapshotOptions{BoundingBox: true}); got != "https://nvr.example.com:8971/api/events/1.2-ab/snapshot.jpg?bbox=1" {
		t.Errorf("snapshot %s", got)
	}
	if got := c.ClipURL("1.2-ab"); got != "https://nvr.example.com:8971/api/events/1.2-ab/clip.mp4" {
		t.Errorf("clip %s", got)
	}
	if got := c.URL("front door/latest.jpg", nil); got != "https://nvr.example.com:8971/api/front%20door/latest.jpg" {
		t.Errorf("escaped %s", got)
	}
}

func TestStats(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(fixture(t, "stats.json"))
	})
	s, err := c.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Service.Version != "0.18.4-e078001" || s.Service.Uptime != 86400 {
		t.Errorf("service %+v", s.Service)
	}
	if fd := s.Cameras["front_door"]; fd.CameraFPS != 5.01 || !fd.DetectionEnabled || fd.FFmpegPID != 455 {
		t.Errorf("front_door %+v", fd)
	}
	if dw := s.Cameras["driveway"]; dw.DetectionEnabled || dw.CapturePID != 0 {
		t.Errorf("driveway %+v", dw)
	}
	if s.Detectors["onnx"].InferenceSpeed != 9.41 {
		t.Errorf("detectors %+v", s.Detectors)
	}
	if st := s.Service.Storage["/media/frigate/recordings"]; st.MountType != "ext4" || st.Free != 833835.5 {
		t.Errorf("storage %+v", st)
	}
	if !strings.Contains(string(s.Raw), "cpu_usages") {
		t.Error("raw missing")
	}
}

func TestCameraNames(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"mqtt":{"enabled":true},"cameras":{"zeta":{},"alpha":{"enabled":true},"mid":{}}}`))
	})
	names, err := c.CameraNames(context.Background())
	if err != nil || strings.Join(names, ",") != "alpha,mid,zeta" {
		t.Fatalf("%v %v", names, err)
	}
	raw, err := c.Config(context.Background())
	if err != nil || !json.Valid(raw) {
		t.Fatalf("config %v", err)
	}
}

func TestUserAgent(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != "my-bot/1.0" {
			t.Errorf("ua %q", r.UserAgent())
		}
		w.Write([]byte("v"))
	}, WithUserAgent("my-bot/1.0"))
	c.Version(context.Background())
}

func TestBareStringError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`"Event not found"`))
	})
	_, err := c.Event(context.Background(), "x")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Message != "Event not found" {
		t.Fatalf("got %v", err)
	}
}

func TestPathSegmentsEscaped(t *testing.T) {
	var got []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.EscapedPath())
		w.Write([]byte(`{"success":true,"message":"ok","event_id":"x"}`))
	})
	ctx := context.Background()
	c.DeleteEvent(ctx, "../users/admin")
	c.CreateEvent(ctx, "a/b", "c?d", nil)
	c.LatestFrame(ctx, "../config", nil)
	want := []string{
		"DELETE /api/events/..%2Fusers%2Fadmin",
		"POST /api/events/a%2Fb/c%3Fd/create",
		"GET /api/..%2Fconfig/latest.jpg",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q", got)
	}
}

func TestConcurrent401SharesOneLogin(t *testing.T) {
	var logins atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/login" {
			logins.Add(1)
			time.Sleep(20 * time.Millisecond)
			http.SetCookie(w, &http.Cookie{Name: "frigate_token", Value: "a.b.c"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer a.b.c" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte("0.18.4"))
	}, WithLogin("u", "p"))
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Version(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := logins.Load(); n != 1 {
		t.Errorf("%d logins", n)
	}
}
