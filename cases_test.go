package frigate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestExportCaseField(t *testing.T) {
	for name, raw := range map[string]string{
		"id":     `{"id":"x","export_case":"case1"}`,
		"object": `{"id":"x","export_case":{"id":"case1","name":"n","created_at":"2026-12-28 10:00:00"}}`,
		"newkey": `{"id":"x","export_case_id":"case1"}`,
	} {
		var e Export
		if err := json.Unmarshal([]byte(raw), &e); err != nil || e.CaseID != "case1" || e.ID != "x" {
			t.Fatalf("%s: %+v %v", name, e, err)
		}
	}
	var e Export
	if err := json.Unmarshal([]byte(exportJSON), &e); err != nil || e.CaseID != "" || e.Name != "Gate" {
		t.Fatalf("null: %+v %v", e, err)
	}
	// Encoding and decoding again keeps the case.
	b, _ := json.Marshal(Export{ID: "x", CaseID: "case1"})
	var back Export
	if err := json.Unmarshal(b, &back); err != nil || back.CaseID != "case1" {
		t.Fatalf("round trip %s: %+v %v", b, back, err)
	}
}

func TestExportFallsBackToListOn500(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/exports/in_case", "/api/exports/gone":
			w.WriteHeader(500)
			w.Write([]byte("Internal Server Error"))
		case "/api/exports":
			w.Write([]byte(`[{"id":"in_case","camera":"cam","export_case":"c1","in_progress":false}]`))
		}
	})
	e, err := c.Export(context.Background(), "in_case")
	if err != nil || e.CaseID != "c1" {
		t.Fatalf("%+v %v", e, err)
	}
	var ae *APIError
	if _, err := c.Export(context.Background(), "gone"); !errors.As(err, &ae) || ae.StatusCode != 500 {
		t.Fatalf("not in list: %v", err)
	}
}

func TestFindExports(t *testing.T) {
	var query string
	all := `[{"id":"a","camera":"cam1","date":100,"export_case":"c1"},
		{"id":"b","camera":"cam2","date":200,"export_case":null},
		{"id":"c","camera":"cam1","date":300,"export_case":"c2"}]`
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Cache-Bypass") != "1" {
			t.Error("no cache bypass")
		}
		query = r.URL.RawQuery
		w.Write([]byte(all)) // like a pre 0.18 server, which ignores the filters
	})
	ids := func(q ExportsQuery) string {
		t.Helper()
		list, err := c.FindExports(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range list {
			out = append(out, e.ID)
		}
		return strings.Join(out, ",")
	}
	if got := ids(ExportsQuery{}); got != "a,b,c" || query != "" {
		t.Fatalf("all: %s %q", got, query)
	}
	if got := ids(ExportsQuery{CaseID: "c1"}); got != "a" || query != "export_case_id=c1" {
		t.Fatalf("case: %s %q", got, query)
	}
	if got := ids(ExportsQuery{CaseID: ExportsUnassigned}); got != "b" {
		t.Fatalf("unassigned: %s", got)
	}
	if got := ids(ExportsQuery{Cameras: []string{"cam1", "x"}}); got != "a,c" || query != "cameras=cam1%2Cx" {
		t.Fatalf("cameras: %s %q", got, query)
	}
	if got := ids(ExportsQuery{After: time.Unix(200, 0), Before: time.Unix(300, 0)}); got != "b,c" || query != "end_date=300&start_date=200" {
		t.Fatalf("dates: %s %q", got, query)
	}
}

func TestExportCases(t *testing.T) {
	type call struct{ method, path, query, body string }
	var calls []call
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, call{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(b)})
		caseJSON := `{"id":"c1","name":"Porch","description":null,"created_at":1766900000.5,"updated_at":1766900001}`
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET /api/cases":
			w.Write([]byte(`[` + caseJSON + `]`))
		case "GET /api/cases/c1", "POST /api/cases":
			w.Write([]byte(caseJSON))
		case "GET /api/cases/nope":
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"message":"Export case not found"}`))
		default:
			w.Write([]byte(`{"success":true,"message":"ok"}`))
		}
	})
	ctx := context.Background()
	list, err := c.ExportCases(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "Porch" || list[0].CreatedAt != 1766900000.5 || list[0].Description != "" {
		t.Fatalf("%+v %v", list, err)
	}
	if k, err := c.ExportCase(ctx, "c1"); err != nil || k.ID != "c1" {
		t.Fatalf("%+v %v", k, err)
	}
	if _, err := c.ExportCase(ctx, "nope"); !IsNotFound(err) || errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := c.CreateExportCase(ctx, "Porch", "boxes"); err != nil {
		t.Fatal(err)
	}
	name, desc := "Porch 2", ""
	if err := c.UpdateExportCase(ctx, "c1", ExportCaseUpdate{Name: &name, Description: &desc}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteExportCase(ctx, "c1", false); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteExportCase(ctx, "c1", true); err != nil {
		t.Fatal(err)
	}
	if err := c.AssignExports(ctx, "c1", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := c.AssignExports(ctx, "", "a", "a"); err != nil {
		t.Fatal(err)
	}
	want := []call{
		{"GET", "/api/cases", "", ""},
		{"GET", "/api/cases/c1", "", ""},
		{"GET", "/api/cases/nope", "", ""},
		{"POST", "/api/cases", "", `{"description":"boxes","name":"Porch"}`},
		{"PATCH", "/api/cases/c1", "", `{"description":"","name":"Porch 2"}`},
		{"DELETE", "/api/cases/c1", "", ""},
		{"DELETE", "/api/cases/c1", "delete_exports=true", ""},
		{"POST", "/api/exports/reassign", "", `{"export_case_id":"c1","ids":["a","b"]}`},
		{"POST", "/api/exports/reassign", "", `{"export_case_id":null,"ids":["a"]}`},
	}
	if len(calls) != len(want) {
		t.Fatalf("calls: %+v", calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d: got %+v want %+v", i, calls[i], want[i])
		}
	}

	// Argument checks happen before anything is sent.
	n := len(calls)
	empty := ""
	for _, err := range []error{
		c.UpdateExportCase(ctx, "c1", ExportCaseUpdate{}),
		c.UpdateExportCase(ctx, "c1", ExportCaseUpdate{Name: &empty}),
		c.AssignExports(ctx, "c1"),
		c.AssignExports(ctx, "c1", ""),
		c.DeleteExports(ctx),
		c.DeleteExportCase(ctx, "", false),
	} {
		if err == nil {
			t.Fatal("bad arguments went through")
		}
	}
	if _, err := c.CreateExportCase(ctx, "", ""); err == nil {
		t.Fatal("empty name went through")
	}
	if len(calls) != n {
		t.Fatalf("sent %d requests for bad arguments", len(calls)-n)
	}
}

func TestExportCasesUnsupported(t *testing.T) {
	// A 0.17 server: no /cases route at all, and the 0.18 POST routes collide with GET /exports/{id}.
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cases/empty/download" {
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"message":"No exports available to download."}`))
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/exports/") {
			w.WriteHeader(405)
			w.Write([]byte(`{"detail":"Method Not Allowed"}`))
			return
		}
		if r.URL.Path == "/api/version" {
			w.Write([]byte(`0.17.1-abc`))
			return
		}
		w.WriteHeader(404)
		w.Write([]byte(`{"detail":"Not Found"}`))
	})
	ctx := context.Background()
	_, e1 := c.ExportCases(ctx)
	_, e2 := c.CreateExportCase(ctx, "x", "")
	_, e3 := c.ExportJobs(ctx)
	_, e4 := c.StartExports(ctx, []BatchExportItem{{Camera: "cam", Start: time.Unix(100, 0), End: time.Unix(200, 0)}}, nil)
	_, e5 := c.StartExport(ctx, "cam", time.Unix(100, 0), time.Unix(200, 0), &ExportOptions{CaseID: "c1"})
	_, e6 := c.ExportCaseArchive(ctx, "c1")
	name := "x"
	for i, err := range []error{e1, e2, e3, e4, e5, e6, c.AssignExports(ctx, "c1", "a"), c.DeleteExportCase(ctx, "c1", false),
		c.UpdateExportCase(ctx, "c1", ExportCaseUpdate{Name: &name})} {
		if !errors.Is(err, errors.ErrUnsupported) || IsNotFound(err) {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	// Frigate's own 404 stays a plain not-found.
	if _, err := c.ExportCaseArchive(ctx, "empty"); !IsNotFound(err) || errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("empty case: %v", err)
	}
}

func TestDeleteExportsFallback(t *testing.T) {
	var got []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.EscapedPath())
		if r.Method == http.MethodPost {
			w.WriteHeader(405)
			w.Write([]byte(`{"detail":"Method Not Allowed"}`))
			return
		}
		if r.URL.EscapedPath() == "/api/export/bad" {
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"message":"Export not found."}`))
			return
		}
		w.Write([]byte(`{"success":true,"message":"ok"}`))
	})
	err := c.DeleteExports(context.Background(), "a", "a", "bad", "c")
	want := "POST /api/exports/delete,DELETE /api/export/a,DELETE /api/export/bad"
	if !IsNotFound(err) || strings.Join(got, ",") != want {
		t.Fatalf("%v %v", got, err)
	}
}

func TestExportJobs(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/jobs/export" || r.Header.Get("X-Cache-Bypass") != "1" {
			t.Errorf("%s %v", r.URL.Path, r.Header)
		}
		w.Write([]byte(`[{"id":"cam_x","job_type":"export","status":"running","camera":"cam","name":null,
			"export_case_id":"c1","request_start_time":100,"request_end_time":200,"start_time":150.5,
			"end_time":null,"error_message":null,"results":null,"current_step":"encoding","progress_percent":42.5}]`))
	})
	jobs, err := c.ExportJobs(context.Background())
	if err != nil || len(jobs) != 1 {
		t.Fatalf("%+v %v", jobs, err)
	}
	j := jobs[0]
	if j.Status != "running" || j.CaseID != "c1" || j.RequestStart != 100 || j.RequestEnd != 200 || j.ProgressPercent != 42.5 || j.JobType != "export" || !j.EndTime.IsZero() {
		t.Fatalf("%+v", j)
	}
}

func TestStartExports(t *testing.T) {
	var body map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/exports/batch" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		body = nil
		json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(202)
		w.Write([]byte(`{"export_case_id":"newcase","export_ids":["cam_a"],"results":[
			{"camera":"cam","export_id":"cam_a","success":true,"status":"queued","error":null,"item_index":0,"client_item_id":"one"},
			{"camera":"cam","export_id":null,"success":false,"status":null,"error":"No recordings found for time range","item_index":1,"client_item_id":null}]}`))
	})
	ctx := context.Background()
	items := []BatchExportItem{
		{Camera: "cam", Start: time.Unix(100, 0), End: time.Unix(160, 500e6), Name: "first", ClientItemID: "one"},
		{Camera: "cam", Start: time.Unix(1000, 0), End: time.Unix(1060, 0)},
	}
	res, err := c.StartExports(ctx, items, &BatchExportOptions{NewCaseName: "Porch", NewCaseDescription: "boxes"})
	if err != nil {
		t.Fatal(err)
	}
	if res.CaseID != "newcase" || len(res.ExportIDs) != 1 || len(res.Results) != 2 || !res.Results[0].Success ||
		res.Results[0].ClientItemID != "one" || res.Results[1].Success || res.Results[1].ItemIndex != 1 || res.Results[1].Error == "" {
		t.Fatalf("%+v", res)
	}
	b, _ := json.Marshal(body)
	want := `{"items":[{"camera":"cam","client_item_id":"one","end_time":160.5,"friendly_name":"first","start_time":100},{"camera":"cam","end_time":1060,"start_time":1000}],"new_case_description":"boxes","new_case_name":"Porch"}`
	if string(b) != want {
		t.Fatalf("body %s", b)
	}
	// An existing case wins over a new one.
	if _, err := c.StartExports(ctx, items[:1], &BatchExportOptions{CaseID: "c1", NewCaseName: "ignored"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(body); !strings.Contains(string(b), `"export_case_id":"c1"`) || strings.Contains(string(b), "new_case") {
		t.Fatalf("body %s", b)
	}

	full := make([]BatchExportItem, MaxBatchExports)
	for i := range full {
		full[i] = BatchExportItem{Camera: "cam", Start: time.Unix(100, 0), End: time.Unix(200, 0)}
	}
	if _, err := c.StartExports(ctx, full, nil); err != nil || len(body["items"].([]any)) != MaxBatchExports {
		t.Fatalf("full batch: %v", err)
	}

	bad := [][]BatchExportItem{
		nil,
		make([]BatchExportItem, MaxBatchExports+1),
		{{Start: time.Unix(100, 0), End: time.Unix(200, 0)}},
		{{Camera: "cam", Start: time.Unix(200, 0), End: time.Unix(100, 0)}},
		{{Camera: "cam", End: time.Unix(100, 0)}},
	}
	for i, b := range bad {
		if _, err := c.StartExports(ctx, b, nil); err == nil {
			t.Fatalf("bad batch %d went through", i)
		}
	}
}

func TestStartExportWithCase(t *testing.T) {
	var body map[string]string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/version" {
			w.Write([]byte(`0.18.4-abc`))
			return
		}
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{"success":true,"message":"Export queued.","export_id":"cam_q","status":"queued"}`))
	})
	id, err := c.StartExport(context.Background(), "cam", time.Unix(100, 0), time.Unix(200, 0), &ExportOptions{CaseID: "c1"})
	if err != nil || id != "cam_q" || body["export_case_id"] != "c1" {
		t.Fatalf("%s %v %v", id, body, err)
	}
}

func TestExportThumbnailAndArchive(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/clips/export/cam_ab12cd.webp":
			w.Write([]byte("RIFF0000WEBP"))
		case "/api/cases/c1/download":
			w.Write([]byte("PK\x03\x04zip"))
		default:
			w.WriteHeader(404)
		}
	})
	var e Export
	json.Unmarshal([]byte(exportJSON), &e)
	if u := c.ExportThumbnailURL(e); !strings.HasSuffix(u, "/clips/export/cam_ab12cd.webp") || strings.Contains(u, "/api/") {
		t.Fatalf("url %s", u)
	}
	img, err := c.ExportThumbnail(context.Background(), e)
	if err != nil || string(img) != "RIFF0000WEBP" {
		t.Fatalf("%q %v", img, err)
	}
	// A path outside the media root still maps to the export thumbnail folder.
	if u := c.ExportThumbnailURL(Export{ThumbPath: "/elsewhere/x.webp"}); !strings.HasSuffix(u, "/clips/export/x.webp") {
		t.Fatalf("url %s", u)
	}
	if c.ExportThumbnailURL(Export{}) != "" || c.ExportThumbnailURL(Export{ThumbPath: "/media/frigate/clips/../../etc/x.webp"}) == "" {
		t.Fatal("empty or odd thumb path")
	}
	if u := c.ExportThumbnailURL(Export{ThumbPath: "/media/frigate/clips/../../etc/x.webp"}); !strings.HasSuffix(u, "/clips/export/x.webp") {
		t.Fatalf("dot dot url %s", u)
	}
	if u := c.ExportThumbnailURL(Export{ThumbPath: "/media/frigate/clips/.."}); u != "" {
		t.Fatalf("trailing dot dot url %s", u)
	}
	if u := c.ExportThumbnailURL(Export{ThumbPath: "/media/frigate/clips/export/imp.jpg"}); !strings.HasSuffix(u, "/clips/export/imp.jpg") {
		t.Fatalf("jpg url %s", u)
	}
	if u := c.ExportCaseArchiveURL("c1"); !strings.HasSuffix(u, "/api/cases/c1/download") {
		t.Fatalf("archive url %s", u)
	}
	rc, err := c.ExportCaseArchive(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if !strings.HasPrefix(string(b), "PK\x03\x04") {
		t.Fatalf("archive %q", b)
	}
}

func TestStartExportsStream(t *testing.T) {
	var body map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body = nil
		json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(202)
		w.Write([]byte(`{"export_case_id":null,"export_ids":["cam_a"],"results":[{"camera":"cam","export_id":"cam_a","success":true,"status":"queued","item_index":0}]}`))
	})
	ctx := context.Background()
	items := []BatchExportItem{{Camera: "cam", Start: time.Unix(100, 0), End: time.Unix(200, 0)}}
	if _, err := c.StartExports(ctx, items, &BatchExportOptions{Stream: ExportStreamAuto}); err != nil {
		t.Fatal(err)
	}
	if body["stream"] != "auto" {
		t.Fatalf("body %v", body)
	}
	if _, err := c.StartExports(ctx, items, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["stream"]; ok {
		t.Fatalf("body %v", body)
	}
}
