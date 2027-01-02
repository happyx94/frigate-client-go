package frigate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// Export is a saved export: an MP4 that Frigate cut from a camera's recordings and keeps until it is
// deleted.
type Export struct {
	ID         string    `json:"id"`
	Camera     string    `json:"camera"`
	Name       string    `json:"name"`
	Date       Timestamp `json:"date"`       // start of the exported range
	VideoPath  string    `json:"video_path"` // path on the Frigate host; see [Client.ExportVideoURL]
	ThumbPath  string    `json:"thumb_path"`
	InProgress bool      `json:"in_progress"`
	// CaseID is the export case the export belongs to, or empty. Cases need Frigate 0.18.
	CaseID string `json:"export_case_id,omitempty"`
}

// UnmarshalJSON reads the case from export_case, which Frigate sends as an ID in lists and as the
// whole case object for a single export, or from export_case_id.
func (e *Export) UnmarshalJSON(b []byte) error {
	type plain Export
	var aux struct {
		plain
		Case json.RawMessage `json:"export_case"`
	}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	*e = Export(aux.plain)
	if e.CaseID == "" && len(aux.Case) > 0 {
		e.CaseID = caseRef(aux.Case)
	}
	return nil
}

func caseRef(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) == nil {
		return id
	}
	var obj struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return obj.ID
	}
	return ""
}

// ExportOptions are optional settings for [Client.StartExport].
type ExportOptions struct {
	// Name is the friendly name shown in Frigate's UI. Frigate picks one when it is empty.
	Name string
	// Preview exports the low resolution preview footage instead of the recordings.
	Preview bool
	// Timelapse speeds the export up 25 times. On Frigate 0.18 it uses the custom export endpoint with
	// Frigate's default timelapse settings; older servers get the timelapse_25x playback option.
	Timelapse bool
	// CaseID puts the export in an existing export case, which needs an admin. Needs Frigate 0.18; on older servers
	// StartExport returns an error wrapping [errors.ErrUnsupported] instead of dropping it.
	CaseID string
	// Stream picks the recorded stream to export. Empty leaves the field out. Needs Frigate 0.19; older servers
	// ignore it and export the main recordings. Timelapse exports on 0.18 and later go to the custom export
	// endpoint, which has no stream choice, so it is not sent there.
	Stream ExportStream
}

// ExportStream is the recorded stream an export is cut from. Frigate 0.19 can record a camera's sub stream
// too, usually with a longer retention, so a clip can still be exported after the main recordings expired.
type ExportStream string

const (
	// ExportStreamAuto uses the main stream where it still exists and the sub stream where it doesn't. It is
	// what Frigate 0.19 does when the field is left out.
	ExportStreamAuto ExportStream = "auto"
	// ExportStreamMain exports the main stream only.
	ExportStreamMain ExportStream = "main"
	// ExportStreamSub exports the sub stream only.
	ExportStreamSub ExportStream = "sub"
)

// ExportJob is the state of a queued or recent export, from [Client.ExportJob]. Frigate 0.18 added
// export jobs and keeps finished ones for a short while only.
type ExportJob struct {
	ID              string    `json:"id"`
	Status          string    `json:"status"` // queued, running, success, failed or cancelled
	Camera          string    `json:"camera"`
	Name            string    `json:"name"`
	StartTime       Timestamp `json:"start_time"` // when it started running
	EndTime         Timestamp `json:"end_time"`
	ErrorMessage    string    `json:"error_message"`
	CurrentStep     string    `json:"current_step"`
	ProgressPercent float64   `json:"progress_percent"`
	JobType         string    `json:"job_type"`
	CaseID          string    `json:"export_case_id"`
	RequestStart    Timestamp `json:"request_start_time"` // start of the range asked for
	RequestEnd      Timestamp `json:"request_end_time"`
}

// ExportFailedError is returned by [Client.WaitForExport] when Frigate reports the export job as failed
// or cancelled.
type ExportFailedError struct {
	ID      string
	Status  string
	Message string
}

func (e *ExportFailedError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("frigate: export %s %s", e.ID, e.Status)
	}
	return fmt.Sprintf("frigate: export %s %s: %s", e.ID, e.Status, e.Message)
}

// Exports lists all exports on cameras the user can see, newest first. Export reads skip the short
// cache Frigate keeps for API answers, so they show changes made a moment ago.
func (c *Client) Exports(ctx context.Context) ([]Export, error) {
	var out []Export
	if err := c.GetJSON(fresh(ctx), "/exports", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Export returns one export. A missing one is an [*APIError] for which [IsNotFound] is true.
func (c *Client) Export(ctx context.Context, id string) (*Export, error) {
	var out Export
	err := c.GetJSON(fresh(ctx), "/exports/"+url.PathEscape(id), nil, &out)
	if err == nil {
		return &out, nil
	}
	// Frigate 0.18 answers 500 for an export that is in a case, because it can't encode the case's
	// dates. The list has the same fields, so look there before giving up. That costs a second request
	// per call, which a WaitForExport poll on such an export pays each time.
	var ae *APIError
	if errors.As(err, &ae) && ae.StatusCode == http.StatusInternalServerError {
		if list, lerr := c.Exports(ctx); lerr == nil {
			for i := range list {
				if list[i].ID == id {
					return &list[i], nil
				}
			}
		}
	}
	return nil, err
}

// ExportJob returns the job behind an export that was started recently. Needs Frigate 0.18 or newer;
// older servers answer 404.
func (c *Client) ExportJob(ctx context.Context, id string) (*ExportJob, error) {
	var out ExportJob
	if err := c.GetJSON(fresh(ctx), "/jobs/export/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func checkExportBound(t time.Time) error {
	if t.IsZero() || !t.After(time.Unix(0, 0)) || t.Year() >= 10000 {
		return fmt.Errorf("bound %v is out of range", t)
	}
	return nil
}

// StartExport asks Frigate to export a camera's footage between start and end and returns the new
// export's ID. Frigate works in whole seconds and does the work in the background; use
// [Client.WaitForExport] to wait for the file. It answers 400 when nothing was recorded in the range.
// Both bounds must be set, after the Unix epoch and before the year 10000, with end after start.
func (c *Client) StartExport(ctx context.Context, camera string, start, end time.Time, opt *ExportOptions) (string, error) {
	for _, t := range []time.Time{start, end} {
		if err := checkExportBound(t); err != nil {
			return "", fmt.Errorf("frigate: StartExport %w", err)
		}
	}
	if !end.After(start) {
		return "", errors.New("frigate: StartExport needs an end after start")
	}
	if opt == nil {
		opt = &ExportOptions{}
	}
	body := map[string]string{"source": "recordings"}
	if opt.Preview {
		body["source"] = "preview"
	}
	if opt.Name != "" {
		body["name"] = opt.Name
	}
	if opt.CaseID != "" {
		// Older servers ignore the field and would file the export under no case.
		if v, err := c.Version(ctx); err == nil && versionBefore(v, 0, 18) {
			return "", unsupported("export cases", nil)
		}
		body["export_case_id"] = opt.CaseID
	}
	s, e := pathTimes(start, end)
	tail := "/" + url.PathEscape(camera) + "/start/" + s + "/end/" + e
	if opt.Timelapse {
		id, err := c.startExport(ctx, "/export/custom"+tail, body)
		// Before 0.18 there is no custom endpoint and the route itself is missing.
		if !missingRoute(err) {
			return id, err
		}
		body["playback"] = "timelapse_25x"
	}
	if opt.Stream != "" {
		body["stream"] = string(opt.Stream)
	}
	return c.startExport(ctx, "/export"+tail, body)
}

func (c *Client) startExport(ctx context.Context, p string, body map[string]string) (string, error) {
	var r struct {
		Success  bool   `json:"success"`
		Message  string `json:"message"`
		ExportID string `json:"export_id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, p, nil, body, &r); err != nil {
		return "", err
	}
	if !r.Success || r.ExportID == "" {
		return "", fmt.Errorf("frigate: POST %s: %s", p, r.Message)
	}
	return r.ExportID, nil
}

// WaitForExport polls until the export is done and returns it. interval defaults to one second when
// zero or less. It gives up when ctx ends, so use [context.WithTimeout] for a time limit. On Frigate
// 0.18 a failed or cancelled job comes back as an [*ExportFailedError]; older servers drop a failed
// export, so the wait runs until ctx ends. On 0.18 an ID with neither an export nor a job returns the
// not-found error.
func (c *Client) WaitForExport(ctx context.Context, id string, interval time.Duration) (*Export, error) {
	if interval <= 0 {
		interval = time.Second
	}
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.C:
		}
		e, err := c.Export(ctx, id)
		switch {
		case err == nil && !e.InProgress:
			return e, nil
		case err == nil:
		case IsNotFound(err):
			// A queued export has no row yet. Frigate 0.18 can say whether the job is still coming.
			job, jerr := c.ExportJob(ctx, id)
			switch {
			case jerr == nil && (job.Status == "failed" || job.Status == "cancelled"):
				return nil, &ExportFailedError{ID: id, Status: job.Status, Message: job.ErrorMessage}
			case jerr == nil && job.Status == "success":
				return nil, err // finished, then deleted
			case jerr != nil && !IsNotFound(jerr):
				return nil, jerr
			case jerr != nil && !missingRoute(jerr):
				// 0.18 knows neither the export nor a job: a wrong ID, or a job that ended a while ago.
				return nil, err
			}
		default:
			return nil, err
		}
		t.Reset(interval)
	}
}

// RenameExport changes an export's friendly name. It needs an admin. Frigate 0.15 and older take the
// name in the path, which this handles by checking the server version first.
func (c *Client) RenameExport(ctx context.Context, id, name string) error {
	if name == "" {
		return errors.New("frigate: RenameExport needs a name")
	}
	p := "/export/" + url.PathEscape(id)
	if v, err := c.Version(ctx); err == nil && versionBefore(v, 0, 16) {
		if strings.Contains(name, "/") {
			return errors.New("frigate: this Frigate version can't take a / in an export name")
		}
		return c.action(ctx, http.MethodPatch, p+"/"+url.PathEscape(name), nil)
	}
	return c.action(ctx, http.MethodPatch, p+"/rename", map[string]string{"name": name})
}

// missingRoute reports whether err is FastAPI's own 404 for a route the server doesn't have, as opposed
// to a 404 from Frigate, which carries a message of its own.
func missingRoute(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.StatusCode == http.StatusNotFound && ae.Message == "Not Found"
}

// versionBefore reports whether a version such as "0.15.2-abc" is older than major.minor. It is false
// when v doesn't parse.
func versionBefore(v string, major, minor int) bool {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return false
	}
	ma, err1 := strconv.Atoi(parts[0])
	mi, err2 := strconv.Atoi(strings.TrimLeft(parts[1], "v"))
	if err1 != nil || err2 != nil {
		return false
	}
	return ma < major || (ma == major && mi < minor)
}

// DeleteExport deletes an export and its file. It needs an admin, and Frigate refuses while the export
// is still being written.
func (c *Client) DeleteExport(ctx context.Context, id string) error {
	return c.DeleteExports(ctx, id)
}

// DeleteExports deletes several exports and their files in one call. It needs an admin. On Frigate 0.18
// it is all or nothing: if one ID is unknown (404) or one export is still being written (400), none
// are deleted. Older servers have no bulk delete, so each export is deleted in turn and the first
// failure stops the rest.
func (c *Client) DeleteExports(ctx context.Context, ids ...string) error {
	if err := checkIDs("DeleteExports", ids); err != nil {
		return err
	}
	ids = uniqueIDs(ids)
	err := c.action(ctx, http.MethodPost, "/exports/delete", map[string][]string{"ids": ids})
	// Before 0.18 each export had its own DELETE.
	if !methodNotAllowed(err) {
		return err
	}
	for _, id := range ids {
		if err := c.action(ctx, http.MethodDelete, "/export/"+url.PathEscape(id), nil); err != nil {
			return err
		}
	}
	return nil
}

func exportFilePath(e Export) (string, error) {
	base := path.Base(e.VideoPath)
	if e.VideoPath == "" || base == "/" || base == "." {
		return "", errors.New("frigate: export has no video path")
	}
	return "/exports/" + base, nil
}

// ExportVideoURL returns the URL of an export's MP4. Frigate serves exports next to the API, behind the
// same auth. It is empty when the export has no video path.
func (c *Client) ExportVideoURL(e Export) string {
	p, err := exportFilePath(e)
	if err != nil {
		return ""
	}
	return c.rootURL(p)
}

// ExportVideo streams an export's MP4. The caller must close it. It is not capped by
// [WithMaxResponseSize]. Wait until the export is done first, or the file may be cut short.
func (c *Client) ExportVideo(ctx context.Context, e Export) (io.ReadCloser, error) {
	p, err := exportFilePath(e)
	if err != nil {
		return nil, err
	}
	resp, err := c.doURL(ctx, http.MethodGet, c.rootURL(p), nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
