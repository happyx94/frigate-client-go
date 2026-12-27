package frigate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	jwtA = "aaa.bbb.ccc"
	jwtB = "ddd.eee.fff"
)

func TestProxyHeadersOnEveryRequest(t *testing.T) {
	var seen []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Clone())
		if r.URL.Path == "/api/login" {
			http.SetCookie(w, &http.Cookie{Name: DefaultCookieName, Value: jwtA})
			return
		}
		w.Write([]byte(`"0.18.4"`))
	}))
	defer srv.Close()
	c, err := New(srv.URL,
		WithProxyAuth(ProxyAuth{Secret: "s3", UserHeader: "remote-user", User: "viewer", RoleHeader: "Remote-Role", Role: "admin"}),
		WithHeader("X-Extra", "  one  "))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Login(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, h := range seen {
		if h.Get("X-Proxy-Secret") != "s3" || h.Get("Remote-User") != "viewer" || h.Get("Remote-Role") != "admin" || h.Get("X-Extra") != "one" {
			t.Fatalf("request %d missing proxy headers: %v", i, h)
		}
	}
	if seen[0].Get("Authorization") != "" {
		t.Fatal("login sent a token")
	}
	if seen[1].Get("Authorization") != "Bearer "+jwtA {
		t.Fatalf("bearer not sent: %q", seen[1].Get("Authorization"))
	}
	rh := c.RequestHeaders()
	if rh.Get("X-Proxy-Secret") != "s3" || rh.Get("Authorization") != "Bearer "+jwtA {
		t.Fatalf("RequestHeaders: %v", rh)
	}
}

func TestHeaderChecks(t *testing.T) {
	cases := []struct {
		name string
		opts []Option
		want string
	}{
		{"dup", []Option{WithHeader("X-A", "1"), WithHeader("x-a", "2")}, "given twice"},
		{"dup proxy", []Option{WithProxyAuth(ProxyAuth{Secret: "s"}), WithHeader("x-proxy-secret", "2")}, "given twice"},
		{"newline", []Option{WithHeader("X-A", "1\r\nX-B: 2")}, "line break"},
		{"non-ascii", []Option{WithHeader("X-A", "caf\u00e9")}, "non-ASCII"},
		{"bad name", []Option{WithHeader("X A", "1")}, "header name"},
		{"reserved", []Option{WithHeader("content-length", "1")}, "set by the client"},
		{"host", []Option{WithHeader("Host", "x")}, "set by the client"},
		{"accept-encoding", []Option{WithHeader("accept-encoding", "br")}, "set by the client"},
		{"cookie name", []Option{WithTokenTransport(TokenCookie), WithCookieName("a b")}, "invalid cookie name"},
		{"empty proxy", []Option{WithProxyAuth(ProxyAuth{UserHeader: "Remote-User"})}, "is empty"},
		{"value no name", []Option{WithProxyAuth(ProxyAuth{User: "x"})}, "without a header name"},
		{"auth with token", []Option{WithToken(jwtA), WithHeader("Authorization", "Basic eDp5")}, "TokenCookie"},
		{"auth with login", []Option{WithLogin("u", "p"), WithHeader("Authorization", "Basic eDp5")}, "TokenCookie"},
		{"cookie bearer", []Option{WithTokenTransport(TokenCookie), WithHeader("Authorization", "bearer x")}, "bearer token"},
		{"cookie dup", []Option{WithTokenTransport(TokenCookie), WithHeader("Cookie", "a=1; frigate_token=x")}, "already has frigate_token"},
		{"cookie bad token", []Option{WithTokenTransport(TokenCookie), WithToken("a b")}, "Cookie header"},
		{"bad token", []Option{WithToken("a\nb")}, "valid header value"},
		{"transport", []Option{WithTokenTransport(7)}, "unknown token transport"},
	}
	for _, tc := range cases {
		_, err := New("http://frigate:5000", tc.opts...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
		if err != nil && (strings.Contains(err.Error(), "eDp5") || strings.Contains(err.Error(), "X-B: 2")) {
			t.Errorf("%s: error repeats the value: %v", tc.name, err)
		}
	}
	// Basic auth for a proxy is fine without a token, and in cookie mode with one.
	if _, err := New("http://frigate:5000", WithHeader("Authorization", "Basic eDp5")); err != nil {
		t.Error(err)
	}
	if _, err := New("http://frigate:5000", WithTokenTransport(TokenCookie), WithLogin("u", "p"), WithHeader("Authorization", "Basic eDp5")); err != nil {
		t.Error(err)
	}
}

func TestLoginRefusedWithProxyAuthorizationInBearerMode(t *testing.T) {
	c, err := New("http://frigate:5000", WithHeader("Authorization", "Basic eDp5"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Login(context.Background(), "u", "p"); err == nil || !strings.Contains(err.Error(), "TokenCookie") {
		t.Fatalf("got %v", err)
	}
}

func TestCookieModeAdoptsRefresh(t *testing.T) {
	var logins atomic.Int32
	var cookies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			logins.Add(1)
			if r.Header.Get("Authorization") != "Basic eDp5" {
				t.Errorf("login lost proxy auth: %q", r.Header.Get("Authorization"))
			}
			http.SetCookie(w, &http.Cookie{Name: DefaultCookieName, Value: jwtA})
			return
		}
		cookies = append(cookies, r.Header.Get("Cookie"))
		if r.Header.Get("Authorization") != "Basic eDp5" {
			t.Errorf("proxy auth missing: %q", r.Header.Get("Authorization"))
		}
		ck, err := r.Cookie(DefaultCookieName)
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if ck.Value == jwtA {
			http.SetCookie(w, &http.Cookie{Name: DefaultCookieName, Value: jwtB})
		}
		w.Write([]byte(`"0.18.4"`))
	}))
	defer srv.Close()
	c, err := New(srv.URL, WithTokenTransport(TokenCookie), WithLogin("u", "p"),
		WithHeader("Authorization", "Basic eDp5"), WithHeader("Cookie", "CF_Session=abc;"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := c.Version(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if logins.Load() != 1 {
		t.Fatalf("logins = %d", logins.Load())
	}
	if c.Token() != jwtB {
		t.Fatalf("refresh not kept: %q", c.Token())
	}
	want := []string{"CF_Session=abc", "CF_Session=abc; frigate_token=" + jwtA, "CF_Session=abc; frigate_token=" + jwtB}
	if strings.Join(cookies, "|") != strings.Join(want, "|") {
		t.Fatalf("cookies sent: %q", cookies)
	}
	if got := c.RequestHeaders().Get("Cookie"); got != "CF_Session=abc; frigate_token="+jwtB {
		t.Fatalf("RequestHeaders cookie: %q", got)
	}
}

func TestCookieRefreshIgnoredUnlessCurrent(t *testing.T) {
	c, err := New("http://frigate:5000", WithTokenTransport(TokenCookie), WithToken(jwtA))
	if err != nil {
		t.Fatal(err)
	}
	resp := func(host, value string) *http.Response {
		r := &http.Response{Header: http.Header{}, Request: &http.Request{URL: &url.URL{Scheme: "http", Host: host}}}
		r.Header.Add("Set-Cookie", (&http.Cookie{Name: DefaultCookieName, Value: value}).String())
		return r
	}
	c.adoptRefreshed(resp("evil:5000", jwtB), jwtA)
	c.adoptRefreshed(resp("frigate:5000", "not-a-jwt"), jwtA)
	c.adoptRefreshed(resp("frigate:5000", jwtB), "old.old.old")
	if c.Token() != jwtA {
		t.Fatalf("token replaced: %q", c.Token())
	}
	c.adoptRefreshed(resp("frigate:5000", jwtB), jwtA)
	if c.Token() != jwtB {
		t.Fatalf("token not replaced: %q", c.Token())
	}
	// Bearer mode never adopts.
	b, _ := New("http://frigate:5000", WithToken(jwtA))
	b.adoptRefreshed(resp("frigate:5000", jwtB), jwtA)
	if b.Token() != jwtA {
		t.Fatal("bearer mode adopted a cookie")
	}
}

func TestCookieModeLoginNeedsNamedCookie(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "other", Value: jwtA})
	}))
	defer srv.Close()
	c, _ := New(srv.URL, WithTokenTransport(TokenCookie))
	if _, err := c.Login(context.Background(), "u", "p"); err == nil {
		t.Fatal("cookie mode took a token from another cookie")
	}
}

func TestCrossOriginRedirectRefused(t *testing.T) {
	var reached atomic.Int32
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	defer dst.Close()
	var same http.Header
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version":
			http.Redirect(w, r, "/api/moved", http.StatusFound)
		case "/api/moved":
			same = r.Header.Clone()
			http.Redirect(w, r, dst.URL+"/api/version", http.StatusFound)
		case "/api/login":
			http.Redirect(w, r, dst.URL+"/api/login", http.StatusTemporaryRedirect)
		}
	}))
	defer src.Close()
	var userHook atomic.Int32
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { userHook.Add(1); return nil }}
	c, err := New(src.URL, WithHTTPClient(hc), WithProxyAuth(ProxyAuth{Secret: "s3"}), WithHeader("X-Extra", "1"), WithToken(jwtA))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Version(context.Background()); err == nil || !strings.Contains(err.Error(), "another origin") {
		t.Fatalf("got %v", err)
	}
	if _, err := c.Login(context.Background(), "u", "secret-password"); err == nil || !strings.Contains(err.Error(), "another origin") {
		t.Fatalf("login: got %v", err)
	}
	if reached.Load() != 0 {
		t.Fatal("a request reached the other origin")
	}
	if same.Get("X-Proxy-Secret") != "s3" || same.Get("X-Extra") != "1" || same.Get("Authorization") != "Bearer "+jwtA {
		t.Fatalf("same-origin redirect lost headers: %v", same)
	}
	if userHook.Load() != 1 {
		t.Fatalf("user CheckRedirect ran %d times", userHook.Load())
	}
	if c.hc == hc {
		t.Fatal("caller's http.Client was reused")
	}
	// A scheme change on the same host counts as another origin.
	h, _ := New("http://frigate:5000", WithToken(jwtA))
	req, _ := http.NewRequest("GET", "https://frigate:5000/api/version", nil)
	if err := h.hc.CheckRedirect(req, []*http.Request{{}}); err == nil {
		t.Fatal("http to https redirect allowed")
	}
}

func TestCookieModeRefreshOnRedirect(t *testing.T) {
	for _, withJar := range []bool{false, true} {
		var final string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/events" {
				http.SetCookie(w, &http.Cookie{Name: "ft", Value: jwtB, Path: "/"})
				http.Redirect(w, r, "/api/events/", http.StatusTemporaryRedirect)
				return
			}
			final = r.Header.Get("Cookie")
			w.Write([]byte(`[]`))
		}))
		hc := &http.Client{}
		if withJar {
			hc.Jar, _ = cookiejar.New(nil)
		}
		c, err := New(srv.URL, WithHTTPClient(hc), WithTokenTransport(TokenCookie), WithCookieName("ft"), WithToken(jwtA), WithHeader("Cookie", "p=1"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Events(context.Background(), EventsQuery{}); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		if c.Token() != jwtB {
			t.Fatalf("jar=%v: refresh on redirect not kept: %q", withJar, c.Token())
		}
		if final != "p=1; ft="+jwtB {
			t.Fatalf("jar=%v: next hop cookie %q", withJar, final)
		}
	}
}

func TestRequestHeadersIsACopy(t *testing.T) {
	c, _ := New("http://frigate:5000", WithProxyAuth(ProxyAuth{Secret: "s3"}), WithToken(jwtA))
	h := c.RequestHeaders()
	h.Set("X-Proxy-Secret", "changed")
	h["X-Proxy-Secret"][0] = "changed"
	if c.RequestHeaders().Get("X-Proxy-Secret") != "s3" {
		t.Fatal("changing the result changed the client")
	}
}

func TestProxyAuthPrintsRedacted(t *testing.T) {
	p := ProxyAuth{Secret: "s3cr3t", UserHeader: "Remote-User", User: "u"}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		if out := fmt.Sprintf(f, p); strings.Contains(out, "s3cr3t") || !strings.Contains(out, "Remote-User") {
			t.Errorf("%s: %s", f, out)
		}
	}
	_, err := New("http://frigate:5000", WithHeader("X-Api-Key: sk_live_abc", "x"))
	if err == nil || strings.Contains(err.Error(), "sk_live") {
		t.Fatalf("got %v", err)
	}
}

func TestConcurrentCookieRefreshAndRelogin(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/login" {
			http.SetCookie(w, &http.Cookie{Name: DefaultCookieName, Value: jwtA})
			return
		}
		if _, err := r.Cookie(DefaultCookieName); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if n.Add(1)%3 == 0 {
			http.SetCookie(w, &http.Cookie{Name: DefaultCookieName, Value: fmt.Sprintf("r.%d.x", n.Load())})
		}
		w.Write([]byte(`"x"`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, WithTokenTransport(TokenCookie), WithLogin("u", "p"))
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if _, err := c.Version(context.Background()); err != nil {
					t.Error(err)
					return
				}
				_ = c.RequestHeaders()
			}
		}()
	}
	wg.Wait()
	if !looksLikeJWT(c.Token()) {
		t.Fatalf("token %q", c.Token())
	}
}

func TestCookieModeHidesJarToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Cookie")
		w.Write([]byte(`"x"`))
	}))
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	u, _ := url.Parse(srv.URL)
	jar.SetCookies(u, []*http.Cookie{{Name: DefaultCookieName, Value: "old.old.old"}, {Name: "proxy", Value: "1"}})
	c, err := New(srv.URL, WithHTTPClient(&http.Client{Jar: jar}), WithTokenTransport(TokenCookie), WithToken(jwtA))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "old.old.old") || !strings.Contains(got, "proxy=1") || !strings.Contains(got, "frigate_token="+jwtA) {
		t.Fatalf("cookie header: %q", got)
	}
}
