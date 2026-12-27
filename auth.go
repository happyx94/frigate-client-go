package frigate

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ProxyAuth holds the headers Frigate reads when a reverse proxy handles auth. Set Secret when
// proxy.auth_secret is set in the Frigate config: Frigate then turns away every authenticated request
// without it, even one with a valid token. Login itself doesn't check it.
type ProxyAuth struct {
	// Secret is sent as X-Proxy-Secret and has to match proxy.auth_secret.
	Secret string
	// UserHeader and User send the user header, named as in proxy.header_map.user, such as
	// "Remote-User".
	UserHeader, User string
	// RoleHeader and Role send the role header, named as in proxy.header_map.role. Several roles go
	// in one value, split by proxy.separator.
	RoleHeader, Role string
}

// String prints p with the secret redacted.
func (p ProxyAuth) String() string {
	sec := ""
	if p.Secret != "" {
		sec = "<redacted>"
	}
	return fmt.Sprintf("{Secret:%s UserHeader:%s User:%s RoleHeader:%s Role:%s}", sec, p.UserHeader, p.User, p.RoleHeader, p.Role)
}

// GoString is like String, for %#v.
func (p ProxyAuth) GoString() string { return "frigate.ProxyAuth" + p.String() }

// TokenTransport says how the client sends its JWT.
type TokenTransport int

const (
	// TokenBearer sends the token as "Authorization: Bearer <token>". This is the default.
	TokenBearer TokenTransport = iota
	// TokenCookie sends the token as Frigate's session cookie. Frigate only refreshes tokens that come
	// in the cookie, and the client keeps each refreshed one, so a stored token keeps working while it
	// is used. It also leaves Authorization free for a proxy's basic auth.
	TokenCookie
)

// WithProxyAuth sends Frigate's proxy headers on every request, login included. Values are trimmed of
// surrounding spaces and tabs.
func WithProxyAuth(p ProxyAuth) Option {
	return func(c *Client) { c.proxy = &p }
}

// WithHeader adds a header to every request, login included, for a proxy in front of Frigate (an
// access token, basic auth and so on). The value is trimmed of surrounding spaces and tabs. Headers
// are checked when [New] runs: a name given twice, a line break or non-ASCII in the value, and headers
// the client sets itself are refused. A Cookie header is merged with the token cookie in
// [TokenCookie] mode.
func WithHeader(name, value string) Option {
	return func(c *Client) { c.extraIn = append(c.extraIn, [2]string{name, value}) }
}

// WithTokenTransport picks how the token is sent. The default is [TokenBearer].
func WithTokenTransport(t TokenTransport) Option {
	return func(c *Client) { c.transport = t }
}

// reserved are headers the client or HTTP itself controls, in canonical form.
var reserved = map[string]bool{
	"Host":                true,
	"Expect":              true,
	"Proxy-Authorization": true,
	"Content-Type":        true,
	"Content-Length":      true,
	"User-Agent":          true,
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Connection":    true,
	"Transfer-Encoding":   true,
	"Te":                  true,
	"Trailer":             true,
	"Upgrade":             true,
	// Setting it turns off net/http's automatic gzip decoding.
	"Accept-Encoding": true,
}

// buildHeaders checks the proxy and extra headers. Errors name the header but never repeat its value,
// which may be a secret.
func (c *Client) buildHeaders() error {
	type pair struct {
		name, value string
		proxy       bool
	}
	var pairs []pair
	if p := c.proxy; p != nil {
		if p.Secret != "" {
			pairs = append(pairs, pair{"X-Proxy-Secret", p.Secret, true})
		}
		for _, h := range [][2]string{{p.UserHeader, p.User}, {p.RoleHeader, p.Role}} {
			if h[0] == "" && h[1] == "" {
				continue
			}
			if h[0] == "" {
				return errors.New("frigate: proxy user or role value set without a header name")
			}
			pairs = append(pairs, pair{h[0], h[1], true})
		}
	}
	for _, h := range c.extraIn {
		pairs = append(pairs, pair{h[0], h[1], false})
	}
	cookie := c.transport == TokenCookie
	c.extra = http.Header{}
	for _, p := range pairs {
		if !validHeaderName(p.name) {
			return errors.New("frigate: a header name is empty or has characters a header name can't have")
		}
		key := http.CanonicalHeaderKey(p.name)
		v := strings.Trim(p.value, " \t")
		if key == "Cookie" {
			v = strings.TrimRight(v, "; \t")
		}
		if p.proxy && v == "" {
			return fmt.Errorf("frigate: proxy header %s is empty", key)
		}
		if !validHeaderValue(v) {
			return fmt.Errorf("frigate: header %s has a line break, a control character or a non-ASCII character", key)
		}
		if reserved[key] {
			return fmt.Errorf("frigate: header %s is set by the client and can't be replaced", key)
		}
		if key == "Authorization" && !cookie && (c.token != "" || c.user != "") {
			return fmt.Errorf("frigate: header %s would clash with the bearer token; use TokenCookie", key)
		}
		if key == "Authorization" && cookie && isBearer(v) {
			return fmt.Errorf("frigate: header %s carries a bearer token, which Frigate would use instead of the cookie", key)
		}
		if key == "Cookie" && cookie && hasCookie(v, c.cookieName) {
			return fmt.Errorf("frigate: header %s already has %s, which the client sends itself", key, c.cookieName)
		}
		if _, dup := c.extra[key]; dup {
			return fmt.Errorf("frigate: header %s is given twice", key)
		}
		c.extra[key] = []string{v}
	}
	return nil
}

// withHeaders adds the proxy and extra headers and, when token is set, the token.
func (c *Client) withHeaders(h http.Header, token string) {
	for k, v := range c.extra {
		h[k] = append([]string(nil), v...)
	}
	if token == "" {
		return
	}
	if c.transport == TokenCookie {
		own := c.cookieName + "=" + token
		if prev := h.Get("Cookie"); prev != "" {
			own = strings.TrimRight(prev, "; \t") + "; " + own
		}
		h.Set("Cookie", own)
		return
	}
	h.Set("Authorization", "Bearer "+token)
}

// RequestHeaders returns the headers an authenticated request carries right now: proxy and extra
// headers plus the token, as Authorization or, in [TokenCookie] mode, as a cookie. It is for players
// and image loaders that fetch [Client.URL] links themselves. The token in it is a copy, and a refresh
// the player gets back doesn't reach the client, so take fresh headers after [Client.Token] changes.
func (c *Client) RequestHeaders() http.Header {
	h := http.Header{}
	c.withHeaders(h, c.Token())
	return h
}

// adoptRefreshed keeps a token Frigate refreshed in cookie mode. It takes it only from the named
// cookie, only from the Frigate origin, and only while the token sent is still the current one, so an
// older refresh never replaces a newer login.
func (c *Client) adoptRefreshed(resp *http.Response, sent string) {
	if c.transport != TokenCookie || sent == "" || resp.Request == nil || !sameOrigin(resp.Request.URL, c.base) {
		return
	}
	var fresh string
	for _, ck := range resp.Cookies() {
		if ck.Name == c.cookieName && ck.Value != "" && ck.MaxAge >= 0 && (ck.Expires.IsZero() || ck.Expires.After(time.Now())) {
			fresh = ck.Value
		}
	}
	if fresh == "" || fresh == sent || !looksLikeJWT(fresh) {
		return
	}
	c.mu.Lock()
	if c.token == sent {
		c.token = fresh
	}
	c.mu.Unlock()
}

// wrapHTTPClient returns a copy of hc that refuses redirects to another origin (scheme, host or
// port), so the token, the proxy and extra headers and a login body never reach another server. On a
// same-origin redirect in cookie mode it keeps a refreshed token from the redirect response and sends
// the current one on the next hop. In cookie mode the copy also never adds a jar copy of the token
// cookie next to the one the client sends.
func (c *Client) wrapHTTPClient(hc *http.Client) *http.Client {
	cp := *hc
	next := hc.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !sameOrigin(req.URL, c.base) {
			return fmt.Errorf("frigate: refusing redirect to another origin (%s://%s)", req.URL.Scheme, req.URL.Host)
		}
		if c.transport == TokenCookie && len(via) > 0 {
			prev := via[len(via)-1]
			if ck, err := prev.Cookie(c.cookieName); err == nil && ck.Value != "" {
				if req.Response != nil {
					c.adoptRefreshed(req.Response, ck.Value)
				}
				h := http.Header{}
				c.withHeaders(h, c.Token())
				req.Header["Cookie"] = h["Cookie"]
			}
		}
		if next != nil {
			return next(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	if c.transport == TokenCookie && hc.Jar != nil {
		cp.Jar = skipCookieJar{hc.Jar, c.cookieName}
	}
	return &cp
}

// skipCookieJar hides one cookie from outgoing requests and passes everything else through.
type skipCookieJar struct {
	http.CookieJar
	name string
}

func (j skipCookieJar) Cookies(u *url.URL) []*http.Cookie {
	all := j.CookieJar.Cookies(u)
	out := all[:0:0]
	for _, ck := range all {
		if ck.Name != j.name {
			out = append(out, ck)
		}
	}
	return out
}

func sameOrigin(a, b *url.URL) bool {
	return a != nil && b != nil && strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(hostPort(a), hostPort(b))
}

func hostPort(u *url.URL) string {
	host, port := u.Hostname(), u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return host + ":" + port
}

func isBearer(v string) bool {
	return len(v) > 6 && strings.EqualFold(v[:6], "bearer") && (v[6] == ' ' || v[6] == '\t')
}

func hasCookie(header, name string) bool {
	for _, p := range strings.Split(header, ";") {
		n, _, _ := strings.Cut(p, "=")
		if strings.TrimSpace(n) == name {
			return true
		}
	}
	return false
}

// validHeaderName follows the RFC 9110 token rules.
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' {
			continue
		}
		if !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(b)) {
			return false
		}
	}
	return true
}

// validHeaderValue allows printable ASCII and tabs.
func validHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		if b := s[i]; b != '\t' && (b < 0x20 || b > 0x7e) {
			return false
		}
	}
	return true
}

// validCookieValue follows the RFC 6265 cookie-octet rules.
func validCookieValue(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x21 || b > 0x7e || b == '"' || b == ',' || b == ';' || b == '\\' {
			return false
		}
	}
	return true
}

// looksLikeJWT reports whether s is three non-empty base64url parts.
func looksLikeJWT(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			b := p[i]
			if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
				return false
			}
		}
	}
	return true
}
