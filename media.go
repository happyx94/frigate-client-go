package frigate

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// SnapshotOptions tune [Client.EventSnapshot] and [Client.LatestFrame]. Zero values use Frigate's
// defaults.
type SnapshotOptions struct {
	BoundingBox bool // draw the object box
	Timestamp   bool // draw the timestamp
	Crop        bool // crop to the object (snapshots only)
	Height      int  // resize to this height in pixels
	Quality     int  // JPEG quality, 1 to 100
}

func (o *SnapshotOptions) values(crop bool) url.Values {
	v := url.Values{}
	if o == nil {
		return v
	}
	if o.BoundingBox {
		v.Set("bbox", "1")
	}
	if o.Timestamp {
		v.Set("timestamp", "1")
	}
	if crop && o.Crop {
		v.Set("crop", "1")
	}
	if o.Height > 0 {
		v.Set("height", strconv.Itoa(o.Height))
	}
	if o.Quality > 0 {
		v.Set("quality", strconv.Itoa(o.Quality))
	}
	return v
}

// EventSnapshot returns the best JPEG snapshot of a tracked object. It fails with a 404 APIError when
// the event has no snapshot.
func (c *Client) EventSnapshot(ctx context.Context, id string, opt *SnapshotOptions) ([]byte, error) {
	return c.getBytes(ctx, "/events/"+url.PathEscape(id)+"/snapshot.jpg", opt.values(true))
}

// SnapshotURL returns the URL of an event snapshot, for links in notifications. Viewing it needs the
// same auth as the API.
func (c *Client) SnapshotURL(id string, opt *SnapshotOptions) string {
	return c.URL("/events/"+url.PathEscape(id)+"/snapshot.jpg", opt.values(true))
}

// EventThumbnail returns the small thumbnail of a tracked object. ext is "webp" or "jpg"; empty means
// "webp".
func (c *Client) EventThumbnail(ctx context.Context, id, ext string) ([]byte, error) {
	if ext == "" {
		ext = "webp"
	}
	return c.getBytes(ctx, "/events/"+url.PathEscape(id)+"/thumbnail."+url.PathEscape(ext), nil)
}

// EventClip streams the MP4 clip of a tracked object. The caller must close it.
func (c *Client) EventClip(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := c.Do(ctx, http.MethodGet, "/events/"+url.PathEscape(id)+"/clip.mp4", nil, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// ClipURL returns the URL of an event clip.
func (c *Client) ClipURL(id string) string {
	return c.URL("/events/"+url.PathEscape(id)+"/clip.mp4", nil)
}

// ReviewClip streams the MP4 clip of a review item. The caller must close it. Needs Frigate 0.18;
// older servers answer 404. For those, cut the item's time span with [Client.RecordingClip].
func (c *Client) ReviewClip(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := c.Do(ctx, http.MethodGet, "/review/"+url.PathEscape(id)+"/clip.mp4", nil, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// LatestFrame returns the most recent JPEG frame from a camera. Crop is ignored here.
func (c *Client) LatestFrame(ctx context.Context, camera string, opt *SnapshotOptions) ([]byte, error) {
	return c.getBytes(ctx, "/"+url.PathEscape(camera)+"/latest.jpg", opt.values(false))
}
