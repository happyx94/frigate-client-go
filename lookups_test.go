package frigate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestLabelLookups(t *testing.T) {
	var queries []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Path+"?"+r.URL.RawQuery)
		switch r.URL.Path {
		case "/api/labels":
			w.Write([]byte(`["car","person"]`))
		case "/api/sub_labels":
			if r.URL.Query().Get("split_joined") == "1" {
				w.Write([]byte(`["Alice","Bob"]`))
			} else {
				w.Write([]byte(`["Alice, Bob",null,3]`))
			}
		case "/api/recognized_license_plates":
			w.Write([]byte(`["ABC123"]`))
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	check := func(got []string, err error, want ...string) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %q %v, want %q", got, err, want)
		}
	}
	got, err := c.Labels(ctx, "")
	check(got, err, "car", "person")
	got, err = c.Labels(ctx, "front door")
	check(got, err, "car", "person")
	got, err = c.SubLabels(ctx, false)
	check(got, err, "Alice, Bob")
	got, err = c.SubLabels(ctx, true)
	check(got, err, "Alice", "Bob")
	got, err = c.RecognizedLicensePlates(ctx, true)
	check(got, err, "ABC123")
	want := []string{
		"/api/labels?",
		"/api/labels?camera=front+door",
		"/api/sub_labels?",
		"/api/sub_labels?split_joined=1",
		"/api/recognized_license_plates?split_joined=1",
	}
	if !reflect.DeepEqual(queries, want) {
		t.Fatalf("queries %q", queries)
	}
}

func TestLookupsOddAnswers(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/labels", "/api/timeline":
			w.Write([]byte(`{"success":false}`))
		case "/api/sub_labels":
			w.Write([]byte(`null`))
		case "/api/review/summary":
			w.Write([]byte(`[]`))
		}
	})
	ctx := context.Background()
	if l, err := c.Labels(ctx, ""); err != nil || l == nil || len(l) != 0 {
		t.Fatalf("labels: %#v %v", l, err)
	}
	if l, err := c.SubLabels(ctx, false); err != nil || len(l) != 0 {
		t.Fatalf("sub labels: %#v %v", l, err)
	}
	if tl, err := c.Timeline(ctx, TimelineQuery{}); err != nil || tl == nil || len(tl) != 0 {
		t.Fatalf("timeline: %#v %v", tl, err)
	}
	if s, err := c.ReviewSummary(ctx, ReviewSummaryQuery{}); err != nil || s.Days == nil || len(s.Days) != 0 || s.Last24Hours != (ReviewCounts{}) {
		t.Fatalf("summary: %#v %v", s, err)
	}
}

func TestLabelsForbidden(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"success":false,"message":"Access denied to camera 'x'"}`))
	})
	_, err := c.Labels(context.Background(), "x")
	var ae *APIError
	if !errors.As(err, &ae) || ae.StatusCode != http.StatusForbidden || !strings.Contains(ae.Message, "Access denied") {
		t.Fatalf("got %v", err)
	}
}

func TestTimeline(t *testing.T) {
	var query string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.Write([]byte(`[
			{"timestamp":"1734567889.5","camera":"porch","source":"api","source_id":"e1","class_type":"external","data":{"label":"doorbell","sub_label":null}},
			{"timestamp":1734567890,"camera":"porch","source":"tracked_object","source_id":"e2","class_type":"entered_zone",
			 "data":{"label":"person","sub_label":["Alice",0.91],"box":[0.1,0.2,0.3,0.4],"region":[0,0,0.5,0.5],"score":0.8,"computed_score":0.82,"top_score":0.85,"zones":["yard"]}},
			{"timestamp":"yesterday","camera":"porch","source_id":"e3","class_type":"visible","data":{}},
			{"timestamp":1734567891,"camera":"porch","source":"tracked_object","source_id":"e2","class_type":"attribute",
			 "data":{"label":"person","attribute":"face","attribute_box":[0.2,0.2,0.1,0.1],"zones":"oops"}},
			{"timestamp":1734567892,"camera":"porch","source":"tracked_object","source_id":"e2","class_type":"attribute","data":{"attribute":["face","license_plate"]}},
			null
		]`))
	})
	ctx := context.Background()
	list, err := c.Timeline(ctx, TimelineQuery{Camera: "porch", SourceIDs: []string{"e1", "e2"}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if query != "camera=porch&limit=50&source_id=e1%2Ce2" {
		t.Fatalf("query %q", query)
	}
	if len(list) != 4 {
		t.Fatalf("got %d entries", len(list))
	}
	e := list[0]
	if e.Timestamp != 1734567889.5 || e.ClassType != TimelineExternal || e.Source != "api" || e.SourceID != "e1" || e.Data.Label != "doorbell" || !e.Data.SubLabel.IsZero() {
		t.Fatalf("entry 0: %+v", e)
	}
	d := list[1].Data
	if list[1].ClassType != TimelineEnteredZone || d.SubLabel != (ScoredName{"Alice", 0.91}) || !reflect.DeepEqual(d.Zones, []string{"yard"}) ||
		!reflect.DeepEqual(d.Box, []float64{0.1, 0.2, 0.3, 0.4}) || d.Score != 0.8 || d.ComputedScore != 0.82 || d.TopScore != 0.85 || len(d.Region) != 4 {
		t.Fatalf("entry 1: %+v", d)
	}
	d = list[2].Data
	if !reflect.DeepEqual(d.Attribute, []string{"face"}) || len(d.AttributeBox) != 4 || d.Zones != nil || d.Label != "person" {
		t.Fatalf("entry 2: %+v", d)
	}
	if !reflect.DeepEqual(list[3].Data.Attribute, []string{"face", "license_plate"}) {
		t.Fatalf("entry 3: %+v", list[3].Data)
	}

	// Raw keeps what Frigate sent, and a decoded entry encodes back to it.
	b, err := json.Marshal(list[2])
	if err != nil || !strings.Contains(string(b), `"zones":"oops"`) {
		t.Fatalf("marshal: %s %v", b, err)
	}
	var back TimelineEntry
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, list[2]) {
		t.Fatalf("round trip: %+v %v", back, err)
	}
	// Without Raw the set fields go out under Frigate's names.
	b, _ = json.Marshal(TimelineData{Label: "car", Zones: []string{"drive"}})
	if string(b) != `{"label":"car","zones":["drive"]}` {
		t.Fatalf("marshal without raw: %s", b)
	}

	if _, err := c.Timeline(ctx, TimelineQuery{SourceIDs: []string{}}); err != nil || query != "" {
		t.Fatalf("empty query %q %v", query, err)
	}
}

func TestTimelineDataPartialField(t *testing.T) {
	// A list that only half decodes is left zero, not half filled.
	var d TimelineData
	if err := json.Unmarshal([]byte(`{"box":[0.1,"x"],"zones":["a",1],"score":"high","label":"car"}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.Box != nil || d.Zones != nil || d.Score != 0 || d.Label != "car" {
		t.Fatalf("%+v", d)
	}
	// Edits are ignored while Raw is set.
	d.Label = "truck"
	if b, _ := json.Marshal(d); !strings.Contains(string(b), `"label":"car"`) {
		t.Fatalf("marshal: %s", b)
	}
	d.Raw = nil
	if b, _ := json.Marshal(d); string(b) != `{"label":"truck"}` {
		t.Fatalf("marshal without raw: %s", b)
	}
}

func TestCountClamps(t *testing.T) {
	for in, want := range map[string]int{`3`: 3, `"7"`: 7, `null`: 0, `-1`: 0, `"NaN"`: 0, `1e12`: 1<<31 - 1, `"Inf"`: 1<<31 - 1, `true`: 0} {
		if got := count(json.RawMessage(in)); got != want {
			t.Errorf("count(%s) = %d, want %d", in, got, want)
		}
	}
}

func TestReviewSummary(t *testing.T) {
	var query string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/review/summary" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		w.Write([]byte(`{
			"last24Hours":{"reviewed_alert":1,"reviewed_detection":null,"total_alert":2,"total_detection":5},
			"2026-12-27":{"day":"2026-12-27","reviewed_alert":0,"reviewed_detection":0,"total_alert":1,"total_detection":0},
			"2026-12-29":{"day":"2026-12-29","reviewed_alert":1,"reviewed_detection":2,"total_alert":3,"total_detection":4},
			"2026-12-28":{"day":"2026-12-28","reviewed_alert":"2","reviewed_detection":0,"total_alert":2,"total_detection":1},
			"other":{"total_alert":9}
		}`))
	})
	ctx := context.Background()
	s, err := c.ReviewSummary(ctx, ReviewSummaryQuery{Cameras: []string{"porch", "yard"}, Labels: []string{"person"}, Zones: []string{"drive"}, Timezone: "Europe/Berlin"})
	if err != nil {
		t.Fatal(err)
	}
	if query != "cameras=porch%2Cyard&labels=person&timezone=Europe%2FBerlin&zones=drive" {
		t.Fatalf("query %q", query)
	}
	if s.Last24Hours != (ReviewCounts{ReviewedAlert: 1, TotalAlert: 2, TotalDetection: 5}) {
		t.Fatalf("last 24h: %+v", s.Last24Hours)
	}
	var days []string
	for _, d := range s.Days {
		days = append(days, d.Day)
	}
	if !reflect.DeepEqual(days, []string{"2026-12-29", "2026-12-28", "2026-12-27"}) {
		t.Fatalf("days %v", days)
	}
	if s.Days[1].ReviewedAlert != 2 || s.Days[0].TotalDetection != 4 || s.Days[0].ReviewedDetection != 2 {
		t.Fatalf("days: %+v", s.Days)
	}
	if _, err := c.ReviewSummary(ctx, ReviewSummaryQuery{}); err != nil || query != "timezone=utc" {
		t.Fatalf("default query %q %v", query, err)
	}
}

func TestReviewSummaryEmpty(t *testing.T) {
	for _, body := range []string{`{}`, `{"last24Hours":{"reviewed_alert":null,"reviewed_detection":null,"total_alert":null,"total_detection":null}}`} {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) })
		s, err := c.ReviewSummary(context.Background(), ReviewSummaryQuery{Cameras: []string{"nope"}})
		if err != nil || s.Last24Hours != (ReviewCounts{}) || len(s.Days) != 0 {
			t.Fatalf("%s: %+v %v", body, s, err)
		}
	}
}

func TestPlateAndDeleteReviews(t *testing.T) {
	var got []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		if strings.Contains(r.URL.Path, "/gone/") {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"success":false,"message":"Event gone not found."}`))
			return
		}
		w.Write([]byte(`{"success":true,"message":"ok"}`))
	})
	ctx := context.Background()
	for _, call := range []func() error{
		func() error { return c.SetRecognizedLicensePlate(ctx, "e1", "ABC123", 0.92) },
		func() error { return c.SetRecognizedLicensePlate(ctx, "e1", "", 0.5) },
		func() error { return c.SetRecognizedLicensePlate(ctx, "e1", "XYZ", 0) },
		func() error { return c.DeleteReviews(ctx, "r1", "r2", "r1") },
	} {
		if err := call(); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.SetRecognizedLicensePlate(ctx, "gone", "A", 0); !IsNotFound(err) {
		t.Fatalf("missing event: %v", err)
	}
	if err := c.DeleteReviews(ctx); err == nil {
		t.Fatal("no IDs: want error")
	}
	if err := c.DeleteReviews(ctx, "r1", ""); err == nil {
		t.Fatal("empty ID: want error")
	}
	want := []string{
		`POST /api/events/e1/recognized_license_plate {"recognizedLicensePlate":"ABC123","recognizedLicensePlateScore":0.92}`,
		`POST /api/events/e1/recognized_license_plate {"recognizedLicensePlate":""}`,
		`POST /api/events/e1/recognized_license_plate {"recognizedLicensePlate":"XYZ"}`,
		`POST /api/reviews/delete {"ids":["r1","r2"]}`,
		`POST /api/events/gone/recognized_license_plate {"recognizedLicensePlate":"A"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPlatesOnOldServer(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/recognized_license_plates":
			// Frigate 0.15 routes this to the camera stream.
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"success":false,"message":"Camera not found"}`))
		case strings.HasSuffix(r.URL.Path, "/recognized_license_plate"):
			http.Error(w, `{"detail":"Not Found"}`, http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"success":false,"message":"Camera not found"}`))
		}
	})
	ctx := context.Background()
	if _, err := c.RecognizedLicensePlates(ctx, false); !errors.Is(err, errors.ErrUnsupported) || IsNotFound(err) || !strings.Contains(err.Error(), "0.16") {
		t.Fatalf("plates on 0.15: %v", err)
	}
	if err := c.SetRecognizedLicensePlate(ctx, "e1", "ABC", 0); !errors.Is(err, errors.ErrUnsupported) || IsNotFound(err) {
		t.Fatalf("plate edit on 0.15: %v", err)
	}
	// Only the plate list reads "Camera not found" as a missing route.
	if _, err := c.SubLabels(ctx, false); errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("sub labels: %v", err)
	}
}

func TestPlatesPlainNotFound(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"detail":"Not Found"}`, http.StatusNotFound)
	})
	if _, err := c.RecognizedLicensePlates(context.Background(), true); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("bare 404: %v", err)
	}
}

func TestPlateChecks(t *testing.T) {
	calls := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{"success":true,"message":"ok"}`))
	})
	ctx := context.Background()
	if err := c.SetRecognizedLicensePlate(ctx, "e1", strings.Repeat("A", 101), 0); err == nil {
		t.Fatal("101 characters: want error")
	}
	// 100 code points is fine even when it is more bytes.
	if err := c.SetRecognizedLicensePlate(ctx, "e1", strings.Repeat("é", 100), 0); err != nil {
		t.Fatal(err)
	}
	for _, s := range []float64{-0.1, 1.5, math.NaN(), math.Inf(1)} {
		if err := c.SetRecognizedLicensePlate(ctx, "e1", "ABC", s); err == nil {
			t.Fatalf("score %v: want error", s)
		}
	}
	// A score is ignored when clearing.
	if err := c.SetRecognizedLicensePlate(ctx, "e1", "", 7); err != nil {
		t.Fatal(err)
	}
	// Boundaries that are fine: exactly 100 ASCII characters, score 1, and -0 (left out).
	if err := c.SetRecognizedLicensePlate(ctx, "e1", strings.Repeat("A", 100), 1); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRecognizedLicensePlate(ctx, "e1", "ABC", math.Copysign(0, -1)); err != nil {
		t.Fatal(err)
	}
	if calls != 4 {
		t.Fatalf("sent %d requests, want 4", calls)
	}
}
