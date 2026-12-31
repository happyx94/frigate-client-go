package frigate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Recording is one recording segment of a camera, as returned by [Client.Recordings].
type Recording struct {
	ID          string    `json:"id"`
	StartTime   Timestamp `json:"start_time"`
	EndTime     Timestamp `json:"end_time"`
	Duration    float64   `json:"duration"`     // seconds
	SegmentSize float64   `json:"segment_size"` // MiB
	Motion      float64   `json:"motion"`       // motion in the segment, as Frigate counts it
	Objects     float64   `json:"objects"`      // tracked objects in the segment
	// MotionHeatmap is passed through as sent, or nil when Frigate sends none or null. Frigate 0.18
	// added it.
	MotionHeatmap json.RawMessage `json:"motion_heatmap,omitempty"`
}

// RecordingSummaryDay is one day of [Client.RecordingsSummary].
type RecordingSummaryDay struct {
	Day    string                 `json:"day"`    // YYYY-MM-DD in the requested time zone
	Events int                    `json:"events"` // events with a clip in the recorded hours of that day
	Hours  []RecordingSummaryHour `json:"hours"`  // hours with recordings, newest first
}

// RecordingSummaryHour is one hour of a [RecordingSummaryDay].
type RecordingSummaryHour struct {
	Hour     string  `json:"hour"`     // "00" to "23"
	Events   int     `json:"events"`   // events with a clip in this hour
	Motion   float64 `json:"motion"`   // sum of segment motion
	Objects  float64 `json:"objects"`  // sum of segment objects
	Duration float64 `json:"duration"` // seconds recorded
}

// RecordingGap is a time range with no recordings, from [Client.RecordingGaps].
type RecordingGap struct {
	StartTime Timestamp `json:"start_time"`
	EndTime   Timestamp `json:"end_time"`
}

// window fills in missing bounds: before defaults to now and after to one hour before it. Both are
// always sent because Frigate's own defaults are fixed when the server starts.
func recordingWindow(after, before time.Time) url.Values {
	if before.IsZero() {
		before = time.Now()
	}
	if after.IsZero() {
		after = before.Add(-time.Hour)
	}
	v := url.Values{}
	v.Set("after", TimestampOf(after).String())
	v.Set("before", TimestampOf(before).String())
	return v
}

func recordingCameras(cameras []string) string {
	if len(cameras) == 0 {
		return "all"
	}
	return strings.Join(cameras, ",")
}

func recordingTimezone(tz string) string {
	if tz == "" {
		return "utc"
	}
	return tz
}

// Recordings lists the recording segments of one camera that overlap after..before, oldest first.
// A zero before means now, and a zero after means one hour before before. A very long range can go
// over the [WithMaxResponseSize] cap and return a [*TooLargeError]; ask for it in pieces.
func (c *Client) Recordings(ctx context.Context, camera string, after, before time.Time) ([]Recording, error) {
	var out []Recording
	if err := c.GetJSON(ctx, "/"+url.PathEscape(camera)+"/recordings", recordingWindow(after, before), &out); err != nil {
		return nil, err
	}
	for i := range out {
		if bytes.Equal(out[i].MotionHeatmap, []byte("null")) {
			out[i].MotionHeatmap = nil
		}
	}
	return out, nil
}

// RecordingsSummary returns the hours with recordings for one camera, grouped by day, newest first.
// timezone is an IANA name such as "Europe/Berlin"; empty means UTC. Frigate builds the list one
// UTC offset at a time, so across a DST change it sends the older days first and splits the day of
// the change; this sorts days and hours newest first. The hour repeated when clocks go back shows up
// twice, the later one first.
func (c *Client) RecordingsSummary(ctx context.Context, camera, timezone string) ([]RecordingSummaryDay, error) {
	v := url.Values{"timezone": {recordingTimezone(timezone)}}
	var out []RecordingSummaryDay
	if err := c.GetJSON(ctx, "/"+url.PathEscape(camera)+"/recordings/summary", v, &out); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Day > out[j].Day })
	for _, d := range out {
		// Reversed first so the repeated hour lists the later one first.
		slices.Reverse(d.Hours)
		sort.SliceStable(d.Hours, func(i, j int) bool { return d.Hours[i].Hour > d.Hours[j].Hour })
	}
	return out, nil
}

// RecordingDays returns the days (YYYY-MM-DD, oldest first) that have recordings on any of cameras,
// or on any camera when cameras is empty. timezone is an IANA name; empty means UTC.
func (c *Client) RecordingDays(ctx context.Context, cameras []string, timezone string) ([]string, error) {
	v := url.Values{"cameras": {recordingCameras(cameras)}, "timezone": {recordingTimezone(timezone)}}
	var m map[string]bool
	if err := c.GetJSON(ctx, "/recordings/summary", v, &m); err != nil {
		return nil, err
	}
	days := make([]string, 0, len(m))
	for d, has := range m {
		if has {
			days = append(days, d)
		}
	}
	sort.Strings(days)
	return days, nil
}

// RecordingGaps returns the time ranges between after and before where none of cameras (any camera
// when empty) recorded. Frigate checks the range in steps of scale, rounded down to whole seconds with
// a minimum of one; zero or less uses its default of 30 seconds. Gap edges fall on those steps and are
// cut to whole seconds, so the first gap can start just before after. A long range at a small scale is
// slow on the server, one step per scale, so bounds must be after the Unix epoch and before the year 10000;
// others are refused before sending. Scale is capped at 2^31-1 seconds. Bounds default as in
// [Client.Recordings]. Needs Frigate 0.17 or newer.
func (c *Client) RecordingGaps(ctx context.Context, cameras []string, after, before time.Time, scale time.Duration) ([]RecordingGap, error) {
	for _, t := range []time.Time{after, before} {
		if !t.IsZero() && (!t.After(time.Unix(0, 0)) || t.Year() >= 10000) {
			return nil, fmt.Errorf("frigate: RecordingGaps bound %v is out of range", t)
		}
	}
	v := recordingWindow(after, before)
	v.Set("cameras", recordingCameras(cameras))
	if scale > 0 {
		s := int64(scale / time.Second)
		if s < 1 {
			s = 1
		}
		if s > math.MaxInt32 {
			s = math.MaxInt32
		}
		v.Set("scale", strconv.FormatInt(s, 10))
	}
	var out []RecordingGap
	if err := c.GetJSON(ctx, "/recordings/unavailable", v, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// pathTimes formats a start and end for a /start/{start}/end/{end} path. Frigate 0.14 routes those
// only when both times are whole or both have a decimal point; a whole start with a fractional end
// matched neither and got a 404. So when they differ, the whole one gets a ".0".
func pathTimes(start, end time.Time) (string, string) {
	s, e := TimestampOf(start).String(), TimestampOf(end).String()
	if sd, ed := strings.Contains(s, "."), strings.Contains(e, "."); sd != ed {
		if sd {
			e += ".0"
		} else {
			s += ".0"
		}
	}
	return s, e
}

func recordingClipPath(camera string, start, end time.Time) string {
	s, e := pathTimes(start, end)
	return "/" + url.PathEscape(camera) + "/start/" + s + "/end/" + e + "/clip.mp4"
}

// RecordingClipURL returns the URL of an MP4 of a camera's recordings between start and end. Both
// should be set and end after start; [Client.RecordingClip] checks that, this does not.
func (c *Client) RecordingClipURL(camera string, start, end time.Time) string {
	return c.URL(recordingClipPath(camera, start, end), nil)
}

// RecordingClip streams an MP4 of a camera's recordings between start and end. The caller must close
// it. It is not capped by [WithMaxResponseSize]. When nothing was recorded in the range, Frigate 0.17
// and later answer 400, 0.15 and 0.16 send an empty 200, and 0.14 answers 500. It copies the stream
// without re-encoding, so the clip starts at the keyframe at or before start and can run a little
// long. From 0.15 Frigate starts streaming before the clip is done, so a failure part way through
// shows up as a short file rather than an error.
func (c *Client) RecordingClip(ctx context.Context, camera string, start, end time.Time) (io.ReadCloser, error) {
	if start.IsZero() || end.IsZero() || !end.After(start) {
		return nil, errors.New("frigate: RecordingClip needs a start and an end after it")
	}
	resp, err := c.Do(ctx, http.MethodGet, recordingClipPath(camera, start, end), nil, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
