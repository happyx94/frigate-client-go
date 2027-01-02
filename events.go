package frigate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Event is a tracked object as stored by Frigate and returned by /api/events.
type Event struct {
	ID            string     `json:"id"`
	Camera        string     `json:"camera"`
	Label         string     `json:"label"`
	SubLabel      string     `json:"sub_label"`
	StartTime     Timestamp  `json:"start_time"`
	EndTime       *Timestamp `json:"end_time"` // nil while the object is still tracked
	FalsePositive bool       `json:"false_positive"`
	Zones         []string   `json:"zones"`
	// Deprecated: Frigate 0.18 no longer fills this in. Use Client.EventThumbnail.
	Thumbnail          string    `json:"thumbnail"`
	HasClip            bool      `json:"has_clip"`
	HasSnapshot        bool      `json:"has_snapshot"`
	RetainIndefinitely bool      `json:"retain_indefinitely"`
	PlusID             string    `json:"plus_id"`
	ModelHash          string    `json:"model_hash"`
	ModelType          string    `json:"model_type"`
	DetectorType       string    `json:"detector_type"`
	Data               EventData `json:"data"`
}

// InProgress reports whether Frigate is still tracking the object.
func (e *Event) InProgress() bool { return e.EndTime == nil || e.EndTime.IsZero() }

// Duration returns how long the object was tracked, or 0 while it is in progress.
func (e *Event) Duration() time.Duration {
	if e.InProgress() {
		return 0
	}
	return time.Duration((float64(*e.EndTime) - float64(e.StartTime)) * float64(time.Second))
}

// EventData is the "data" object of an Event. Boxes and regions are relative to the frame (0 to 1),
// as [x, y, width, height].
type EventData struct {
	Type                        string          `json:"type"` // "object" for detections, "api" for manual events
	Box                         []float64       `json:"box"`
	Region                      []float64       `json:"region"`
	Score                       float64         `json:"score"`
	TopScore                    float64         `json:"top_score"`
	Attributes                  []Attribute     `json:"attributes"`
	SubLabelScore               float64         `json:"sub_label_score"`
	RecognizedLicensePlate      string          `json:"recognized_license_plate"`
	RecognizedLicensePlateScore float64         `json:"recognized_license_plate_score"`
	Description                 string          `json:"description"` // set by GenAI or SetDescription
	AverageEstimatedSpeed       float64         `json:"average_estimated_speed"`
	VelocityAngle               float64         `json:"velocity_angle"`
	MaxSeverity                 string          `json:"max_severity"`
	PathData                    json.RawMessage `json:"path_data"`
}

// EventsQuery filters [Client.Events]. Zero fields are left out of the request.
type EventsQuery struct {
	Cameras   []string
	Labels    []string
	SubLabels []string
	Zones     []string
	After     time.Time // started after
	Before    time.Time // started before
	Limit     int       // Frigate's default is 100
	Offset    int

	HasClip     *bool
	HasSnapshot *bool
	InProgress  *bool
	// Favorites keeps retained events only.
	//
	// Deprecated: removed in Frigate 0.19, along with RetainEvent. Older servers still take it.
	Favorites *bool

	MinScore float64
	MaxScore float64

	// Deprecated: IncludeThumbnails asked older Frigate versions to inline a base64 thumbnail in each
	// event. Frigate 0.18 ignores it. Use Client.EventThumbnail instead. It is sent as 0 unless set.
	IncludeThumbnails bool

	// Sort is passed through, for example "date_desc", "date_asc", "score_desc".
	Sort string
}

// Bool returns a pointer to v, for the optional filters in queries.
func Bool(v bool) *bool { return &v }

func (q EventsQuery) values() url.Values {
	v := url.Values{}
	setList(v, "cameras", q.Cameras)
	setList(v, "labels", q.Labels)
	setList(v, "sub_labels", q.SubLabels)
	setList(v, "zones", q.Zones)
	setTime(v, "after", q.After)
	setTime(v, "before", q.Before)
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	setBool(v, "has_clip", q.HasClip)
	setBool(v, "has_snapshot", q.HasSnapshot)
	setBool(v, "in_progress", q.InProgress)
	setBool(v, "favorites", q.Favorites)
	if q.MinScore > 0 {
		v.Set("min_score", strconv.FormatFloat(q.MinScore, 'f', -1, 64))
	}
	if q.MaxScore > 0 {
		v.Set("max_score", strconv.FormatFloat(q.MaxScore, 'f', -1, 64))
	}
	if q.IncludeThumbnails {
		v.Set("include_thumbnails", "1")
	} else {
		v.Set("include_thumbnails", "0")
	}
	if q.Sort != "" {
		v.Set("sort", q.Sort)
	}
	return v
}

func setList(v url.Values, key string, list []string) {
	if len(list) > 0 {
		v.Set(key, strings.Join(list, ","))
	}
}

func setTime(v url.Values, key string, t time.Time) {
	if !t.IsZero() {
		v.Set(key, TimestampOf(t).String())
	}
}

func setBool(v url.Values, key string, b *bool) {
	if b == nil {
		return
	}
	if *b {
		v.Set(key, "1")
	} else {
		v.Set(key, "0")
	}
}

// Events lists tracked objects, newest first unless Sort says otherwise.
func (c *Client) Events(ctx context.Context, q EventsQuery) ([]Event, error) {
	var out []Event
	if err := c.GetJSON(ctx, "/events", q.values(), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Event returns one tracked object by ID.
func (c *Client) Event(ctx context.Context, id string) (*Event, error) {
	var out Event
	if err := c.GetJSON(ctx, "/events/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteEvent deletes a tracked object and its media.
func (c *Client) DeleteEvent(ctx context.Context, id string) error {
	return c.action(ctx, http.MethodDelete, "/events/"+url.PathEscape(id), nil)
}

// SetSubLabel sets the sub label of a tracked object, for example a name from your own face or plate
// recognizer. Pass a score of 0 to leave it out. An empty subLabel clears it.
func (c *Client) SetSubLabel(ctx context.Context, id, subLabel string, score float64) error {
	body := map[string]any{"subLabel": subLabel}
	if score > 0 {
		body["subLabelScore"] = score
	}
	return c.action(ctx, http.MethodPost, "/events/"+url.PathEscape(id)+"/sub_label", body)
}

// SetRecognizedLicensePlate sets the recognized license plate of a tracked object, like SetSubLabel
// does for names. Pass a score above 0 and up to 1, or 0 to leave it out. An empty plate clears the
// plate and its score. A plate over 100 characters or an out-of-range score returns an error before
// sending. Needs the admin role. Frigate applies it in
// the background, so [Client.Event] can show the old plate for a moment. On servers older than
// Frigate 0.16 it returns an error wrapping [errors.ErrUnsupported].
func (c *Client) SetRecognizedLicensePlate(ctx context.Context, id, plate string, score float64) error {
	// Frigate counts characters as Python does, one per code point.
	if utf8.RuneCountInString(plate) > 100 {
		return errors.New("frigate: license plate is longer than 100 characters")
	}
	body := map[string]any{"recognizedLicensePlate": plate}
	if plate != "" && score != 0 {
		if math.IsNaN(score) || score < 0 || score > 1 {
			return fmt.Errorf("frigate: license plate score must be above 0 and at most 1, got %v", score)
		}
		body["recognizedLicensePlateScore"] = score
	}
	err := c.action(ctx, http.MethodPost, "/events/"+url.PathEscape(id)+"/recognized_license_plate", body)
	if missingRoute(err) || methodNotAllowed(err) {
		return unsupportedSince("recognized license plates", "0.16", err)
	}
	return err
}

// SetDescription replaces the description of a tracked object.
func (c *Client) SetDescription(ctx context.Context, id, description string) error {
	return c.action(ctx, http.MethodPost, "/events/"+url.PathEscape(id)+"/description", map[string]any{"description": description})
}

// RetainEvent marks a tracked object to be kept forever, or clears the mark.
//
// Deprecated: removed in Frigate 0.19. Frigate 0.18 and older still have it. To keep a clip past
// retention, export it with [Client.StartExport].
func (c *Client) RetainEvent(ctx context.Context, id string, retain bool) error {
	method := http.MethodPost
	if !retain {
		method = http.MethodDelete
	}
	return c.action(ctx, method, "/events/"+url.PathEscape(id)+"/retain", nil)
}

// CreateEventOptions are the optional fields for [Client.CreateEvent].
type CreateEventOptions struct {
	SubLabel string
	Score    float64

	// Duration is how long the event lasts. Zero uses Frigate's default of 30 seconds.
	Duration time.Duration
	// Open keeps the event going until you call EndEvent. It overrides Duration.
	Open bool
	// PreCapture is how much video before now to include. Zero uses the camera's setting.
	PreCapture time.Duration
	// SkipRecording creates the event without keeping a recording for it.
	SkipRecording bool
}

// CreateEvent starts a manual event on a camera, for example from a doorbell button, and returns its
// ID.
func (c *Client) CreateEvent(ctx context.Context, camera, label string, opt *CreateEventOptions) (string, error) {
	if opt == nil {
		opt = &CreateEventOptions{}
	}
	body := map[string]any{"include_recording": !opt.SkipRecording}
	if opt.SubLabel != "" {
		body["sub_label"] = opt.SubLabel
	}
	if opt.Score > 0 {
		body["score"] = opt.Score
	}
	switch {
	case opt.Open:
		body["duration"] = nil
	case opt.Duration > 0:
		body["duration"] = int((opt.Duration + time.Second - 1) / time.Second)
	}
	if opt.PreCapture > 0 {
		body["pre_capture"] = int(opt.PreCapture / time.Second)
	}
	var r struct {
		result
		EventID string `json:"event_id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/events/"+url.PathEscape(camera)+"/"+url.PathEscape(label)+"/create", nil, body, &r); err != nil {
		return "", err
	}
	if !r.Success {
		return "", &APIError{StatusCode: http.StatusOK, Message: r.Message}
	}
	return r.EventID, nil
}

// EndEvent ends a manual event. A zero end time means now.
func (c *Client) EndEvent(ctx context.Context, id string, end time.Time) error {
	body := map[string]any{"end_time": nil}
	if !end.IsZero() {
		body["end_time"] = float64(TimestampOf(end))
	}
	return c.action(ctx, http.MethodPut, "/events/"+url.PathEscape(id)+"/end", body)
}
