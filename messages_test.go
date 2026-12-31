package frigate

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"
)

func TestDecodeMQTTEvent(t *testing.T) {
	msg, err := DecodeMQTT(DefaultTopicPrefix, "frigate/events", fixture(t, "mqtt_events.json"))
	if err != nil {
		t.Fatal(err)
	}
	ev, ok := msg.(*EventMessage)
	if !ok {
		t.Fatalf("got %T", msg)
	}
	if ev.Type != MessageUpdate || ev.After.ID != "1607123955.475377-mxklsc" || ev.After.Camera != "front_door" {
		t.Errorf("%+v", ev)
	}
	if !ev.Before.SubLabel.IsZero() {
		t.Errorf("before sub label %+v", ev.Before.SubLabel)
	}
	if ev.After.SubLabel.Name != "John Smith" || ev.After.SubLabel.Score != 0.79 {
		t.Errorf("after sub label %+v", ev.After.SubLabel)
	}
	if ev.After.EndTime != nil {
		t.Errorf("end time %v", *ev.After.EndTime)
	}
	if ev.After.Snapshot == nil || ev.After.Snapshot.Score != 0.77546 || len(ev.After.Snapshot.Box) != 4 {
		t.Errorf("snapshot %+v", ev.After.Snapshot)
	}
	if ev.After.Attributes["face"] != 0.86 || len(ev.After.CurrentAttributes) != 1 || ev.After.CurrentAttributes[0].Label != "face" {
		t.Errorf("attributes %+v %+v", ev.After.Attributes, ev.After.CurrentAttributes)
	}
	if ev.After.RecognizedLicensePlate.Name != "ABC12345" || ev.After.PlateScore() != 0.933451 {
		t.Errorf("plate %+v", ev.After.RecognizedLicensePlate)
	}
	if !ev.After.Active || ev.After.Stationary || ev.After.PositionChanges != 2 || ev.After.AverageEstimatedSpeed != 14.31 {
		t.Errorf("motion %+v", ev.After)
	}
	want := time.Unix(1607123955, 475377000)
	if d := ev.After.StartTime.Time().Sub(want); d < -time.Microsecond || d > time.Microsecond {
		t.Errorf("start off by %v", d)
	}
	if z := ev.ZonesEntered(); len(z) != 0 {
		t.Errorf("zones entered %v", z)
	}
}

func TestPlateAsPair(t *testing.T) {
	var o TrackedObject
	err := json.Unmarshal([]byte(`{"id":"x","recognized_license_plate":["7XYZ123",0.91],"sub_label":["delivery",null],"end_time":1607123999.5}`), &o)
	if err != nil {
		t.Fatal(err)
	}
	if o.RecognizedLicensePlate.Name != "7XYZ123" || o.PlateScore() != 0.91 {
		t.Errorf("plate %+v", o.RecognizedLicensePlate)
	}
	if o.SubLabel.Name != "delivery" || o.SubLabel.Score != 0 {
		t.Errorf("sub label %+v", o.SubLabel)
	}
	if o.EndTime == nil || *o.EndTime != 1607123999.5 {
		t.Errorf("end %v", o.EndTime)
	}
}

func TestZonesEntered(t *testing.T) {
	m := EventMessage{
		Before: TrackedObject{EnteredZones: []string{"yard"}},
		After:  TrackedObject{EnteredZones: []string{"yard", "driveway", "driveway", "porch"}},
	}
	got := m.ZonesEntered()
	if len(got) != 2 || got[0] != "driveway" || got[1] != "porch" {
		t.Errorf("got %v", got)
	}
}

func TestDecodeMQTTReview(t *testing.T) {
	msg, err := DecodeMQTT("frigate/", "frigate/reviews", fixture(t, "mqtt_reviews.json"))
	if err != nil {
		t.Fatal(err)
	}
	rv := msg.(*ReviewMessage)
	if rv.Type != MessageUpdate || rv.Before.Severity != SeverityDetection || rv.After.Severity != SeverityAlert {
		t.Errorf("%+v", rv)
	}
	if !rv.BecameAlert() {
		t.Error("BecameAlert should be true")
	}
	if len(rv.After.Data.Detections) != 3 || rv.After.Data.SubLabels[0] != "Bob" || rv.After.Data.Zones[0] != "front_yard" {
		t.Errorf("data %+v", rv.After.Data)
	}
	if !rv.After.InProgress() {
		t.Error("should be in progress")
	}
	if rv.After.StartTime.Time().Unix() != 1718987129 {
		t.Errorf("start %v", rv.After.StartTime)
	}
}

func TestBecameAlert(t *testing.T) {
	alert := ReviewSegment{Severity: SeverityAlert}
	det := ReviewSegment{Severity: SeverityDetection}
	cases := []struct {
		m    ReviewMessage
		want bool
	}{
		{ReviewMessage{Type: MessageNew, Before: alert, After: alert}, true},
		{ReviewMessage{Type: MessageNew, Before: det, After: det}, false},
		{ReviewMessage{Type: MessageUpdate, Before: alert, After: alert}, false},
		{ReviewMessage{Type: MessageUpdate, Before: det, After: alert}, true},
		{ReviewMessage{Type: MessageEnd, Before: alert, After: alert}, false},
	}
	for i, c := range cases {
		if got := c.m.BecameAlert(); got != c.want {
			t.Errorf("case %d: got %v", i, got)
		}
	}
}

func TestDecodeTrackedObjectUpdates(t *testing.T) {
	var raws []json.RawMessage
	if err := json.Unmarshal(fixture(t, "mqtt_tracked_object_update.json"), &raws); err != nil {
		t.Fatal(err)
	}
	var got []*TrackedObjectUpdate
	for _, r := range raws {
		msg, err := DecodeMQTT("frigate", "frigate/tracked_object_update", r)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, msg.(*TrackedObjectUpdate))
	}
	if len(got) != 5 {
		t.Fatalf("got %d", len(got))
	}
	if got[0].Type != UpdateDescription || got[0].Description == "" {
		t.Errorf("description %+v", got[0])
	}
	if got[1].Type != UpdateFace || got[1].Name != "John" || got[1].Score != 0.95 || got[1].Timestamp.IsZero() {
		t.Errorf("face %+v", got[1])
	}
	if got[2].Type != UpdateLPR || got[2].Plate != "123ABC" || len(got[2].PlateBox) != 4 || got[2].Name != "John's Car" {
		t.Errorf("lpr %+v", got[2])
	}
	if got[3].Type != UpdateClassification || got[3].SubLabel != "delivery_person" || got[3].Model != "person_classifier" {
		t.Errorf("classification %+v", got[3])
	}
	if got[4].Attribute != "yes" {
		t.Errorf("attribute %+v", got[4])
	}
}

func TestDecodeOtherTopics(t *testing.T) {
	msg, err := DecodeMQTT("frigate", "frigate/triggers", fixture(t, "mqtt_triggers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if tr := msg.(*TriggerMessage); tr.Name != "car_trigger" || tr.EventID == "" || tr.Score != 0.85 {
		t.Errorf("%+v", tr)
	}
	msg, err = DecodeMQTT("frigate", "frigate/available", []byte("online\n"))
	if err != nil || msg != Availability("online") {
		t.Errorf("%v %v", msg, err)
	}
	for _, topic := range []string{"frigate/front_door/person", "frigate/front_door/detect/state", "other/events"} {
		if _, err := DecodeMQTT("frigate", topic, []byte("1")); !errors.Is(err, ErrUnhandledTopic) {
			t.Errorf("%s: got %v", topic, err)
		}
	}
	if _, err := DecodeMQTT("frigate", "frigate/events", []byte("{")); err == nil || errors.Is(err, ErrUnhandledTopic) {
		t.Errorf("bad json: got %v", err)
	}
}

func TestDecodeWS(t *testing.T) {
	inner := fixture(t, "mqtt_reviews.json")
	frame, _ := json.Marshal(map[string]any{"topic": "reviews", "payload": string(inner)})
	topic, msg, err := DecodeWS(frame)
	if err != nil || topic != "reviews" {
		t.Fatalf("%q %v", topic, err)
	}
	if rv := msg.(*ReviewMessage); rv.After.Camera != "front_cam" {
		t.Errorf("%+v", rv)
	}

	// Payload as an object instead of a string also works.
	frame = []byte(`{"topic":"triggers","payload":{"name":"n","camera":"c","event_id":"e","type":"thumbnail","score":0.5}}`)
	_, msg, err = DecodeWS(frame)
	if err != nil || msg.(*TriggerMessage).Camera != "c" {
		t.Fatalf("%v %v", msg, err)
	}

	topic, msg, err = DecodeWS([]byte(`{"topic":"camera_activity","payload":"{\"front_door\":{}}"}`))
	if topic != "camera_activity" || !errors.Is(err, ErrUnhandledTopic) {
		t.Fatalf("%q %v", topic, err)
	}
	if raw, ok := msg.(json.RawMessage); !ok || len(raw) == 0 {
		t.Errorf("raw %T", msg)
	}
	if _, _, err := DecodeWS([]byte("nope")); err == nil {
		t.Error("want error")
	}
}

func TestScoredName(t *testing.T) {
	cases := map[string]ScoredName{
		`null`:         {},
		`"Bob"`:        {Name: "Bob"},
		`["Bob", 0.8]`: {Name: "Bob", Score: 0.8},
		`["Bob"]`:      {Name: "Bob"},
		`[null, null]`: {},
		` ["x", 1] `:   {Name: "x", Score: 1},
	}
	for in, want := range cases {
		var got ScoredName
		if err := json.Unmarshal([]byte(in), &got); err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("%s: got %+v", in, got)
		}
	}
	for _, bad := range []string{`5`, `{}`, `[1, 2]`, `["a", "b"]`} {
		var got ScoredName
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Errorf("%s: want error", bad)
		}
	}
	b, _ := json.Marshal(struct {
		A ScoredName `json:"a"`
		B ScoredName `json:"b"`
	}{A: ScoredName{Name: "Bob", Score: 0.5}})
	if string(b) != `{"a":["Bob",0.5],"b":null}` {
		t.Errorf("marshal %s", b)
	}
}

func TestTimestamp(t *testing.T) {
	cases := map[string]float64{
		`1607123955.475377`:           1607123955.475377,
		`null`:                        0,
		`"1607123955.5"`:              1607123955.5,
		`""`:                          0,
		`"2020-12-04T23:19:15.5Z"`:    1607123955.5,
		`"2020-12-04T15:19:15-08:00"`: 1607123955,
	}
	for in, want := range cases {
		var ts Timestamp
		if err := json.Unmarshal([]byte(in), &ts); err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if float64(ts) != want {
			t.Errorf("%s: got %v", in, float64(ts))
		}
	}
	for _, bad := range []string{`"yesterday"`, `true`, `{}`, `"nan"`, `"NaN"`, `"Inf"`, `"-infinity"`} {
		var ts Timestamp
		if err := json.Unmarshal([]byte(bad), &ts); err == nil {
			t.Errorf("%s: want error", bad)
		}
	}
	if !Timestamp(0).Time().IsZero() {
		t.Error("zero should map to zero time")
	}
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e300, -1e300} {
		if got := Timestamp(f).Time(); !got.IsZero() {
			t.Errorf("Timestamp(%v).Time() = %v, want zero time", f, got)
		}
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 250_000_000, time.UTC)
	if got := TimestampOf(now).Time().UTC(); !got.Equal(now) {
		t.Errorf("round trip %v", got)
	}
	if s := Timestamp(1607123955.5).String(); s != "1607123955.5" {
		t.Errorf("string %s", s)
	}
}
