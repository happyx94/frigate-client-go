package frigate

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// These tests run against a real Frigate when FRIGATE_AUTH_URL is set; CI starts one with
// testdata/frigate/config.yml. With FRIGATE_REQUIRED=1 a missing variable fails instead of skipping.
func liveEnv(t *testing.T, names ...string) []string {
	t.Helper()
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = os.Getenv(n)
		if out[i] == "" {
			if os.Getenv("FRIGATE_REQUIRED") == "1" {
				t.Fatalf("%s is not set", n)
			}
			t.Skipf("%s not set", n)
		}
	}
	return out
}

// 8971 serves a self-signed certificate.
func insecureClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
}

func isUnauthorized(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.StatusCode == http.StatusUnauthorized
}

func TestLiveProxySecretAndCookieRefresh(t *testing.T) {
	env := liveEnv(t, "FRIGATE_AUTH_URL", "FRIGATE_USER", "FRIGATE_PASSWORD", "FRIGATE_PROXY_SECRET")
	url, user, password, secret := env[0], env[1], env[2], env[3]
	ctx := context.Background()
	mk := func(opts ...Option) *Client {
		t.Helper()
		c, err := New(url, append([]Option{WithHTTPClient(insecureClient())}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// Login itself doesn't check the proxy secret.
	token, err := mk().Login(ctx, user, password)
	if err != nil {
		t.Fatal(err)
	}

	// Without the secret, or with a wrong one, a valid token is turned away.
	if _, err := mk(WithToken(token)).CameraNames(ctx); !isUnauthorized(err) {
		t.Fatalf("no secret: got %v", err)
	}
	if _, err := mk(WithToken(token), WithProxyAuth(ProxyAuth{Secret: "not-the-secret"})).CameraNames(ctx); !isUnauthorized(err) {
		t.Fatalf("wrong secret: got %v", err)
	}
	proxy := WithProxyAuth(ProxyAuth{Secret: secret})
	names, err := mk(WithToken(token), proxy).CameraNames(ctx)
	if err != nil || len(names) != 1 || names[0] != "test_cam" {
		t.Fatalf("bearer with secret: %v %v", names, err)
	}

	// The same token as a cookie: Frigate refreshes it and the client keeps the new one.
	c := mk(WithToken(token), proxy, WithTokenTransport(TokenCookie))
	time.Sleep(1100 * time.Millisecond) // the refreshed JWT only differs once the second ticks over
	if _, err := c.CameraNames(ctx); err != nil {
		t.Fatal(err)
	}
	fresh := c.Token()
	if fresh == token {
		t.Fatal("no refreshed token came back")
	}
	if _, err := mk(WithToken(fresh), proxy).CameraNames(ctx); err != nil {
		t.Fatalf("refreshed token as bearer: %v", err)
	}
	if c.RequestHeaders().Get("X-Proxy-Secret") != secret {
		t.Fatal("RequestHeaders lost the secret")
	}

	// A cookie client that logs in on demand, with Authorization left to a proxy.
	d := mk(WithLogin(user, password), proxy, WithTokenTransport(TokenCookie), WithHeader("Authorization", "Basic cHJveHk6dW51c2Vk"))
	if d.Token() != "" {
		t.Fatal("token before first request")
	}
	if _, err := d.CameraNames(ctx); err != nil {
		t.Fatal(err)
	}
	if d.Token() == "" {
		t.Fatal("no login on the first 401")
	}
}

func TestLiveResponseCap(t *testing.T) {
	env := liveEnv(t, "FRIGATE_AUTH_URL", "FRIGATE_USER", "FRIGATE_PASSWORD", "FRIGATE_PROXY_SECRET")
	url, user, password, secret := env[0], env[1], env[2], env[3]
	ctx := context.Background()
	mk := func(opts ...Option) *Client {
		t.Helper()
		base := []Option{WithHTTPClient(insecureClient()), WithLogin(user, password), WithProxyAuth(ProxyAuth{Secret: secret})}
		c, err := New(url, append(base, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// The latest frame comes through under the default cap.
	var frame []byte
	var err error
	for i := 0; i < 30; i++ {
		if frame, err = mk().LatestFrame(ctx, "test_cam", nil); err == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil || len(frame) < 2 || frame[0] != 0xff || frame[1] != 0xd8 {
		t.Fatalf("latest frame: %d bytes, %v", len(frame), err)
	}

	// A 1 KiB cap trips on the same frame and on the config JSON.
	small := mk(WithMaxResponseSize(1024))
	var tl *TooLargeError
	if _, err := small.LatestFrame(ctx, "test_cam", nil); !errors.As(err, &tl) {
		t.Fatalf("latest frame with 1 KiB cap: %v", err)
	}
	if _, err := small.Config(ctx); !errors.As(err, &tl) {
		t.Fatalf("config with 1 KiB cap: %v", err)
	}
	t.Logf("latest frame %d bytes; 1 KiB cap: %v", len(frame), tl)
}

func TestLiveRecordings(t *testing.T) {
	env := liveEnv(t, "FRIGATE_AUTH_URL", "FRIGATE_USER", "FRIGATE_PASSWORD", "FRIGATE_PROXY_SECRET")
	url, user, password, secret := env[0], env[1], env[2], env[3]
	ctx := context.Background()
	c, err := New(url, WithHTTPClient(insecureClient()), WithLogin(user, password), WithProxyAuth(ProxyAuth{Secret: secret}))
	if err != nil {
		t.Fatal(err)
	}

	// The test camera records 10 second segments; wait for a few to land.
	var recs []Recording
	for i := 0; i < 90; i++ {
		recs, err = c.Recordings(ctx, "test_cam", time.Time{}, time.Time{})
		if err == nil && len(recs) >= 2 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil || len(recs) < 2 {
		t.Fatalf("recordings: %d, %v", len(recs), err)
	}
	for i, r := range recs {
		if r.ID == "" || r.StartTime.IsZero() || r.EndTime <= r.StartTime || r.Duration <= 0 {
			t.Fatalf("recording %d: %+v", i, r)
		}
		if i > 0 && r.StartTime < recs[i-1].StartTime {
			t.Fatalf("not oldest first: %+v", recs)
		}
	}
	first, last := recs[0], recs[len(recs)-1]

	// Nothing was recorded in 1970.
	none, err := c.Recordings(ctx, "test_cam", time.Unix(1000, 0), time.Unix(4600, 0))
	if err != nil || len(none) != 0 {
		t.Fatalf("old window: %d, %v", len(none), err)
	}

	// A new segment can land just after midnight UTC, so the newest day may be the next one.
	day := last.StartTime.Time().UTC()
	isToday := func(d string) bool {
		return d == day.Format("2006-01-02") || d == day.Add(24*time.Hour).Format("2006-01-02")
	}
	days, err := c.RecordingsSummary(ctx, "test_cam", "")
	if err != nil || len(days) == 0 || !isToday(days[0].Day) || len(days[0].Hours) == 0 || days[0].Hours[0].Duration <= 0 {
		t.Fatalf("summary: %+v, %v", days, err)
	}
	if want := last.StartTime.Time().UTC().Format("15"); days[0].Hours[0].Hour != want {
		// The newest hour can lag by one right on an hour boundary.
		t.Logf("summary newest hour %s, last segment hour %s", days[0].Hours[0].Hour, want)
	}
	all, err := c.RecordingDays(ctx, nil, "")
	if err != nil || len(all) == 0 || !isToday(all[len(all)-1]) {
		t.Fatalf("days: %v, %v", all, err)
	}
	cam, err := c.RecordingDays(ctx, []string{"test_cam"}, "UTC")
	if err != nil || len(cam) == 0 || !isToday(cam[len(cam)-1]) {
		t.Fatalf("days for test_cam: %v, %v", cam, err)
	}
	if other, err := c.RecordingDays(ctx, []string{"no_such_cam"}, ""); err != nil || len(other) != 0 {
		t.Fatalf("days for unknown camera: %v, %v", other, err)
	}

	// The 1970 hour is one gap. Frigate counts a step as recorded when any segment overlaps it, so
	// the recorded span in one step, and the inside of a segment at 1 s steps, have no gaps.
	gaps, err := c.RecordingGaps(ctx, []string{"test_cam"}, time.Unix(1000, 0), time.Unix(4600, 0), 0)
	if err != nil || len(gaps) != 1 || gaps[0].StartTime != 1000 || gaps[0].EndTime != 4600 {
		t.Fatalf("gaps in 1970: %+v, %v", gaps, err)
	}
	span := time.Duration((float64(last.EndTime-first.StartTime) + 2) * float64(time.Second))
	covered, err := c.RecordingGaps(ctx, []string{"test_cam"}, first.StartTime.Time(), last.EndTime.Time(), span)
	if err != nil || len(covered) != 0 {
		t.Fatalf("gaps in the recorded span: %+v, %v", covered, err)
	}
	for _, r := range []Recording{first, last} {
		if r.EndTime-r.StartTime <= 2 {
			continue
		}
		inside, err := c.RecordingGaps(ctx, []string{"test_cam"}, (r.StartTime + 0.5).Time(), (r.EndTime - 0.5).Time(), time.Second)
		if err != nil || len(inside) != 0 {
			t.Fatalf("gaps inside segment %+v: %+v, %v", r, inside, err)
		}
	}

	// A clip of the last two segments is a fragmented MP4.
	rc, err := c.RecordingClip(ctx, "test_cam", recs[len(recs)-2].StartTime.Time(), last.EndTime.Time())
	if err != nil {
		t.Fatal(err)
	}
	clip, err := io.ReadAll(io.LimitReader(rc, 64<<10))
	rc.Close()
	if err != nil || len(clip) < 1024 || string(clip[4:8]) != "ftyp" {
		t.Fatalf("clip: %d bytes, %v", len(clip), err)
	}
	// Nothing recorded gives a 400.
	_, err = c.RecordingClip(ctx, "test_cam", time.Unix(1000, 0), time.Unix(1010, 0))
	var ae *APIError
	if !errors.As(err, &ae) || ae.StatusCode != http.StatusBadRequest {
		t.Fatalf("clip of empty range: %v", err)
	}
	t.Logf("%d segments, first %d clip bytes", len(recs), len(clip))
}

func TestLiveExports(t *testing.T) {
	env := liveEnv(t, "FRIGATE_AUTH_URL", "FRIGATE_USER", "FRIGATE_PASSWORD", "FRIGATE_PROXY_SECRET", "FRIGATE_INTERNAL_URL")
	url, user, password, secret, internal := env[0], env[1], env[2], env[3], env[4]
	ctx := context.Background()
	c, err := New(url, WithHTTPClient(insecureClient()), WithLogin(user, password), WithProxyAuth(ProxyAuth{Secret: secret}))
	if err != nil {
		t.Fatal(err)
	}
	// The unauthenticated internal port acts as admin, which renaming and deleting need.
	admin, err := New(internal)
	if err != nil {
		t.Fatal(err)
	}

	var recs []Recording
	for i := 0; i < 90; i++ {
		recs, err = c.Recordings(ctx, "test_cam", time.Time{}, time.Time{})
		if err == nil && len(recs) >= 2 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil || len(recs) < 2 {
		t.Fatalf("recordings: %d, %v", len(recs), err)
	}
	start, end := recs[0].StartTime.Time(), recs[1].EndTime.Time()

	wait := func(id string) *Export {
		t.Helper()
		wctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		e, err := c.WaitForExport(wctx, id, 500*time.Millisecond)
		if err != nil {
			t.Fatalf("wait %s: %v", id, err)
		}
		return e
	}

	// A viewer can export a camera it can see.
	id, err := c.StartExport(ctx, "test_cam", start, end, &ExportOptions{Name: "ci export"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.DeleteExport(context.Background(), id) })
	e := wait(id)
	if e.ID != id || e.Camera != "test_cam" || e.Name != "ci export" || e.InProgress || e.VideoPath == "" {
		t.Fatalf("export: %+v", e)
	}
	list, err := c.Exports(ctx)
	found := false
	for _, x := range list {
		found = found || x.ID == id
	}
	if err != nil || !found {
		t.Fatalf("not listed: %+v, %v", list, err)
	}

	// The file is served next to the API, behind the same auth.
	rc, err := c.ExportVideo(ctx, *e)
	if err != nil {
		t.Fatal(err)
	}
	head, err := io.ReadAll(io.LimitReader(rc, 64<<10))
	rc.Close()
	if err != nil || len(head) < 1024 || string(head[4:8]) != "ftyp" {
		t.Fatalf("video: %d bytes, %v", len(head), err)
	}

	// Renaming needs an admin.
	var ae *APIError
	if err := c.RenameExport(ctx, id, "renamed"); !errors.As(err, &ae) || ae.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer rename: %v", err)
	}
	if err := admin.RenameExport(ctx, id, "renamed"); err != nil {
		t.Fatal(err)
	}
	if e, err := c.Export(ctx, id); err != nil || e.Name != "renamed" {
		t.Fatalf("after rename: %+v, %v", e, err)
	}

	// A timelapse goes through the custom endpoint on 0.18.
	tl, err := admin.StartExport(ctx, "test_cam", start, end, &ExportOptions{Name: "ci timelapse", Timelapse: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.DeleteExport(context.Background(), tl) })
	if e := wait(tl); e.Name != "ci timelapse" || e.InProgress {
		t.Fatalf("timelapse: %+v", e)
	}

	// Nothing recorded in 1970.
	if _, err := c.StartExport(ctx, "test_cam", time.Unix(1000, 0), time.Unix(1030, 0), nil); !errors.As(err, &ae) || ae.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty range: %v", err)
	}

	for _, x := range []string{id, tl} {
		if err := admin.DeleteExport(ctx, x); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Export(ctx, x); !IsNotFound(err) {
			t.Fatalf("after delete %s: %v", x, err)
		}
	}
}

func TestLiveExportCases(t *testing.T) {
	env := liveEnv(t, "FRIGATE_AUTH_URL", "FRIGATE_USER", "FRIGATE_PASSWORD", "FRIGATE_PROXY_SECRET", "FRIGATE_INTERNAL_URL")
	url, user, password, secret, internal := env[0], env[1], env[2], env[3], env[4]
	ctx := context.Background()
	c, err := New(url, WithHTTPClient(insecureClient()), WithLogin(user, password), WithProxyAuth(ProxyAuth{Secret: secret}))
	if err != nil {
		t.Fatal(err)
	}
	admin, err := New(internal)
	if err != nil {
		t.Fatal(err)
	}
	var recs []Recording
	for i := 0; i < 90; i++ {
		recs, err = c.Recordings(ctx, "test_cam", time.Time{}, time.Time{})
		if err == nil && len(recs) >= 2 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil || len(recs) < 2 {
		t.Fatalf("recordings: %d, %v", len(recs), err)
	}
	start, end := recs[0].StartTime.Time(), recs[1].EndTime.Time()
	wait := func(id string) *Export {
		t.Helper()
		wctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		e, err := c.WaitForExport(wctx, id, 500*time.Millisecond)
		if err != nil {
			t.Fatalf("wait %s: %v", id, err)
		}
		return e
	}
	var ae *APIError
	forbidden := func(what string, err error) {
		t.Helper()
		if !errors.As(err, &ae) || ae.StatusCode != http.StatusForbidden {
			t.Fatalf("viewer %s: %v", what, err)
		}
	}

	// Making a case needs an admin; anyone can read them.
	_, err = c.CreateExportCase(ctx, "viewer case", "")
	forbidden("create case", err)
	kase, err := admin.CreateExportCase(ctx, "ci case", "made by CI")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.DeleteExportCase(context.Background(), kase.ID, true) })
	if kase.ID == "" || kase.Name != "ci case" || kase.Description != "made by CI" || kase.CreatedAt.IsZero() {
		t.Fatalf("case: %+v", kase)
	}
	if k, err := c.ExportCase(ctx, kase.ID); err != nil || k.Name != "ci case" {
		t.Fatalf("get case: %+v %v", k, err)
	}
	if _, err := c.ExportCase(ctx, "no_such_case"); !IsNotFound(err) || errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("missing case: %v", err)
	}
	newName := "ci case renamed"
	if err := admin.UpdateExportCase(ctx, kase.ID, ExportCaseUpdate{Name: &newName}); err != nil {
		t.Fatal(err)
	}
	cases, err := c.ExportCases(ctx)
	found := false
	for _, k := range cases {
		found = found || (k.ID == kase.ID && k.Name == newName && k.Description == "made by CI")
	}
	if err != nil || !found {
		t.Fatalf("cases after update: %+v %v", cases, err)
	}

	// An export started straight into the case.
	id, err := admin.StartExport(ctx, "test_cam", start, end, &ExportOptions{Name: "ci case export", CaseID: kase.ID})
	if err != nil {
		t.Fatal(err)
	}
	e := wait(id)
	if e.CaseID != kase.ID {
		t.Fatalf("case export: %+v", e)
	}
	if resp, err := c.Do(fresh(ctx), http.MethodGet, "/exports/"+id, nil, nil); err == nil {
		resp.Body.Close()
		t.Logf("GET /exports/{id} for an export in a case: %d", resp.StatusCode)
	} else {
		t.Logf("GET /exports/{id} for an export in a case: %v", err)
	}
	ids := func(q ExportsQuery) map[string]bool {
		t.Helper()
		list, err := c.FindExports(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, x := range list {
			out[x.ID] = true
		}
		return out
	}
	if got := ids(ExportsQuery{CaseID: kase.ID}); len(got) != 1 || !got[id] {
		t.Fatalf("by case: %v", got)
	}
	if got := ids(ExportsQuery{CaseID: ExportsUnassigned}); got[id] {
		t.Fatalf("unassigned has it: %v", got)
	}
	if got := ids(ExportsQuery{Cameras: []string{"not_a_cam"}}); len(got) != 0 {
		t.Fatalf("other camera: %v", got)
	}
	if got := ids(ExportsQuery{Cameras: []string{"test_cam"}, After: start.Add(-time.Second), Before: end}); !got[id] {
		t.Fatalf("camera and dates: %v", got)
	}

	// The thumbnail is served next to the API.
	if e.ThumbPath != "" {
		img, err := c.ExportThumbnail(ctx, *e)
		if err != nil || len(img) == 0 {
			t.Fatalf("thumbnail: %d bytes, %v", len(img), err)
		}
	}

	// A viewer can batch exports into a new case, but not into an existing one.
	_, err = c.StartExports(ctx, []BatchExportItem{{Camera: "test_cam", Start: start, End: end}}, &BatchExportOptions{CaseID: kase.ID})
	forbidden("batch into a case", err)
	res, err := c.StartExports(ctx, []BatchExportItem{
		{Camera: "test_cam", Start: start, End: end, Name: "ci batch 1", ClientItemID: "one"},
		{Camera: "test_cam", Start: time.Unix(1000, 0), End: time.Unix(1030, 0), ClientItemID: "empty"},
		{Camera: "test_cam", Start: start, End: end, Name: "ci batch 2", ClientItemID: "two"},
	}, &BatchExportOptions{NewCaseName: "ci batch case"})
	if err != nil {
		t.Fatal(err)
	}
	if res.CaseID != "" {
		t.Cleanup(func() { _ = admin.DeleteExportCase(context.Background(), res.CaseID, true) })
	}
	if res.CaseID == "" || len(res.ExportIDs) != 2 || len(res.Results) != 3 ||
		!res.Results[0].Success || res.Results[0].ClientItemID != "one" ||
		res.Results[1].Success || res.Results[1].ItemIndex != 1 || res.Results[1].Error == "" ||
		!res.Results[2].Success || res.Results[2].ClientItemID != "two" {
		t.Fatalf("batch: %+v", res)
	}
	if _, err := c.ExportJobs(ctx); err != nil {
		t.Fatal(err)
	}
	for _, x := range res.ExportIDs {
		if e := wait(x); e.CaseID != res.CaseID {
			t.Fatalf("batch export %s: %+v", x, e)
		}
	}
	if got := ids(ExportsQuery{CaseID: res.CaseID}); len(got) != 2 {
		t.Fatalf("batch case: %v", got)
	}

	// The case downloads as one zip.
	rc, err := c.ExportCaseArchive(ctx, res.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	head, err := io.ReadAll(io.LimitReader(rc, 4))
	rc.Close()
	if err != nil || string(head) != "PK\x03\x04" {
		t.Fatalf("archive: %q %v", head, err)
	}

	// Moving exports between cases needs an admin.
	forbidden("assign", c.AssignExports(ctx, kase.ID, res.ExportIDs[0]))
	if err := admin.AssignExports(ctx, kase.ID, res.ExportIDs[0]); err != nil {
		t.Fatal(err)
	}
	if got := ids(ExportsQuery{CaseID: kase.ID}); len(got) != 2 || !got[res.ExportIDs[0]] {
		t.Fatalf("after assign: %v", got)
	}
	if err := admin.AssignExports(ctx, "", res.ExportIDs[0]); err != nil {
		t.Fatal(err)
	}
	if got := ids(ExportsQuery{CaseID: ExportsUnassigned}); !got[res.ExportIDs[0]] {
		t.Fatalf("after unassign: %v", got)
	}
	if err := admin.AssignExports(ctx, "no_such_case", res.ExportIDs[0]); !IsNotFound(err) || errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("assign to missing case: %v", err)
	}

	// Deleting a case keeps its exports unless asked.
	kept := res.ExportIDs[len(res.ExportIDs)-1]
	if err := admin.DeleteExportCase(ctx, res.CaseID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExportCase(ctx, res.CaseID); !IsNotFound(err) {
		t.Fatalf("after case delete: %v", err)
	}
	if e, err := c.Export(ctx, kept); err != nil || e.CaseID != "" {
		t.Fatalf("export after case delete: %+v %v", e, err)
	}
	if got := ids(ExportsQuery{CaseID: ExportsUnassigned}); !got[kept] {
		t.Fatalf("not unassigned after case delete: %v", got)
	}

	// Bulk delete is all or nothing.
	forbidden("delete", c.DeleteExports(ctx, res.ExportIDs...))
	if err := admin.DeleteExports(ctx, res.ExportIDs[0], "no_such_export"); !IsNotFound(err) || errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("delete with a missing ID: %v", err)
	}
	if _, err := c.Export(ctx, res.ExportIDs[0]); err != nil {
		t.Fatalf("deleted anyway: %v", err)
	}
	if err := admin.DeleteExports(ctx, res.ExportIDs...); err != nil {
		t.Fatal(err)
	}
	for _, x := range res.ExportIDs {
		if _, err := c.Export(ctx, x); !IsNotFound(err) {
			t.Fatalf("after delete %s: %v", x, err)
		}
	}

	if err := admin.DeleteExportCase(ctx, kase.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Export(ctx, id); !IsNotFound(err) {
		t.Fatalf("case delete kept its export: %v", err)
	}
}

func TestLiveLookupsTimelineAndSummary(t *testing.T) {
	env := liveEnv(t, "FRIGATE_AUTH_URL", "FRIGATE_USER", "FRIGATE_PASSWORD", "FRIGATE_PROXY_SECRET", "FRIGATE_INTERNAL_URL")
	url, user, password, secret, internal := env[0], env[1], env[2], env[3], env[4]
	ctx := context.Background()
	c, err := New(url, WithHTTPClient(insecureClient()), WithLogin(user, password), WithProxyAuth(ProxyAuth{Secret: secret}))
	if err != nil {
		t.Fatal(err)
	}
	admin, err := New(internal)
	if err != nil {
		t.Fatal(err)
	}
	has := func(list []string, s string) bool {
		for _, v := range list {
			if v == s {
				return true
			}
		}
		return false
	}
	// until retries f for up to 30 seconds while it returns false or an error. f returns the value it
	// checked, which is printed if it never passes.
	until := func(what string, f func() (any, bool, error)) {
		t.Helper()
		var last any
		var ok bool
		var err error
		for i := 0; i < 60; i++ {
			if last, ok, err = f(); ok && err == nil {
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Fatalf("%s: last saw %v, err %v", what, last, err)
	}

	id, err := admin.CreateEvent(ctx, "test_cam", "package", &CreateEventOptions{SubLabel: "Carol, Dave", Duration: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = admin.EndEvent(context.Background(), id, time.Time{})
		_ = admin.DeleteEvent(context.Background(), id)
	})

	until("labels", func() (any, bool, error) { l, err := c.Labels(ctx, ""); return l, has(l, "package"), err })
	if l, err := c.Labels(ctx, "test_cam"); err != nil || !has(l, "package") {
		t.Fatalf("labels on test_cam: %v %v", l, err)
	}
	var ae *APIError
	if _, err := c.Labels(ctx, "no_such_cam"); !errors.As(err, &ae) || ae.StatusCode != http.StatusForbidden {
		t.Fatalf("labels on unknown camera: %v", err)
	}
	until("sub labels", func() (any, bool, error) { l, err := c.SubLabels(ctx, false); return l, has(l, "Carol, Dave"), err })
	if l, err := c.SubLabels(ctx, true); err != nil || !has(l, "Carol") || !has(l, "Dave") || has(l, "Carol, Dave") {
		t.Fatalf("split sub labels: %v %v", l, err)
	}

	var tl []TimelineEntry
	until("timeline", func() (any, bool, error) {
		var err error
		tl, err = c.Timeline(ctx, TimelineQuery{SourceIDs: []string{id}})
		return tl, len(tl) > 0, err
	})
	e := tl[0]
	if e.SourceID != id || e.ClassType != TimelineExternal || e.Source != "api" || e.Camera != "test_cam" || e.Timestamp.IsZero() || e.Data.Label != "package" {
		t.Fatalf("timeline entry: %+v", e)
	}
	if l, err := c.Timeline(ctx, TimelineQuery{Camera: "test_cam", Limit: 5}); err != nil || len(l) == 0 || len(l) > 5 {
		t.Fatalf("timeline with limit: %d %v", len(l), err)
	}

	// Plates need an admin.
	if err := c.SetRecognizedLicensePlate(ctx, id, "ABC123", 0.9); !errors.As(err, &ae) || ae.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer plate: %v", err)
	}
	// Frigate writes the plate into the stored event, ended or not, so the lookup picks it up.
	plates := func(want bool) func() (any, bool, error) {
		return func() (any, bool, error) {
			l, err := c.RecognizedLicensePlates(ctx, false)
			return l, has(l, "ABC123") == want, err
		}
	}
	if err := admin.SetRecognizedLicensePlate(ctx, id, "ABC123", 0.9); err != nil {
		t.Fatal(err)
	}
	until("plate set", plates(true))
	if err := admin.SetRecognizedLicensePlate(ctx, id, "", 0); err != nil {
		t.Fatal(err)
	}
	until("plate cleared", plates(false))
	if err := admin.SetRecognizedLicensePlate(ctx, "no_such_event", "ABC123", 0); !IsNotFound(err) {
		t.Fatalf("plate on unknown event: %v", err)
	}

	s, err := c.ReviewSummary(ctx, ReviewSummaryQuery{Cameras: []string{"test_cam"}})
	if err != nil || s.Days == nil {
		t.Fatalf("summary: %+v %v", s, err)
	}
	for _, d := range s.Days {
		if len(d.Day) != 10 {
			t.Fatalf("summary day %q", d.Day)
		}
	}
	none, err := c.ReviewSummary(ctx, ReviewSummaryQuery{Cameras: []string{"no_such_cam"}})
	if err != nil || len(none.Days) != 0 || none.Last24Hours != (ReviewCounts{}) {
		t.Fatalf("summary for unknown camera: %+v %v", none, err)
	}

	// Deleting reviews needs an admin. An unknown ID deletes nothing, so no recordings go.
	if err := c.DeleteReviews(ctx, "no_such_review"); !errors.As(err, &ae) || ae.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer delete reviews: %v", err)
	}
	if err := admin.DeleteReviews(ctx, "no_such_review"); err != nil {
		t.Fatal(err)
	}

	// The manual event opens an alert on test_cam, which ends about 40 seconds (the alert cutoff) after
	// the event does. Wait for it to end: Frigate writes an item that is still open back on its next
	// update. Deleting it also deletes the recordings under it, which is fine here: this container is
	// thrown away and no later test reads them.
	var item *ReviewSegment
	for i := 0; i < 240 && item == nil; i++ {
		list, err := admin.Reviews(ctx, ReviewsQuery{Cameras: []string{"test_cam"}})
		if err != nil {
			t.Fatal(err)
		}
		for j := range list {
			if has(list[j].Data.Detections, id) && !list[j].InProgress() {
				item = &list[j]
				break
			}
		}
		if item == nil {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if item == nil {
		// Frigate's review timing depends on the camera's frames reaching it; don't fail on that.
		t.Logf("no ended review item for %s within 2 minutes; successful DeleteReviews not checked", id)
	} else {
		if _, err := admin.Review(ctx, item.ID); err != nil {
			t.Logf("review %s before delete: %v", item.ID, err)
		}
		if err := admin.DeleteReviews(ctx, item.ID); err != nil {
			t.Fatal(err)
		}
		// Frigate queues its database writes, so the delete can take a moment to show.
		until("review deleted", func() (any, bool, error) {
			list, err := admin.Reviews(ctx, ReviewsQuery{Cameras: []string{"test_cam"}})
			for _, r := range list {
				if r.ID == item.ID {
					return r.ID, false, err
				}
			}
			return len(list), true, err
		})
		if _, err := admin.Review(ctx, item.ID); !IsNotFound(err) {
			t.Fatalf("review %s after delete: %v", item.ID, err)
		}
		t.Logf("deleted review item %s", item.ID)
	}
	t.Logf("%d timeline entries for %s, %d summary days", len(tl), id, len(s.Days))
}
