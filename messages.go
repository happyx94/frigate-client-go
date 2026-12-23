package frigate

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// DefaultTopicPrefix is Frigate's default mqtt.topic_prefix.
const DefaultTopicPrefix = "frigate"

// Topics Frigate publishes structured JSON on, without the prefix. The websocket uses the same names.
const (
	TopicEvents              = "events"
	TopicReviews             = "reviews"
	TopicTrackedObjectUpdate = "tracked_object_update"
	TopicTriggers            = "triggers"
	TopicAvailable           = "available"
)

// Message types in the "type" field of events and reviews messages.
const (
	MessageNew    = "new"
	MessageUpdate = "update"
	MessageEnd    = "end"
)

// EventMessage is a frigate/events message: one tracked object changed.
type EventMessage struct {
	Type   string        `json:"type"` // new, update or end
	Before TrackedObject `json:"before"`
	After  TrackedObject `json:"after"`
}

// TrackedObject is the live state of a tracked object in an [EventMessage]. Boxes and regions are in
// pixels as [x1, y1, x2, y2], unlike the relative boxes in [EventData].
type TrackedObject struct {
	ID            string     `json:"id"`
	Camera        string     `json:"camera"`
	FrameTime     Timestamp  `json:"frame_time"`
	Snapshot      *Snapshot  `json:"snapshot"`
	Label         string     `json:"label"`
	SubLabel      ScoredName `json:"sub_label"`
	TopScore      float64    `json:"top_score"`
	FalsePositive bool       `json:"false_positive"`
	StartTime     Timestamp  `json:"start_time"`
	EndTime       *Timestamp `json:"end_time"`
	Score         float64    `json:"score"`
	Box           []float64  `json:"box"`
	Area          float64    `json:"area"`
	Ratio         float64    `json:"ratio"`
	Region        []float64  `json:"region"`

	Active           bool `json:"active"`
	Stationary       bool `json:"stationary"`
	MotionlessCount  int  `json:"motionless_count"`
	PositionChanges  int  `json:"position_changes"`
	PendingLoitering bool `json:"pending_loitering"`

	CurrentZones []string `json:"current_zones"`
	EnteredZones []string `json:"entered_zones"`

	HasClip     bool `json:"has_clip"`
	HasSnapshot bool `json:"has_snapshot"`

	// Attributes is the top score per attribute label seen on the object so far, like "face".
	Attributes        map[string]float64 `json:"attributes"`
	CurrentAttributes []Attribute        `json:"current_attributes"`

	MaxSeverity           string  `json:"max_severity"`
	CurrentEstimatedSpeed float64 `json:"current_estimated_speed"`
	AverageEstimatedSpeed float64 `json:"average_estimated_speed"`
	VelocityAngle         float64 `json:"velocity_angle"`

	// RecognizedLicensePlate is a plate read on a car. Frigate sends either a plain string next to
	// RecognizedLicensePlateScore, or a [plate, score] pair; both land here.
	RecognizedLicensePlate      ScoredName `json:"recognized_license_plate"`
	RecognizedLicensePlateScore float64    `json:"recognized_license_plate_score"`
}

// Snapshot is the best frame Frigate has kept for a tracked object so far.
type Snapshot struct {
	FrameTime  Timestamp   `json:"frame_time"`
	Box        []float64   `json:"box"`
	Area       float64     `json:"area"`
	Region     []float64   `json:"region"`
	Score      float64     `json:"score"`
	Attributes []Attribute `json:"attributes"`
}

// PlateScore returns the license plate score from whichever field Frigate filled in.
func (o *TrackedObject) PlateScore() float64 {
	if o.RecognizedLicensePlate.Score > 0 {
		return o.RecognizedLicensePlate.Score
	}
	return o.RecognizedLicensePlateScore
}

// ZonesEntered returns the zones in after that the object was not in before, which is what most
// "person entered the driveway" rules want.
func (m *EventMessage) ZonesEntered() []string {
	seen := make(map[string]bool, len(m.Before.EnteredZones))
	for _, z := range m.Before.EnteredZones {
		seen[z] = true
	}
	var out []string
	for _, z := range m.After.EnteredZones {
		if !seen[z] {
			out = append(out, z)
			seen[z] = true
		}
	}
	return out
}

// ReviewMessage is a frigate/reviews message: a review item started, changed or ended.
type ReviewMessage struct {
	Type   string        `json:"type"` // new, update or end
	Before ReviewSegment `json:"before"`
	After  ReviewSegment `json:"after"`
}

// BecameAlert reports whether this update raised the item from a detection to an alert.
func (m *ReviewMessage) BecameAlert() bool {
	return m.After.Severity == SeverityAlert && (m.Type == MessageNew || m.Before.Severity != SeverityAlert)
}

// TrackedObjectUpdate is a frigate/tracked_object_update message. Which fields are set depends on
// Type.
type TrackedObjectUpdate struct {
	// Type is "description" (GenAI), "face", "lpr", or "classification".
	Type      string    `json:"type"`
	ID        string    `json:"id"` // event ID of the tracked object
	Camera    string    `json:"camera"`
	Timestamp Timestamp `json:"timestamp"`

	Description string `json:"description"` // description

	Name  string  `json:"name"`  // face, lpr: known person or plate name, empty when unknown
	Score float64 `json:"score"` // face, lpr, classification

	Plate    string    `json:"plate"`     // lpr
	PlateBox []float64 `json:"plate_box"` // lpr

	Model     string `json:"model"`     // classification
	SubLabel  string `json:"sub_label"` // classification, sub label type
	Attribute string `json:"attribute"` // classification, attribute type
}

// Update types in TrackedObjectUpdate.Type.
const (
	UpdateDescription    = "description"
	UpdateFace           = "face"
	UpdateLPR            = "lpr"
	UpdateClassification = "classification"
)

// TriggerMessage is a frigate/triggers message from a semantic search trigger.
type TriggerMessage struct {
	Name    string  `json:"name"`
	Camera  string  `json:"camera"`
	EventID string  `json:"event_id"`
	Type    string  `json:"type"`
	Score   float64 `json:"score"`
}

// Availability is the frigate/available payload: "online", "stopped" or "offline".
type Availability string

// ErrUnhandledTopic is returned by the Decode functions for topics this package has no type for,
// such as per-camera counts and ON/OFF states. Those payloads are plain strings.
var ErrUnhandledTopic = errors.New("frigate: no decoder for topic")

// DecodeMQTT decodes a message from Frigate's MQTT broker. prefix is the configured topic prefix,
// usually [DefaultTopicPrefix]. It returns *EventMessage, *ReviewMessage, *TrackedObjectUpdate,
// *TriggerMessage or Availability, or ErrUnhandledTopic.
func DecodeMQTT(prefix, topic string, payload []byte) (any, error) {
	prefix = strings.TrimSuffix(prefix, "/")
	name, ok := strings.CutPrefix(topic, prefix+"/")
	if !ok {
		return nil, fmt.Errorf("%w: %q is outside prefix %q", ErrUnhandledTopic, topic, prefix)
	}
	return decode(name, payload)
}

// DecodeWS decodes one frame from Frigate's websocket at /ws. Frames are
// {"topic": "...", "payload": ...} where the payload is often JSON inside a string. It returns the
// topic and the same types as [DecodeMQTT]. For topics without a decoder it returns the topic, the raw
// payload as json.RawMessage, and ErrUnhandledTopic.
func DecodeWS(frame []byte) (string, any, error) {
	var env struct {
		Topic   string          `json:"topic"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(frame, &env); err != nil {
		return "", nil, fmt.Errorf("frigate: bad websocket frame: %w", err)
	}
	payload := []byte(env.Payload)
	var s string
	if len(payload) > 0 && payload[0] == '"' && json.Unmarshal(payload, &s) == nil {
		payload = []byte(s)
	}
	msg, err := decode(env.Topic, payload)
	if errors.Is(err, ErrUnhandledTopic) {
		return env.Topic, env.Payload, err
	}
	return env.Topic, msg, err
}

func decode(name string, payload []byte) (any, error) {
	var v any
	switch name {
	case TopicEvents:
		v = new(EventMessage)
	case TopicReviews:
		v = new(ReviewMessage)
	case TopicTrackedObjectUpdate:
		v = new(TrackedObjectUpdate)
	case TopicTriggers:
		v = new(TriggerMessage)
	case TopicAvailable:
		return Availability(strings.TrimSpace(string(payload))), nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnhandledTopic, name)
	}
	if err := json.Unmarshal(payload, v); err != nil {
		return nil, fmt.Errorf("frigate: decode %s: %w", name, err)
	}
	return v, nil
}
