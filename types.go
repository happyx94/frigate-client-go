package frigate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"
)

// Timestamp is a Frigate time: Unix seconds with a fractional part, as Frigate sends it.
type Timestamp float64

// TimestampOf converts t to a Timestamp.
func TimestampOf(t time.Time) Timestamp {
	return Timestamp(float64(t.Unix()) + float64(t.Nanosecond())/1e9)
}

// Time returns ts as a time.Time in the local zone, rounded to the microsecond, which is the
// precision Frigate works in. The zero Timestamp, and one that is NaN, infinite or too large for
// int64 seconds, returns the zero time.Time.
func (ts Timestamp) Time() time.Time {
	f := float64(ts)
	if f == 0 || math.IsNaN(f) || math.Abs(f) >= 1<<63 {
		return time.Time{}
	}
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), 0).Add(time.Duration(math.Round(frac*1e6)) * time.Microsecond)
}

// IsZero reports whether ts is unset.
func (ts Timestamp) IsZero() bool { return ts == 0 }

// String formats ts the way Frigate puts it in IDs and URLs.
func (ts Timestamp) String() string {
	return strconv.FormatFloat(float64(ts), 'f', -1, 64)
}

// UnmarshalJSON accepts a number, a numeric string, an RFC 3339 string or null.
func (ts *Timestamp) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		*ts = 0
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			*ts = 0
			return nil
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return fmt.Errorf("frigate: bad timestamp %q", s)
			}
			*ts = Timestamp(f)
			return nil
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return fmt.Errorf("frigate: bad timestamp %q", s)
		}
		*ts = TimestampOf(t)
		return nil
	}
	var f float64
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("frigate: bad timestamp %s", b)
	}
	*ts = Timestamp(f)
	return nil
}

// ScoredName is a label with the score it was recognized with, such as a sub label or a license plate.
//
// Frigate sends these as ["name", score] on MQTT and as a plain string in some REST responses. Both
// forms decode here, and null decodes to the zero value.
type ScoredName struct {
	Name  string
	Score float64
}

// IsZero reports whether no name is set.
func (s ScoredName) IsZero() bool { return s.Name == "" }

// String returns the name.
func (s ScoredName) String() string { return s.Name }

// UnmarshalJSON accepts null, "name" or ["name", score].
func (s *ScoredName) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	*s = ScoredName{}
	switch {
	case bytes.Equal(b, []byte("null")):
		return nil
	case len(b) > 0 && b[0] == '"':
		return json.Unmarshal(b, &s.Name)
	case len(b) > 0 && b[0] == '[':
		var parts []json.RawMessage
		if err := json.Unmarshal(b, &parts); err != nil {
			return err
		}
		if len(parts) > 0 {
			var name *string
			if err := json.Unmarshal(parts[0], &name); err != nil {
				return fmt.Errorf("frigate: bad scored name %s", b)
			}
			if name != nil {
				s.Name = *name
			}
		}
		if len(parts) > 1 {
			var score *float64
			if err := json.Unmarshal(parts[1], &score); err != nil {
				return fmt.Errorf("frigate: bad scored name %s", b)
			}
			if score != nil {
				s.Score = *score
			}
		}
		return nil
	}
	return fmt.Errorf("frigate: bad scored name %s", b)
}

// MarshalJSON writes null for the zero value and ["name", score] otherwise.
func (s ScoredName) MarshalJSON() ([]byte, error) {
	if s.IsZero() {
		return []byte("null"), nil
	}
	return json.Marshal([]any{s.Name, s.Score})
}

// Attribute is a sub-object Frigate saw on a tracked object, such as a face or a license plate.
type Attribute struct {
	Label string    `json:"label"`
	Box   []float64 `json:"box"`
	Score float64   `json:"score"`
}

// Severity is how Frigate ranks a review item.
type Severity string

// Review severities.
const (
	SeverityAlert     Severity = "alert"
	SeverityDetection Severity = "detection"
)
