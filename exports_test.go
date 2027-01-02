package frigate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const exportJSON = `{"id":"cam_ab12cd","camera":"cam","name":"Gate","date":1766900000.0,
	"video_path":"/media/frigate/exports/cam_ab12cd.mp4","thumb_path":"/media/frigate/clips/export/cam_ab12cd.webp",
	"in_progress":false,"export_case":null}`

func TestExportsListAndGet(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		// Frigate's nginx caches JSON GETs for a few seconds; export reads skip that.
		if r.Header.Get("X-Cache-Bypass") != "1" {
			w.WriteHeader(500)
			return
		}
		switch r.URL.EscapedPath() {
		case "/api/exports":
			w.Write([]byte(`[` + exportJSON + `,{"id":"b","camera":"cam","name":"","date":1766800000,"video_path":"/media/frigate/exports/b.mp4","thumb_path":"","in_progress":true}]`))
		case "/api/exports/cam_ab12cd":
			w.Write([]byte(exportJSON))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"message":"Export not found"}`))
		}
	})
	ctx := context.Background()
	list, err := c.Exports(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "Gate" || list[0].Date != 1766900000 || list[0].InProgress || !list[1].InProgress {
		t.Fatalf("%+v %v", list, err)
	}
	e, err := c.Export(ctx, "cam_ab12cd")
	if err != nil || e.VideoPath != "/media/frigate/exports/cam_ab12cd.mp4" || e.Camera != "cam" {
		t.Fatalf("%+v %v", e, err)
	}
	if _, err := c.Export(ctx, "nope"); !IsNotFound(err) {
		t.Fatalf("missing: %v", err)
	}
}

func TestStartExport(t *testing.T) {
	var paths []string
	var bodies []map[string]string
	custom := true
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		paths = append(paths, r.URL.EscapedPath())
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		if strings.HasPrefix(r.URL.Path, "/api/export/custom/") && !custom {
			w.WriteHeader(404)
			w.Write([]byte(`{"detail":"Not Found"}`))
			return
		}
		w.WriteHeader(202)
		w.Write([]byte(`{"success":true,"message":"Export queued.","export_id":"front_door_x1y2z3","status":"queued"}`))
	})
	ctx := context.Background()
	start, end := time.Unix(1766900000, 0), time.Unix(1766900030, 500_000_000)

	id, err := c.StartExport(ctx, "front door", start, end, nil)
	if err != nil || id != "front_door_x1y2z3" {
		t.Fatal(id, err)
	}
	if paths[0] != "/api/export/front%20door/start/1766900000.0/end/1766900030.5" || bodies[0]["source"] != "recordings" || len(bodies[0]) != 1 {
		t.Fatalf("%v %v", paths, bodies)
	}

	// Timelapse on 0.18 uses the custom endpoint.
	if _, err := c.StartExport(ctx, "front door", start, end, &ExportOptions{Name: "Gate", Preview: true, Timelapse: true}); err != nil {
		t.Fatal(err)
	}
	if paths[1] != "/api/export/custom/front%20door/start/1766900000.0/end/1766900030.5" || bodies[1]["name"] != "Gate" ||
		bodies[1]["source"] != "preview" || bodies[1]["playback"] != "" {
		t.Fatalf("%v %v", paths[1], bodies[1])
	}

	// Older servers have no custom route, so it falls back to the playback option.
	custom = false
	if _, err := c.StartExport(ctx, "front door", start, end, &ExportOptions{Timelapse: true}); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 4 || paths[3] != "/api/export/front%20door/start/1766900000.0/end/1766900030.5" || bodies[3]["playback"] != "timelapse_25x" {
		t.Fatalf("%v %v", paths, bodies)
	}

	// Bad ranges never reach the server.
	n := len(paths)
	for _, r := range [][2]time.Time{
		{time.Time{}, end}, {start, time.Time{}}, {end, start}, {start, start},
		{time.Unix(0, 0), end}, {start, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if _, err := c.StartExport(ctx, "cam", r[0], r[1], nil); err == nil {
			t.Errorf("range %v accepted", r)
		}
	}
	if len(paths) != n {
		t.Fatal("bad range was sent")
	}
}

func TestStartExportErrors(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/export/custom/") {
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"message":"nope is not a valid camera."}`))
			return
		}
		w.WriteHeader(400)
		w.Write([]byte(`{"success":false,"message":"No recordings found for time range"}`))
	})
	ctx := context.Background()
	start, end := time.Unix(1766900000, 0), time.Unix(1766900030, 0)
	_, err := c.StartExport(ctx, "cam", start, end, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.StatusCode != 400 || ae.Message != "No recordings found for time range" {
		t.Fatal(err)
	}
	// A 404 from the custom route itself is not mistaken for an old server.
	_, err = c.StartExport(ctx, "nope", start, end, &ExportOptions{Timelapse: true})
	if !errors.As(err, &ae) || ae.StatusCode != 404 || !strings.Contains(ae.Message, "not a valid camera") {
		t.Fatal(err)
	}
}

func TestRenameAndDeleteExport(t *testing.T) {
	version := "0.18.4-e078001"
	var calls []string
	var body string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/version" {
			w.Write([]byte(version))
			return
		}
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		body = string(b)
		if r.URL.Path == "/api/exports/delete" && strings.HasPrefix(version, "0.17") {
			w.WriteHeader(405)
			w.Write([]byte(`{"detail":"Method Not Allowed"}`))
			return
		}
		w.Write([]byte(`{"success":true,"message":"ok"}`))
	})
	ctx := context.Background()
	if err := c.RenameExport(ctx, "cam_1", "Back gate"); err != nil {
		t.Fatal(err)
	}
	if calls[0] != "PATCH /api/export/cam_1/rename" || body != `{"name":"Back gate"}` {
		t.Fatal(calls, body)
	}
	if err := c.DeleteExport(ctx, "cam_1"); err != nil {
		t.Fatal(err)
	}
	if calls[1] != "POST /api/exports/delete" || body != `{"ids":["cam_1"]}` {
		t.Fatal(calls, body)
	}

	version = "0.17.2"
	if err := c.DeleteExport(ctx, "cam_1"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 4 || calls[3] != "DELETE /api/export/cam_1" {
		t.Fatal(calls)
	}

	version = "0.15.2-abc"
	if err := c.RenameExport(ctx, "cam_1", "Back gate"); err != nil {
		t.Fatal(err)
	}
	if calls[4] != "PATCH /api/export/cam_1/Back%20gate" {
		t.Fatal(calls)
	}
	if err := c.RenameExport(ctx, "cam_1", "a/b"); err == nil || len(calls) != 5 {
		t.Fatal("slash sent in the path", calls)
	}
	if err := c.RenameExport(ctx, "cam_1", ""); err == nil {
		t.Fatal("empty name accepted")
	}
}

func TestDeleteExportRefused(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"success":false,"message":"Can not delete in-progress export."}`))
	})
	var ae *APIError
	if err := c.DeleteExport(context.Background(), "x"); !errors.As(err, &ae) || ae.StatusCode != 400 {
		t.Fatal(err)
	}
}

func TestExportVideo(t *testing.T) {
	var got string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.EscapedPath()
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		w.Write([]byte("mp4 bytes"))
	}, WithToken("tok"), WithMaxResponseSize(3))
	e := Export{ID: "cam_1", VideoPath: "/media/frigate/exports/cam_1 a.mp4"}
	if u := c.ExportVideoURL(e); !strings.HasSuffix(u, "/exports/cam_1%20a.mp4") || strings.Contains(u, "/api/") {
		t.Fatal(u)
	}
	rc, err := c.ExportVideo(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "mp4 bytes" || got != "/exports/cam_1%20a.mp4" {
		t.Fatalf("%q %q", b, got)
	}
	if c.ExportVideoURL(Export{}) != "" {
		t.Fatal("empty path gave a URL")
	}
	if _, err := c.ExportVideo(context.Background(), Export{}); err == nil {
		t.Fatal("empty path accepted")
	}
}

func TestWaitForExport(t *testing.T) {
	var mu sync.Mutex
	polls := 0
	jobStatus := "queued"
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/exports/cam_1":
			polls++
			switch {
			case polls <= 2:
				w.WriteHeader(404)
				w.Write([]byte(`{"success":false,"message":"Export not found"}`))
			case polls == 3:
				w.Write([]byte(`{"id":"cam_1","in_progress":true}`))
			default:
				w.Write([]byte(exportJSON))
			}
		case "/api/jobs/export/cam_1":
			w.Write([]byte(`{"id":"cam_1","status":"` + jobStatus + `","progress_percent":0}`))
		case "/api/exports/cam_2":
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"message":"Export not found"}`))
		case "/api/exports/cam_gone", "/api/jobs/export/cam_gone":
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"message":"Not found"}`))
		case "/api/jobs/export/cam_2":
			w.Write([]byte(`{"id":"cam_2","status":"failed","error_message":"Export failed"}`))
		default:
			// An old server: no row yet and no jobs API.
			w.WriteHeader(404)
			w.Write([]byte(`{"detail":"Not Found"}`))
		}
	})
	ctx := context.Background()
	e, err := c.WaitForExport(ctx, "cam_1", time.Millisecond)
	if err != nil || e.ID != "cam_ab12cd" || polls != 4 {
		t.Fatal(e, err, polls)
	}

	_, err = c.WaitForExport(ctx, "cam_2", time.Millisecond)
	var fe *ExportFailedError
	if !errors.As(err, &fe) || fe.Status != "failed" || fe.Message != "Export failed" {
		t.Fatal(err)
	}

	// 0.18 with neither an export nor a job: a wrong ID ends the wait.
	if _, err := c.WaitForExport(ctx, "cam_gone", time.Millisecond); !IsNotFound(err) {
		t.Fatal(err)
	}

	tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := c.WaitForExport(tctx, "old_1", time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	cctx, cancel2 := context.WithCancel(ctx)
	cancel2()
	if _, err := c.WaitForExport(cctx, "cam_1", 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestVersionBefore(t *testing.T) {
	for v, want := range map[string]bool{
		"0.15.2-abc": true, "0.16.0": false, "0.18.4-e078001": false, "0.9.1": true, "1.0.0": false, "dev": false, "": false,
	} {
		if versionBefore(v, 0, 16) != want {
			t.Errorf("%q", v)
		}
	}
}

// A fractional start with a whole end: the end gets the ".0" so Frigate 0.14 can route it.
func TestStartExportFractionalStartWholeEnd(t *testing.T) {
	var path string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.Write([]byte(`{"success":true,"message":"Export queued.","export_id":"cam_x"}`))
	})
	if _, err := c.StartExport(context.Background(), "cam", time.Unix(1766900000, 500_000_000), time.Unix(1766900030, 0), nil); err != nil {
		t.Fatal(err)
	}
	if path != "/api/export/cam/start/1766900000.5/end/1766900030.0" {
		t.Errorf("path %s", path)
	}
}

func TestStartExportStream(t *testing.T) {
	var paths []string
	var bodies []map[string]string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		w.Write([]byte(`{"success":true,"message":"Export queued.","export_id":"cam_s","status":"queued"}`))
	})
	ctx := context.Background()
	start, end := time.Unix(100, 0), time.Unix(200, 0)
	if _, err := c.StartExport(ctx, "cam", start, end, &ExportOptions{Stream: ExportStreamSub}); err != nil {
		t.Fatal(err)
	}
	if bodies[0]["stream"] != "sub" || len(bodies[0]) != 2 {
		t.Fatalf("body %v", bodies[0])
	}
	// Left out when not set, so older servers get the same body as before.
	if _, err := c.StartExport(ctx, "cam", start, end, &ExportOptions{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := bodies[1]["stream"]; ok {
		t.Fatalf("body %v", bodies[1])
	}
	// The custom endpoint used for timelapses takes no stream.
	if _, err := c.StartExport(ctx, "cam", start, end, &ExportOptions{Timelapse: true, Stream: ExportStreamMain}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(paths[2], "/api/export/custom/") {
		t.Fatalf("path %s", paths[2])
	}
	if _, ok := bodies[2]["stream"]; ok {
		t.Fatalf("body %v", bodies[2])
	}
}
