package frigate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// ExportCase groups exports, for example all the clips about one incident. Frigate 0.18 added cases;
// on older servers the case calls return an error wrapping [errors.ErrUnsupported].
type ExportCase struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedAt   Timestamp `json:"created_at"`
	UpdatedAt   Timestamp `json:"updated_at"`
}

// ExportCaseUpdate is the change [Client.UpdateExportCase] makes. Nil fields stay as they are.
type ExportCaseUpdate struct {
	Name        *string
	Description *string
}

// ExportsUnassigned is the [ExportsQuery.CaseID] that matches exports in no case.
const ExportsUnassigned = "unassigned"

// ExportsQuery narrows [Client.FindExports]. Zero fields match everything.
type ExportsQuery struct {
	// CaseID keeps the exports in one case, or in none with [ExportsUnassigned].
	CaseID  string
	Cameras []string
	// After and Before bound the start of the exported range, inclusive.
	After, Before time.Time
}

func (q ExportsQuery) values() url.Values {
	v := url.Values{}
	if q.CaseID != "" {
		v.Set("export_case_id", q.CaseID)
	}
	setList(v, "cameras", q.Cameras)
	setTime(v, "start_date", q.After)
	setTime(v, "end_date", q.Before)
	return v
}

func (q ExportsQuery) match(e Export) bool {
	switch {
	case q.CaseID == ExportsUnassigned && e.CaseID != "":
		return false
	case q.CaseID != "" && q.CaseID != ExportsUnassigned && e.CaseID != q.CaseID:
		return false
	case !q.After.IsZero() && e.Date < TimestampOf(q.After):
		return false
	case !q.Before.IsZero() && e.Date > TimestampOf(q.Before):
		return false
	}
	if len(q.Cameras) == 0 {
		return true
	}
	for _, cam := range q.Cameras {
		if cam == e.Camera {
			return true
		}
	}
	return false
}

// FindExports lists the exports that match q, newest first. Frigate 0.18 filters on the server; older
// servers send every export and the filter runs here, so the answer is the same either way.
func (c *Client) FindExports(ctx context.Context, q ExportsQuery) ([]Export, error) {
	var all []Export
	if err := c.GetJSON(fresh(ctx), "/exports", q.values(), &all); err != nil {
		return nil, err
	}
	out := all[:0]
	for _, e := range all {
		if q.match(e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// unsupported says what needs Frigate 0.18. It wraps errors.ErrUnsupported only, so an older server's
// 404 for a missing route doesn't also read as [IsNotFound].
func unsupported(feature string, err error) error {
	return unsupportedSince(feature, "0.18", err)
}

func unsupportedSince(feature, version string, err error) error {
	if err == nil {
		return fmt.Errorf("frigate: %s need Frigate %s or newer: %w", feature, version, errors.ErrUnsupported)
	}
	return fmt.Errorf("frigate: %s need Frigate %s or newer: %w (server said: %v)", feature, version, errors.ErrUnsupported, err)
}

// uniqueIDs drops repeats, keeping the first of each. Frigate's bulk calls compare the number of
// exports found with the number of IDs sent, so a repeat would read as a missing export.
func uniqueIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func methodNotAllowed(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.StatusCode == http.StatusMethodNotAllowed
}

// orUnsupported turns the answer an older server gives for a missing 0.18 route into an
// unsupported error.
func orUnsupported(feature string, err error) error {
	if missingRoute(err) || methodNotAllowed(err) {
		return unsupported(feature, err)
	}
	return err
}

func checkIDs(fn string, ids []string) error {
	if len(ids) == 0 {
		return fmt.Errorf("frigate: %s needs at least one ID", fn)
	}
	for _, id := range ids {
		if id == "" {
			return fmt.Errorf("frigate: %s got an empty ID", fn)
		}
	}
	return nil
}

func casePath(id string) string { return "/cases/" + url.PathEscape(id) }

// ExportCases lists all export cases, newest first.
func (c *Client) ExportCases(ctx context.Context) ([]ExportCase, error) {
	var out []ExportCase
	if err := c.GetJSON(fresh(ctx), "/cases", nil, &out); err != nil {
		return nil, orUnsupported("export cases", err)
	}
	return out, nil
}

// ExportCase returns one export case. A missing one is an [*APIError] for which [IsNotFound] is true.
func (c *Client) ExportCase(ctx context.Context, id string) (*ExportCase, error) {
	if id == "" {
		return nil, errors.New("frigate: ExportCase needs an ID")
	}
	var out ExportCase
	if err := c.GetJSON(fresh(ctx), casePath(id), nil, &out); err != nil {
		return nil, orUnsupported("export cases", err)
	}
	return &out, nil
}

// CreateExportCase makes a new export case and returns it. It needs an admin. Frigate caps the name at
// 100 characters.
func (c *Client) CreateExportCase(ctx context.Context, name, description string) (*ExportCase, error) {
	if name == "" {
		return nil, errors.New("frigate: CreateExportCase needs a name")
	}
	body := map[string]any{"name": name}
	if description != "" {
		body["description"] = description
	}
	var out ExportCase
	if err := c.doJSON(ctx, http.MethodPost, "/cases", nil, body, &out); err != nil {
		return nil, orUnsupported("export cases", err)
	}
	return &out, nil
}

// UpdateExportCase changes a case's name, description or both. It needs an admin.
func (c *Client) UpdateExportCase(ctx context.Context, id string, u ExportCaseUpdate) error {
	if id == "" {
		return errors.New("frigate: UpdateExportCase needs an ID")
	}
	if u.Name == nil && u.Description == nil {
		return errors.New("frigate: UpdateExportCase has nothing to change")
	}
	if u.Name != nil && *u.Name == "" {
		return errors.New("frigate: UpdateExportCase can't set an empty name")
	}
	body := map[string]string{}
	if u.Name != nil {
		body["name"] = *u.Name
	}
	if u.Description != nil {
		body["description"] = *u.Description
	}
	return orUnsupported("export cases", c.action(ctx, http.MethodPatch, casePath(id), body))
}

// DeleteExportCase deletes a case. It needs an admin. With deleteExports false its exports stay and
// belong to no case; with true they are deleted too, along with any of its exports still queued.
func (c *Client) DeleteExportCase(ctx context.Context, id string, deleteExports bool) error {
	if id == "" {
		return errors.New("frigate: DeleteExportCase needs an ID")
	}
	var q url.Values
	if deleteExports {
		q = url.Values{"delete_exports": {"true"}}
	}
	var r result
	if err := c.doJSON(ctx, http.MethodDelete, casePath(id), q, nil, &r); err != nil {
		return orUnsupported("export cases", err)
	}
	if !r.Success {
		return fmt.Errorf("frigate: DELETE %s: %s", casePath(id), r.Message)
	}
	return nil
}

// AssignExports moves exports into a case, or out of any case when caseID is empty. It needs an admin
// and is all or nothing: an unknown export or case is a 404 and nothing changes.
func (c *Client) AssignExports(ctx context.Context, caseID string, ids ...string) error {
	if err := checkIDs("AssignExports", ids); err != nil {
		return err
	}
	body := map[string]any{"ids": uniqueIDs(ids), "export_case_id": nil}
	if caseID != "" {
		body["export_case_id"] = caseID
	}
	return orUnsupported("export cases", c.action(ctx, http.MethodPost, "/exports/reassign", body))
}

// ExportJobs lists the exports that are queued or running on cameras the user can see.
func (c *Client) ExportJobs(ctx context.Context) ([]ExportJob, error) {
	var out []ExportJob
	if err := c.GetJSON(fresh(ctx), "/jobs/export", nil, &out); err != nil {
		return nil, orUnsupported("export jobs", err)
	}
	return out, nil
}

// MaxBatchExports is the most items Frigate takes in one [Client.StartExports] call.
const MaxBatchExports = 50

// BatchExportItem is one export in a [Client.StartExports] call.
type BatchExportItem struct {
	Camera     string
	Start, End time.Time
	// Name is the friendly name. Frigate picks one when it is empty.
	Name string
	// ClientItemID is any string of yours, up to 128 characters, sent back in the item's result.
	ClientItemID string
}

// BatchExportOptions says which case a [Client.StartExports] batch goes into, and from which stream. With
// neither case field set the exports belong to no case.
type BatchExportOptions struct {
	// CaseID adds the exports to an existing case, which needs an admin.
	CaseID string
	// NewCaseName makes a new case for the batch when CaseID is empty. Any user who can see the
	// cameras can do this. Frigate drops the new case again if no export could be queued.
	NewCaseName        string
	NewCaseDescription string
	// Stream picks the recorded stream for every item in the batch. Empty leaves the field out. Needs Frigate
	// 0.19; 0.18 ignores it and exports the main recordings.
	Stream ExportStream
}

// BatchExportResult is Frigate's answer to [Client.StartExports].
type BatchExportResult struct {
	CaseID    string                  `json:"export_case_id"` // empty when the batch is in no case
	ExportIDs []string                `json:"export_ids"`     // the exports that were queued
	Results   []BatchExportItemResult `json:"results"`        // one per item, in request order
}

// BatchExportItemResult is the result for one item of a batch.
type BatchExportItemResult struct {
	Camera       string `json:"camera"`
	ExportID     string `json:"export_id"`
	Success      bool   `json:"success"`
	Status       string `json:"status"`
	Error        string `json:"error"`
	ItemIndex    int    `json:"item_index"`
	ClientItemID string `json:"client_item_id"`
}

// StartExports queues up to [MaxBatchExports] exports in one call, each with its own camera and time
// range, and can file them all in one case. Items Frigate can't export, such as a range with no
// recordings, fail on their own and the rest go ahead; see each item's result. Frigate answers 400
// when no item could be queued and 503 when its export queue has no room for the whole batch. Use
// [Client.WaitForExport] on each ID. Needs Frigate 0.18.
func (c *Client) StartExports(ctx context.Context, items []BatchExportItem, opt *BatchExportOptions) (*BatchExportResult, error) {
	if len(items) == 0 || len(items) > MaxBatchExports {
		return nil, fmt.Errorf("frigate: StartExports takes 1 to %d items, got %d", MaxBatchExports, len(items))
	}
	if opt == nil {
		opt = &BatchExportOptions{}
	}
	type wireItem struct {
		Camera       string    `json:"camera"`
		StartTime    Timestamp `json:"start_time"`
		EndTime      Timestamp `json:"end_time"`
		FriendlyName string    `json:"friendly_name,omitempty"`
		ClientItemID string    `json:"client_item_id,omitempty"`
	}
	body := struct {
		Items              []wireItem `json:"items"`
		ExportCaseID       string     `json:"export_case_id,omitempty"`
		NewCaseName        string     `json:"new_case_name,omitempty"`
		NewCaseDescription string     `json:"new_case_description,omitempty"`
		Stream             string     `json:"stream,omitempty"`
	}{ExportCaseID: opt.CaseID, Stream: string(opt.Stream)}
	if opt.CaseID == "" {
		body.NewCaseName = opt.NewCaseName
		if opt.NewCaseName != "" {
			body.NewCaseDescription = opt.NewCaseDescription
		}
	}
	for i, it := range items {
		if it.Camera == "" {
			return nil, fmt.Errorf("frigate: StartExports item %d has no camera", i)
		}
		for _, t := range []time.Time{it.Start, it.End} {
			if err := checkExportBound(t); err != nil {
				return nil, fmt.Errorf("frigate: StartExports item %d %w", i, err)
			}
		}
		if !it.End.After(it.Start) {
			return nil, fmt.Errorf("frigate: StartExports item %d needs an end after start", i)
		}
		body.Items = append(body.Items, wireItem{it.Camera, TimestampOf(it.Start), TimestampOf(it.End), it.Name, it.ClientItemID})
	}
	var out BatchExportResult
	if err := c.doJSON(ctx, http.MethodPost, "/exports/batch", nil, body, &out); err != nil {
		return nil, orUnsupported("batch exports", err)
	}
	return &out, nil
}

// exportThumbPath maps the thumbnail's path on the Frigate host to the path nginx serves it under.
func exportThumbPath(e Export) (string, error) {
	const media = "/media/frigate"
	if rest, ok := strings.CutPrefix(e.ThumbPath, media); ok && strings.HasPrefix(rest, "/") {
		if clean := path.Clean(rest); strings.HasPrefix(clean, "/clips/") {
			return clean, nil
		}
	}
	base := path.Base(e.ThumbPath)
	if e.ThumbPath == "" || base == "/" || base == "." || base == ".." {
		return "", errors.New("frigate: export has no thumbnail")
	}
	return "/clips/export/" + base, nil
}

// ExportThumbnailURL returns the URL of an export's thumbnail, a WebP or JPEG image served next to the API
// behind the same auth. It is empty when the export has no thumbnail.
func (c *Client) ExportThumbnailURL(e Export) string {
	p, err := exportThumbPath(e)
	if err != nil {
		return ""
	}
	return c.rootURL(p)
}

// ExportThumbnail downloads an export's thumbnail. It is capped by [WithMaxResponseSize].
func (c *Client) ExportThumbnail(ctx context.Context, e Export) ([]byte, error) {
	p, err := exportThumbPath(e)
	if err != nil {
		return nil, err
	}
	resp, err := c.doURL(ctx, http.MethodGet, c.rootURL(p), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return c.readBody(resp, http.MethodGet, p)
}

// ExportCaseArchiveURL returns the URL of a zip holding every finished export in a case.
func (c *Client) ExportCaseArchiveURL(id string) string {
	return c.URL(casePath(id)+"/download", nil)
}

// ExportCaseArchive streams a zip holding every finished export in a case that the user can see. The
// caller must close it. It is not capped by [WithMaxResponseSize]. A case with no finished exports is
// a 404.
func (c *Client) ExportCaseArchive(ctx context.Context, id string) (io.ReadCloser, error) {
	if id == "" {
		return nil, errors.New("frigate: ExportCaseArchive needs an ID")
	}
	resp, err := c.Do(ctx, http.MethodGet, casePath(id)+"/download", nil, nil)
	if err != nil {
		return nil, orUnsupported("export cases", err)
	}
	return resp.Body, nil
}
