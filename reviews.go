package frigate

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// ReviewSegment is a review item: a stretch of activity on one camera that Frigate grouped into an
// alert or a detection.
type ReviewSegment struct {
	ID        string     `json:"id"`
	Camera    string     `json:"camera"`
	StartTime Timestamp  `json:"start_time"`
	EndTime   *Timestamp `json:"end_time"` // nil while the activity is ongoing
	Severity  Severity   `json:"severity"`
	ThumbPath string     `json:"thumb_path"` // path inside the Frigate container
	Data      ReviewData `json:"data"`

	// HasBeenReviewed is per user and only set by the REST API, not in MQTT messages.
	HasBeenReviewed bool `json:"has_been_reviewed"`
}

// InProgress reports whether the activity is still going on.
func (r *ReviewSegment) InProgress() bool { return r.EndTime == nil || r.EndTime.IsZero() }

// ReviewData is the "data" object of a review item.
type ReviewData struct {
	Detections      []string        `json:"detections"` // event IDs
	Objects         []string        `json:"objects"`    // labels
	VerifiedObjects []string        `json:"verified_objects"`
	SubLabels       []string        `json:"sub_labels"`
	Zones           []string        `json:"zones"`
	Audio           []string        `json:"audio"`
	ThumbTime       Timestamp       `json:"thumb_time"`
	Metadata        json.RawMessage `json:"metadata"` // GenAI review summary, when enabled
}

// ReviewsQuery filters [Client.Reviews]. Frigate returns the last 24 hours when After and Before are
// both zero.
type ReviewsQuery struct {
	Cameras  []string
	Labels   []string
	Zones    []string
	Severity Severity
	Reviewed *bool
	After    time.Time
	Before   time.Time
	Limit    int
}

func (q ReviewsQuery) values() url.Values {
	v := url.Values{}
	setList(v, "cameras", q.Cameras)
	setList(v, "labels", q.Labels)
	setList(v, "zones", q.Zones)
	if q.Severity != "" {
		v.Set("severity", string(q.Severity))
	}
	setBool(v, "reviewed", q.Reviewed)
	setTime(v, "after", q.After)
	setTime(v, "before", q.Before)
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	return v
}

// Reviews lists review items, newest first.
func (c *Client) Reviews(ctx context.Context, q ReviewsQuery) ([]ReviewSegment, error) {
	var out []ReviewSegment
	if err := c.GetJSON(ctx, "/review", q.values(), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Review returns one review item by ID.
func (c *Client) Review(ctx context.Context, id string) (*ReviewSegment, error) {
	var out ReviewSegment
	if err := c.GetJSON(ctx, "/review/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReviewForEvent returns the review item that contains a tracked object.
func (c *Client) ReviewForEvent(ctx context.Context, eventID string) (*ReviewSegment, error) {
	var out ReviewSegment
	if err := c.GetJSON(ctx, "/review/event/"+url.PathEscape(eventID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MarkReviewed marks review items as reviewed for the current user. Marks are per user. Frigate
// queues its database writes, so a mark can take a few seconds to show up in [Client.Reviews].
func (c *Client) MarkReviewed(ctx context.Context, ids ...string) error {
	return c.markReviewed(ctx, ids, true)
}

// MarkUnreviewed clears the reviewed mark for the current user.
func (c *Client) MarkUnreviewed(ctx context.Context, ids ...string) error {
	return c.markReviewed(ctx, ids, false)
}

func (c *Client) markReviewed(ctx context.Context, ids []string, reviewed bool) error {
	fn := "MarkReviewed"
	if !reviewed {
		fn = "MarkUnreviewed"
	}
	if err := checkIDs(fn, ids); err != nil {
		return err
	}
	return c.action(ctx, http.MethodPost, "/reviews/viewed", map[string]any{"ids": uniqueIDs(ids), "reviewed": reviewed})
}

// DeleteReviews deletes review items for every user, along with every recording segment of that
// camera that overlaps them. The recordings are gone for good, not just the review items. The
// tracked objects inside stay, but their clips stop playing, since clips come from those recordings;
// snapshots stay. A review item still in progress (no end time yet) is deleted without its
// recordings, and Frigate writes it back on its next update. Needs the admin role. Unknown IDs are
// ignored and repeats are sent once.
func (c *Client) DeleteReviews(ctx context.Context, ids ...string) error {
	if err := checkIDs("DeleteReviews", ids); err != nil {
		return err
	}
	return c.action(ctx, http.MethodPost, "/reviews/delete", map[string]any{"ids": uniqueIDs(ids)})
}

// ReviewCounts are the alert and detection counts from [Client.ReviewSummary]. The reviewed counts are
// for the current user.
type ReviewCounts struct {
	ReviewedAlert     int `json:"reviewed_alert"`
	ReviewedDetection int `json:"reviewed_detection"`
	TotalAlert        int `json:"total_alert"`
	TotalDetection    int `json:"total_detection"`
}

// ReviewSummaryDay is one day of a [ReviewSummary].
type ReviewSummaryDay struct {
	Day string `json:"day"` // YYYY-MM-DD in the requested time zone
	ReviewCounts
}

// ReviewSummary is the result of [Client.ReviewSummary].
type ReviewSummary struct {
	Last24Hours ReviewCounts       `json:"last24Hours"`
	Days        []ReviewSummaryDay `json:"days"` // days with review items, newest first
}

// ReviewSummaryQuery filters [Client.ReviewSummary]. Zero fields mean all.
type ReviewSummaryQuery struct {
	Cameras []string
	Labels  []string // audio labels only count in Last24Hours
	Zones   []string // Frigate applies this to Last24Hours only, not to the days
	// Timezone is an IANA name such as "Europe/Berlin" for where days begin. Empty means UTC.
	Timezone string
}

var summaryDay = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// ReviewSummary counts alerts and detections, reviewed and total, for the last 24 hours and for each
// day that has review items. Frigate sends null sums when nothing matched; they come back as 0.
func (c *Client) ReviewSummary(ctx context.Context, q ReviewSummaryQuery) (*ReviewSummary, error) {
	v := url.Values{}
	setList(v, "cameras", q.Cameras)
	setList(v, "labels", q.Labels)
	setList(v, "zones", q.Zones)
	v.Set("timezone", recordingTimezone(q.Timezone))
	var raw json.RawMessage
	if err := c.GetJSON(ctx, "/review/summary", v, &raw); err != nil {
		return nil, err
	}
	out := &ReviewSummary{Days: []ReviewSummaryDay{}}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return out, nil // an empty or odd answer counts as nothing
	}
	for k, b := range m {
		switch {
		case k == "last24Hours":
			out.Last24Hours = reviewCounts(b)
		case summaryDay.MatchString(k):
			out.Days = append(out.Days, ReviewSummaryDay{Day: k, ReviewCounts: reviewCounts(b)})
		}
	}
	sort.Slice(out.Days, func(i, j int) bool { return out.Days[i].Day > out.Days[j].Day })
	return out, nil
}

func reviewCounts(b json.RawMessage) ReviewCounts {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	return ReviewCounts{
		ReviewedAlert:     count(m["reviewed_alert"]),
		ReviewedDetection: count(m["reviewed_detection"]),
		TotalAlert:        count(m["total_alert"]),
		TotalDetection:    count(m["total_detection"]),
	}
}

// count reads a number or a numeric string, and gives 0 for null or anything else. Values are clamped
// to 0..2^31-1.
func count(b json.RawMessage) int {
	var f float64
	if json.Unmarshal(b, &f) != nil {
		var s string
		if json.Unmarshal(b, &s) != nil {
			return 0
		}
		var err error
		if f, err = strconv.ParseFloat(s, 64); err != nil {
			return 0
		}
	}
	switch {
	case math.IsNaN(f) || f < 0:
		return 0
	case f > 1<<31-1:
		return 1<<31 - 1
	}
	return int(f)
}
