package frigate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRecordings(t *testing.T) {
	var q map[string]string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/front%20door/recordings" {
			http.NotFound(w, r)
			return
		}
		q = map[string]string{"after": r.URL.Query().Get("after"), "before": r.URL.Query().Get("before")}
		w.Write([]byte(`[
			{"id":"1766900000.0-abc","start_time":1766900000.0,"end_time":1766900010.5,"segment_size":1.25,
			 "motion":12,"objects":0,"motion_heatmap":{"0":3},"duration":10.5},
			{"id":"1766900010.5-def","start_time":1766900010.5,"end_time":1766900020.5,"segment_size":null,
			 "motion":null,"objects":null,"duration":10},
			{"id":"x","start_time":1766900020.5,"end_time":1766900030.5,"motion_heatmap":null,"duration":10}
		]`))
	})
	ctx := context.Background()
	after := time.Unix(1766899000, 0)
	before := time.Unix(1766902600, 500_000_000)
	recs, err := c.Recordings(ctx, "front door", after, before)
	if err != nil {
		t.Fatal(err)
	}
	if q["after"] != "1766899000" || q["before"] != "1766902600.5" {
		t.Errorf("query %v", q)
	}
	if len(recs) != 3 || recs[0].ID != "1766900000.0-abc" || recs[0].EndTime != 1766900010.5 ||
		recs[0].SegmentSize != 1.25 || recs[0].Motion != 12 || string(recs[0].MotionHeatmap) != `{"0":3}` {
		t.Fatalf("%+v", recs)
	}
	if recs[1].SegmentSize != 0 || recs[1].MotionHeatmap != nil || recs[2].MotionHeatmap != nil {
		t.Errorf("nulls: %+v", recs[1:])
	}

	// Missing bounds become now and an hour before it, and are always sent.
	start := time.Now()
	if _, err := c.Recordings(ctx, "front door", time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	a, _ := strconv.ParseFloat(q["after"], 64)
	b, _ := strconv.ParseFloat(q["before"], 64)
	if b < float64(start.Unix())-1 || b > float64(time.Now().Unix())+1 || b-a != 3600 {
		t.Errorf("default window %v", q)
	}
	// Only before given: after is an hour before it.
	if _, err := c.Recordings(ctx, "front door", time.Time{}, before); err != nil {
		t.Fatal(err)
	}
	if q["after"] != "1766899000.5" {
		t.Errorf("after from before: %v", q)
	}
}

func TestRecordingsSummaryAndDays(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/cam/recordings/summary":
			if r.URL.RawQuery == "timezone=utc" {
				w.Write([]byte(`[{"events":0,"hours":[{"hour":"01","events":0,"duration":10},{"hour":"00","events":0,"duration":10},
					{"hour":"03","events":1,"duration":10},{"hour":"02","events":0,"duration":10},{"hour":"01","events":0,"duration":20}],"day":"2026-11-01"},
					{"events":0,"hours":[{"hour":"23","events":0,"duration":10}],"day":"2026-10-31"},
					{"events":0,"hours":[{"hour":"05","events":0,"duration":10}],"day":"2026-11-02"}]`))
				return
			}
			if r.URL.RawQuery != "timezone=America%2FNew_York" {
				t.Errorf("query %q", r.URL.RawQuery)
			}
			w.Write([]byte(`[{"events":2,"hours":[{"hour":"13","events":2,"motion":40,"objects":3,"duration":3600},
				{"hour":"12","events":0,"motion":null,"objects":null,"duration":120}],"day":"2026-12-27"}]`))
		case "/api/recordings/summary":
			switch r.URL.RawQuery {
			case "cameras=all&timezone=utc":
				w.Write([]byte(`{"2026-12-25":true,"2026-12-27":true,"2026-12-26":true}`))
			case "cameras=a%2Cb&timezone=Europe%2FBerlin":
				w.Write([]byte(`{"2026-12-27":true,"2026-12-26":false}`))
			default:
				t.Errorf("query %q", r.URL.RawQuery)
				w.Write([]byte(`{}`))
			}
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	days, err := c.RecordingsSummary(ctx, "cam", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 1 || days[0].Day != "2026-12-27" || days[0].Events != 2 || len(days[0].Hours) != 2 ||
		days[0].Hours[0].Hour != "13" || days[0].Hours[0].Duration != 3600 || days[0].Hours[1].Motion != 0 {
		t.Fatalf("%+v", days)
	}
	// Across a DST change Frigate sends the older offset's days first and splits the day of the change.
	dst, err := c.RecordingsSummary(ctx, "cam", "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range dst {
		got = append(got, d.Day)
		for _, h := range d.Hours {
			got = append(got, h.Hour)
		}
	}
	if strings.Join(got, " ") != "2026-11-02 05 2026-11-01 03 02 01 01 00 2026-10-31 23" || dst[1].Hours[2].Duration != 20 {
		t.Fatalf("DST order %v", got)
	}

	all, err := c.RecordingDays(ctx, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0] != "2026-12-25" || all[2] != "2026-12-27" {
		t.Errorf("all days %v", all)
	}
	some, err := c.RecordingDays(ctx, []string{"a", "b"}, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	if len(some) != 1 || some[0] != "2026-12-27" {
		t.Errorf("filtered days %v", some)
	}
}

func TestRecordingDaysEmpty(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	})
	days, err := c.RecordingDays(context.Background(), nil, "")
	if err != nil || days == nil || len(days) != 0 {
		t.Fatalf("%v %v", days, err)
	}
}

func TestRecordingGaps(t *testing.T) {
	var raw string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/recordings/unavailable" {
			http.NotFound(w, r)
			return
		}
		raw = r.URL.RawQuery
		w.Write([]byte(`[{"start_time":1766899000,"end_time":1766899600}]`))
	})
	ctx := context.Background()
	after, before := time.Unix(1766899000, 0), time.Unix(1766902600, 0)
	gaps, err := c.RecordingGaps(ctx, []string{"front_door"}, after, before, 90*time.Second+500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if raw != "after=1766899000&before=1766902600&cameras=front_door&scale=90" {
		t.Errorf("query %q", raw)
	}
	if len(gaps) != 1 || gaps[0].StartTime != 1766899000 || gaps[0].EndTime != 1766899600 {
		t.Fatalf("%+v", gaps)
	}
	if _, err := c.RecordingGaps(ctx, nil, after, before, 0); err != nil {
		t.Fatal(err)
	}
	if raw != "after=1766899000&before=1766902600&cameras=all" {
		t.Errorf("default query %q", raw)
	}
	// Under a second becomes one second, the finest Frigate takes.
	if _, err := c.RecordingGaps(ctx, nil, after, before, 500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if raw != "after=1766899000&before=1766902600&cameras=all&scale=1" {
		t.Errorf("sub-second scale %q", raw)
	}
	// Scale is capped at 2^31-1 seconds.
	if _, err := c.RecordingGaps(ctx, nil, after, before, 1<<62); err != nil {
		t.Fatal(err)
	}
	if raw != "after=1766899000&before=1766902600&cameras=all&scale=2147483647" {
		t.Errorf("huge scale %q", raw)
	}
	// Bounds Frigate would walk forever are refused before sending.
	raw = ""
	for _, b := range [][2]time.Time{{time.Unix(-5, 0), before}, {after, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}, {time.Unix(0, 0), before}} {
		if _, err := c.RecordingGaps(ctx, nil, b[0], b[1], 0); err == nil {
			t.Errorf("bounds %v accepted", b)
		}
	}
	if raw != "" {
		t.Errorf("sent %q", raw)
	}
}

func TestRecordingClip(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/front%20door/start/1766900000.0/end/1766900030.25/clip.mp4":
			w.Write([]byte("MP4"))
		case "/api/cam/start/1/end/2/clip.mp4":
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"success":false,"message":"No recordings found for the specified time range"}`))
		default:
			t.Errorf("path %s", r.URL.EscapedPath())
			http.NotFound(w, r)
		}
	}, WithMaxResponseSize(1))
	ctx := context.Background()
	start, end := time.Unix(1766900000, 0), time.Unix(1766900030, 250_000_000)
	rc, err := c.RecordingClip(ctx, "front door", start, end)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "MP4" {
		t.Fatalf("%q (clips should not be capped)", b)
	}
	_, err = c.RecordingClip(ctx, "cam", time.Unix(1, 0), time.Unix(2, 0))
	var ae *APIError
	if !errors.As(err, &ae) || ae.StatusCode != http.StatusBadRequest || ae.Message != "No recordings found for the specified time range" {
		t.Fatalf("want 400 APIError, got %v", err)
	}

	for _, r := range [][2]time.Time{{{}, end}, {start, {}}, {end, start}, {start, start}} {
		if _, err := c.RecordingClip(ctx, "cam", r[0], r[1]); err == nil {
			t.Errorf("range %v accepted", r)
		}
	}

	u, _ := New("https://nvr.example.com:8971")
	if got := u.RecordingClipURL("front door", start, end); got != "https://nvr.example.com:8971/api/front%20door/start/1766900000.0/end/1766900030.25/clip.mp4" {
		t.Errorf("url %s", got)
	}
}

// Frigate 0.14 only routes both times whole or both with a decimal point, so a mix gets a ".0".
func TestRecordingClipTimesMatch(t *testing.T) {
	u, _ := New("http://f")
	for _, tc := range []struct {
		start, end time.Time
		want       string
	}{
		{time.Unix(100, 0), time.Unix(200, 0), "/start/100/end/200/"},
		{time.Unix(100, 500_000_000), time.Unix(200, 250_000_000), "/start/100.5/end/200.25/"},
		{time.Unix(100, 0), time.Unix(200, 250_000_000), "/start/100.0/end/200.25/"},
		{time.Unix(100, 500_000_000), time.Unix(200, 0), "/start/100.5/end/200.0/"},
	} {
		if got := u.RecordingClipURL("cam", tc.start, tc.end); got != "http://f/api/cam"+tc.want+"clip.mp4" {
			t.Errorf("%v-%v: %s", tc.start.Unix(), tc.end.Unix(), got)
		}
	}
}

func TestRecordingPathsEscaped(t *testing.T) {
	var got []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.EscapedPath())
		w.Write([]byte(`[]`))
	})
	ctx := context.Background()
	c.Recordings(ctx, "../config", time.Time{}, time.Time{})
	c.RecordingsSummary(ctx, "a/b", "")
	rc, err := c.RecordingClip(ctx, "../x", time.Unix(1, 0), time.Unix(2, 0))
	if err == nil {
		rc.Close()
	}
	want := []string{
		"/api/..%2Fconfig/recordings",
		"/api/a%2Fb/recordings/summary",
		"/api/..%2Fx/start/1/end/2/clip.mp4",
	}
	if len(got) != len(want) {
		t.Fatalf("got %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %q, want %q", got[i], want[i])
		}
	}
}

func TestRecordingClipFractionalStartWholeEnd(t *testing.T) {
	var path string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.Write([]byte("MP4"))
	})
	rc, err := c.RecordingClip(context.Background(), "cam", time.Unix(100, 500_000_000), time.Unix(200, 0))
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if path != "/api/cam/start/100.5/end/200.0/clip.mp4" {
		t.Errorf("path %s", path)
	}
}
