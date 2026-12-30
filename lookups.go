package frigate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

// Labels lists the labels that have tracked objects, on one camera or, with camera empty, on all the
// cameras the user can see. The list is sorted. A camera that isn't configured or allowed gives a 403
// [*APIError].
func (c *Client) Labels(ctx context.Context, camera string) ([]string, error) {
	var v url.Values
	if camera != "" {
		v = url.Values{"camera": {camera}}
	}
	return c.stringList(ctx, "/labels", v)
}

// SubLabels lists the sub labels in use, sorted. Frigate stores several names on one object joined, as
// "Alice, Bob"; splitJoined lists each name on its own instead.
func (c *Client) SubLabels(ctx context.Context, splitJoined bool) ([]string, error) {
	return c.stringList(ctx, "/sub_labels", splitQuery(splitJoined))
}

// RecognizedLicensePlates lists the recognized license plates in use, sorted. splitJoined works as in
// [Client.SubLabels]. On servers older than Frigate 0.16 it returns an error wrapping
// [errors.ErrUnsupported].
func (c *Client) RecognizedLicensePlates(ctx context.Context, splitJoined bool) ([]string, error) {
	l, err := c.stringList(ctx, "/recognized_license_plates", splitQuery(splitJoined))
	if err != nil {
		// Before 0.16 this path lands on the camera stream route, which answers 404 "Camera not found".
		if missingRoute(err) || cameraNotFound(err) {
			return nil, unsupportedSince("recognized license plates", "0.16", err)
		}
		return nil, err
	}
	return l, nil
}

func cameraNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.StatusCode == http.StatusNotFound && ae.Message == "Camera not found"
}

func splitQuery(split bool) url.Values {
	if !split {
		return nil
	}
	return url.Values{"split_joined": {"1"}}
}

// stringList reads a JSON array of strings, skipping anything that isn't a string. An answer that
// isn't an array gives an empty list.
func (c *Client) stringList(ctx context.Context, path string, v url.Values) ([]string, error) {
	var raw []json.RawMessage
	if err := c.GetJSON(ctx, path, v, (*lenientList)(&raw)); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(raw))
	for _, b := range raw {
		var s string
		if len(b) > 0 && b[0] == '"' && json.Unmarshal(b, &s) == nil {
			out = append(out, s)
		}
	}
	return out, nil
}

// lenientList decodes a JSON array and treats anything else as empty.
type lenientList []json.RawMessage

func (l *lenientList) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '[' {
		*l = nil
		return nil
	}
	return json.Unmarshal(b, (*[]json.RawMessage)(l))
}

// TimelineClass says what a [TimelineEntry] records.
type TimelineClass string

// Timeline entry classes.
const (
	TimelineVisible     TimelineClass = "visible"      // first seen
	TimelineEnteredZone TimelineClass = "entered_zone" // Data.Zones has the zones it is in
	TimelineActive      TimelineClass = "active"       // moving again after being stationary
	TimelineStationary  TimelineClass = "stationary"
	TimelineAttribute   TimelineClass = "attribute" // Data.Attribute has what was seen, such as "face"
	TimelineGone        TimelineClass = "gone"
	TimelineHeard       TimelineClass = "heard"    // audio event
	TimelineExternal    TimelineClass = "external" // manual event from the API
)

// TimelineEntry is one thing that happened to a tracked object or manual event.
type TimelineEntry struct {
	Timestamp Timestamp     `json:"timestamp"`
	Camera    string        `json:"camera"`
	Source    string        `json:"source"`    // "tracked_object", "audio" or "api" (manual events)
	SourceID  string        `json:"source_id"` // the tracked object or event ID
	ClassType TimelineClass `json:"class_type"`
	Data      TimelineData  `json:"data"`
}

// TimelineData is the "data" object of a [TimelineEntry]. Which fields are set depends on ClassType.
// Boxes and regions are relative to the frame (0 to 1), as [x, y, width, height]. A field Frigate sent
// in another shape is left zero; Raw has the object as sent.
type TimelineData struct {
	Label         string
	SubLabel      ScoredName // a name, or [name, score] for tracked objects
	Box           []float64
	Region        []float64
	Score         float64
	ComputedScore float64
	TopScore      float64
	Zones         []string
	Attribute     []string // Frigate sends one name as a string; a list is accepted too
	AttributeBox  []float64
	Raw           json.RawMessage
}

// UnmarshalJSON decodes each known field on its own, so one odd field doesn't fail the entry.
func (d *TimelineData) UnmarshalJSON(b []byte) error {
	*d = TimelineData{}
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	d.Raw = append(json.RawMessage(nil), bytes.TrimSpace(b)...)
	field(m, "label", &d.Label)
	field(m, "sub_label", &d.SubLabel)
	field(m, "box", &d.Box)
	field(m, "region", &d.Region)
	field(m, "score", &d.Score)
	field(m, "computed_score", &d.ComputedScore)
	field(m, "top_score", &d.TopScore)
	field(m, "zones", &d.Zones)
	field(m, "attribute_box", &d.AttributeBox)
	var one string
	if json.Unmarshal(m["attribute"], &one) == nil {
		if one != "" {
			d.Attribute = []string{one}
		}
	} else {
		field(m, "attribute", &d.Attribute)
	}
	return nil
}

// field decodes m[key] into dst, leaving dst alone when the key is missing or doesn't decode.
func field[T any](m map[string]json.RawMessage, key string, dst *T) {
	b, ok := m[key]
	if !ok {
		return
	}
	var v T
	if json.Unmarshal(b, &v) == nil {
		*dst = v
	}
}

// MarshalJSON writes Raw when it is set, so a decoded entry round-trips unchanged. Otherwise it writes
// the set fields under Frigate's names. Once Raw is set, edits to the other fields are ignored; clear Raw
// to encode them.
func (d TimelineData) MarshalJSON() ([]byte, error) {
	if len(d.Raw) > 0 {
		return d.Raw, nil
	}
	m := map[string]any{}
	set := func(key string, v any, ok bool) {
		if ok {
			m[key] = v
		}
	}
	set("label", d.Label, d.Label != "")
	set("sub_label", d.SubLabel, !d.SubLabel.IsZero())
	set("box", d.Box, d.Box != nil)
	set("region", d.Region, d.Region != nil)
	set("score", d.Score, d.Score != 0)
	set("computed_score", d.ComputedScore, d.ComputedScore != 0)
	set("top_score", d.TopScore, d.TopScore != 0)
	set("zones", d.Zones, d.Zones != nil)
	set("attribute", d.Attribute, d.Attribute != nil)
	set("attribute_box", d.AttributeBox, d.AttributeBox != nil)
	return json.Marshal(m)
}

// TimelineQuery filters [Client.Timeline]. Zero fields are left out of the request.
type TimelineQuery struct {
	Camera    string   // one camera; an unknown camera gives an empty list
	SourceIDs []string // tracked object or manual event IDs
	Limit     int      // Frigate's default is 100
}

// Timeline lists what happened to tracked objects and manual events, oldest first: seen, entered a
// zone, stopped, moved again, got an attribute, gone. Pass SourceIDs for the story of specific objects.
// Frigate applies Limit after sorting, so without SourceIDs you get the oldest entries it has. Entries
// that don't decode are skipped.
func (c *Client) Timeline(ctx context.Context, q TimelineQuery) ([]TimelineEntry, error) {
	v := url.Values{}
	if q.Camera != "" {
		v.Set("camera", q.Camera)
	}
	setList(v, "source_id", q.SourceIDs)
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	var raw []json.RawMessage
	if err := c.GetJSON(ctx, "/timeline", v, (*lenientList)(&raw)); err != nil {
		return nil, err
	}
	out := make([]TimelineEntry, 0, len(raw))
	for _, b := range raw {
		if len(b) == 0 || b[0] != '{' {
			continue
		}
		var e TimelineEntry
		if json.Unmarshal(b, &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}
