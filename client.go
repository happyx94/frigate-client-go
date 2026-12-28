package frigate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// DefaultMaxResponseSize is how much a call reads into memory by default: 64 MiB. See
// [WithMaxResponseSize].
const DefaultMaxResponseSize int64 = 64 << 20

// DefaultCookieName is the JWT cookie Frigate sets on login unless auth.cookie_name says otherwise.
const DefaultCookieName = "frigate_token"

// Client talks to one Frigate instance. It is safe for concurrent use.
type Client struct {
	base       *url.URL
	hc         *http.Client
	userAgent  string
	cookieName string
	user, pass string
	proxy      *ProxyAuth
	extraIn    [][2]string
	extra      http.Header
	transport  TokenTransport
	maxBody    int64

	mu      sync.Mutex
	loginMu sync.Mutex
	token   string
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient sets the http.Client used for requests. The default is http.DefaultClient. [New]
// takes a copy, so later changes to hc are ignored. The copy wraps CheckRedirect (redirects to another
// origin are refused) and, in [TokenCookie] mode, the Jar.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) { c.hc = hc }
}

// WithToken sends token on every request, as a Bearer token or, with [TokenCookie], as a cookie.
// Use it with a JWT you got from [Client.Login] earlier, or one your proxy hands out. Surrounding
// spaces and newlines are trimmed.
func WithToken(token string) Option {
	return func(c *Client) { c.token = strings.TrimSpace(token) }
}

// WithLogin logs in with user and password the first time Frigate answers 401, and again whenever the
// token expires. Requests are retried once after logging in.
//
// The unauthenticated port (5000) never answers 401, so this is harmless there.
func WithLogin(user, password string) Option {
	return func(c *Client) { c.user, c.pass = user, password }
}

// WithCookieName sets the JWT cookie name, if auth.cookie_name is changed in the Frigate config. The
// client reads the token from it after login and, in [TokenCookie] mode, sends the token in it. The
// default is [DefaultCookieName].
func WithCookieName(name string) Option {
	return func(c *Client) { c.cookieName = name }
}

// WithMaxResponseSize sets the most a call reads into memory: JSON answers, snapshots, thumbnails and
// the latest frame. A bigger body fails with a [*TooLargeError] instead of filling memory, for example
// when the base URL points at the wrong server. The default is [DefaultMaxResponseSize]; n <= 0 turns
// the cap off. Clips and [Client.Do] stream, so the cap doesn't apply to them.
func WithMaxResponseSize(n int64) Option {
	return func(c *Client) { c.maxBody = n }
}

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option {
	return func(c *Client) { c.userAgent = ua }
}

// New returns a Client for the Frigate instance at baseURL, such as "http://frigate:5000" or
// "https://frigate.example.com:8971". A trailing "/api" is optional.
func New(baseURL string, opts ...Option) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		// url.Parse quotes the whole input, which may hold a password. Keep only the reason.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("frigate: bad base URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("frigate: base URL needs http or https, got %q", u.Redacted())
	}
	if u.Host == "" {
		return nil, fmt.Errorf("frigate: base URL has no host: %q", u.Redacted())
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(u.Path, "/api") {
		u.Path += "/api"
	}
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	c := &Client{base: u, hc: http.DefaultClient, cookieName: DefaultCookieName, userAgent: "frigate-client-go", maxBody: DefaultMaxResponseSize}
	for _, o := range opts {
		o(c)
	}
	if c.hc == nil {
		c.hc = http.DefaultClient
	}
	if c.cookieName == "" {
		c.cookieName = DefaultCookieName
	}
	if c.transport != TokenBearer && c.transport != TokenCookie {
		return nil, fmt.Errorf("frigate: unknown token transport %d", c.transport)
	}
	if c.transport == TokenCookie && !validHeaderName(c.cookieName) {
		return nil, errors.New("frigate: WithCookieName: invalid cookie name")
	}
	if c.token != "" {
		if c.transport == TokenCookie && !validCookieValue(c.token) {
			return nil, errors.New("frigate: token has characters a Cookie header can't carry")
		}
		if !validHeaderValue(c.token) {
			return nil, errors.New("frigate: token is not a valid header value")
		}
	}
	if err := c.buildHeaders(); err != nil {
		return nil, err
	}
	c.hc = c.wrapHTTPClient(c.hc)
	return c, nil
}

// BaseURL returns the API root, ending in "/api".
func (c *Client) BaseURL() string { return c.base.String() }

// Token returns the current JWT, if any. In [TokenCookie] mode it changes when Frigate refreshes it.
func (c *Client) Token() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

// URL returns the absolute URL for an API path such as "/events/<id>/snapshot.jpg". It is handy for
// links in notifications. Characters such as spaces are escaped for you. Percent escapes already in
// the path are kept, so to put a "/" or "%" inside one segment, escape that segment with
// url.PathEscape first.
func (c *Client) URL(path string, query url.Values) string {
	u := *c.base
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if unesc, err := url.PathUnescape(path); err == nil {
		u.Path += unesc
		u.RawPath = c.base.EscapedPath() + path
	} else {
		u.Path += path
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return u.String()
}

// rootURL is like URL but for a path outside /api, such as "/exports/<file>".
func (c *Client) rootURL(path string) string {
	u := *c.base
	u.Path = strings.TrimSuffix(u.Path, "/api") + path
	u.RawPath = ""
	return u.String()
}

// APIError is returned for any non-2xx response.
type APIError struct {
	StatusCode int
	Message    string // from the JSON body when Frigate sent one
	Body       []byte // first 64 KiB of the body
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = strings.TrimSpace(string(e.Body))
		if len(msg) > 200 {
			msg = msg[:200] + "..."
		}
	}
	if msg == "" {
		return fmt.Sprintf("frigate: %d %s", e.StatusCode, http.StatusText(e.StatusCode))
	}
	return fmt.Sprintf("frigate: %d %s: %s", e.StatusCode, http.StatusText(e.StatusCode), msg)
}

// IsNotFound reports whether err is an APIError with status 404.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.StatusCode == http.StatusNotFound
}

func newAPIError(resp *http.Response) *APIError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	ae := &APIError{StatusCode: resp.StatusCode, Body: body}
	var m struct {
		Message string          `json:"message"`
		Detail  json.RawMessage `json:"detail"`
	}
	var str string
	if json.Unmarshal(body, &str) == nil {
		ae.Message = str
	} else if json.Unmarshal(body, &m) == nil {
		switch {
		case m.Message != "":
			ae.Message = m.Message
		case len(m.Detail) > 0:
			var s string
			if json.Unmarshal(m.Detail, &s) == nil {
				ae.Message = s
			} else {
				ae.Message = string(m.Detail)
			}
		}
	}
	return ae
}

// TooLargeError is returned when a response body is bigger than the cap set with
// [WithMaxResponseSize].
type TooLargeError struct {
	Method, Path string
	Limit        int64 // the cap that was hit, in bytes
}

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("frigate: %s %s: response is larger than %d bytes", e.Method, e.Path, e.Limit)
}

// readBody reads a 2xx body into memory, up to the configured cap.
func (c *Client) readBody(resp *http.Response, method, path string) ([]byte, error) {
	limit := c.maxBody
	if limit <= 0 {
		return io.ReadAll(resp.Body)
	}
	if resp.ContentLength > limit {
		return nil, &TooLargeError{Method: method, Path: path, Limit: limit}
	}
	r := io.Reader(resp.Body)
	if limit < math.MaxInt64 {
		r = io.LimitReader(resp.Body, limit+1)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, &TooLargeError{Method: method, Path: path, Limit: limit}
	}
	return b, nil
}

// Login posts user and password to /api/login and keeps the JWT Frigate returns for later requests.
// It returns the token so you can store it and pass it to [WithToken] next time.
func (c *Client) Login(ctx context.Context, user, password string) (string, error) {
	if c.transport != TokenCookie && c.extra.Get("Authorization") != "" {
		return "", errors.New("frigate: an Authorization header is set, so a bearer token has nowhere to go; use TokenCookie")
	}
	body, _ := json.Marshal(map[string]string{"user": user, "password": password})
	req, err := c.newRequest(ctx, http.MethodPost, c.URL("/login", nil), body, "")
	if err != nil {
		return "", err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", newAPIError(resp)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	token := ""
	for _, ck := range resp.Cookies() {
		if ck.Name == c.cookieName && ck.Value != "" {
			token = ck.Value
			break
		}
	}
	if token == "" && c.transport != TokenCookie {
		for _, ck := range resp.Cookies() {
			if strings.Count(ck.Value, ".") == 2 {
				token = ck.Value
				break
			}
		}
	}
	if token == "" || (c.transport == TokenCookie && !validCookieValue(token)) {
		return "", errors.New("frigate: login succeeded but no token cookie came back")
	}
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
	return token, nil
}

type freshKey struct{}

// fresh marks reads that must skip the 5 second cache Frigate's nginx keeps for JSON GETs, so a
// change made a moment ago shows up.
func fresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, freshKey{}, true)
}

func (c *Client) newRequest(ctx context.Context, method, rawURL string, body []byte, token string) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, err
	}
	c.withHeaders(req.Header, token)
	if ctx.Value(freshKey{}) != nil {
		req.Header.Set("X-Cache-Bypass", "1")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	return req, nil
}

// Do sends a request to an API path such as "/events" and returns the response when the status is
// 2xx. The caller must close the body. body, when not nil, is sent as JSON. Non-2xx responses come
// back as *APIError with the body already closed. The body streams, so the [WithMaxResponseSize] cap
// doesn't apply.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body any) (*http.Response, error) {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("frigate: encode request: %w", err)
		}
	}
	return c.doURL(ctx, method, c.URL(path, query), raw)
}

// doURL is Do for an absolute URL, which may be outside /api.
func (c *Client) doURL(ctx context.Context, method, rawURL string, raw []byte) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		sent := c.Token()
		req, err := c.newRequest(ctx, method, rawURL, raw, sent)
		if err != nil {
			return nil, err
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusUnauthorized {
			c.adoptRefreshed(resp, sent)
		}
		if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
			return resp, nil
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && c.user != "" {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			if err := c.relogin(ctx, sent); err != nil {
				return nil, err
			}
			continue
		}
		ae := newAPIError(resp)
		resp.Body.Close()
		return nil, ae
	}
}

// relogin logs in after a 401, unless another request already replaced the token that was rejected.
// Concurrent 401s then share one login, which matters because Frigate rate limits /login.
func (c *Client) relogin(ctx context.Context, rejected string) error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if tok := c.Token(); tok != "" && tok != rejected {
		return nil
	}
	_, err := c.Login(ctx, c.user, c.pass)
	return err
}

// GetJSON fetches an API path and decodes the JSON body into v. Use it for endpoints this package
// does not wrap. It reads at most the [WithMaxResponseSize] cap; a bigger body gives a
// [*TooLargeError].
func (c *Client) GetJSON(ctx context.Context, path string, query url.Values, v any) error {
	return c.doJSON(ctx, http.MethodGet, path, query, nil, v)
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, body, v any) error {
	resp, err := c.Do(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if v == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	b, err := c.readBody(resp, method, path)
	if err != nil {
		return err
	}
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(v); err != nil {
		return fmt.Errorf("frigate: decode %s %s: %w", method, path, err)
	}
	return nil
}

// result is Frigate's {"success": bool, "message": string} reply to most write calls.
type result struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

func (c *Client) action(ctx context.Context, method, path string, body any) error {
	var r result
	if err := c.doJSON(ctx, method, path, nil, body, &r); err != nil {
		return err
	}
	if !r.Success {
		return fmt.Errorf("frigate: %s %s: %s", method, path, r.Message)
	}
	return nil
}

func (c *Client) getBytes(ctx context.Context, path string, query url.Values) ([]byte, error) {
	resp, err := c.Do(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return c.readBody(resp, http.MethodGet, path)
}
