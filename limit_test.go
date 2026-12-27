package frigate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func asTooLarge(t *testing.T, err error) *TooLargeError {
	t.Helper()
	var tl *TooLargeError
	if !errors.As(err, &tl) {
		t.Fatalf("want *TooLargeError, got %v", err)
	}
	return tl
}

// chunked writes body in two flushed parts with no Content-Length.
func chunked(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		half := len(body) / 2
		_, _ = io.WriteString(w, body[:half])
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, body[half:])
	}
}

func TestMaxResponseSizeContentLengthFailsEarly(t *testing.T) {
	done := make(chan struct{})
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "200")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-done // never send the body: reading it would hang
	}, WithMaxResponseSize(100))
	defer close(done)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.LatestFrame(ctx, "cam", nil)
	tl := asTooLarge(t, err)
	if tl.Limit != 100 || tl.Method != http.MethodGet || tl.Path != "/cam/latest.jpg" {
		t.Fatalf("got %+v", tl)
	}
	if !strings.Contains(err.Error(), "larger than 100 bytes") {
		t.Fatal(err)
	}
}

func TestMaxResponseSizeWhileReading(t *testing.T) {
	c := newTestClient(t, chunked(strings.Repeat("x", 150)), WithMaxResponseSize(100))
	_, err := c.EventSnapshot(context.Background(), "1.0-abc", nil)
	asTooLarge(t, err)
}

func TestMaxResponseSizeJSON(t *testing.T) {
	body := `{"pad":"` + strings.Repeat("x", 200) + `"}`
	c := newTestClient(t, chunked(body), WithMaxResponseSize(100))
	var v map[string]string
	asTooLarge(t, c.GetJSON(context.Background(), "/whatever", nil, &v))
	if _, err := c.Events(context.Background(), EventsQuery{}); err == nil {
		t.Fatal("Events: want an error")
	} else {
		asTooLarge(t, err)
	}
}

func TestMaxResponseSizeAtLimitAndOff(t *testing.T) {
	body := strings.Repeat("y", 100)
	c := newTestClient(t, chunked(body), WithMaxResponseSize(100))
	b, err := c.EventThumbnail(context.Background(), "1.0-abc", "jpg")
	if err != nil || string(b) != body {
		t.Fatalf("at the limit: %d bytes, %v", len(b), err)
	}
	big := strings.Repeat("z", 300)
	for _, n := range []int64{0, -1} {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
			_, _ = io.WriteString(w, big)
		}, WithMaxResponseSize(n))
		b, err := c.LatestFrame(context.Background(), "cam", nil)
		if err != nil || len(b) != len(big) {
			t.Fatalf("cap off (%d): %d bytes, %v", n, len(b), err)
		}
	}
}

func TestMaxResponseSizeDefault(t *testing.T) {
	c, err := New("http://frigate:5000")
	if err != nil {
		t.Fatal(err)
	}
	if c.maxBody != DefaultMaxResponseSize || DefaultMaxResponseSize != 64<<20 {
		t.Fatalf("default cap %d", c.maxBody)
	}
}

func TestMaxResponseSizeSkipsStreams(t *testing.T) {
	big := strings.Repeat("c", 500)
	c := newTestClient(t, chunked(big), WithMaxResponseSize(10))
	rc, err := c.EventClip(context.Background(), "1.0-abc")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil || len(b) != len(big) {
		t.Fatalf("clip: %d bytes, %v", len(b), err)
	}
}
