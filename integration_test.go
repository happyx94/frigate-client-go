package frigate

import (
	"context"
	"crypto/tls"
	"errors"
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
