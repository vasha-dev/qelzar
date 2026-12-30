package jellyfin

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vasha-dev/qelzar/internal/store"
)

type M = map[string]any

// access is the login a route needs.
type access int

const (
	public access = iota
	user
	admin
)

type handler func(*Ctx) error

type route struct {
	method  string
	segs    []seg
	access  access
	handler handler
}

// seg matches one path segment: a literal, a parameter, or a literal prefix
// followed by a parameter as in "stream.{container}".
type seg struct{ lit, param string }

// Router matches paths without regard to case, as Jellyfin does.
type Router struct{ byLen map[int][]route }

func (r *Router) add(a access, methods, pattern string, h handler) {
	if r.byLen == nil {
		r.byLen = map[int][]route{}
	}
	var segs []seg
	for _, p := range strings.Split(strings.Trim(pattern, "/"), "/") {
		if i := strings.IndexByte(p, '{'); i >= 0 {
			segs = append(segs, seg{strings.ToLower(p[:i]), strings.Trim(p[i:], "{}")})
		} else {
			segs = append(segs, seg{lit: strings.ToLower(p)})
		}
	}
	for _, m := range strings.Fields(methods) {
		r.byLen[len(segs)] = append(r.byLen[len(segs)], route{m, segs, a, h})
	}
}

// find returns the most specific match; known says whether the path exists
// under another method.
func (r *Router) find(method, path string) (best *route, params map[string]string, known bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	bestScore := -1
	rs := r.byLen[len(parts)]
next:
	for i := range rs {
		score := 0
		ps := map[string]string{}
		for j, s := range rs[i].segs {
			low := strings.ToLower(parts[j])
			score *= 3
			switch {
			case s.param == "" && low == s.lit:
				score += 2
			case s.param != "" && strings.HasPrefix(low, s.lit) && len(low) > len(s.lit):
				if s.lit != "" {
					score++
				}
				ps[s.param] = parts[j][len(s.lit):]
			default:
				continue next
			}
		}
		known = true
		if rs[i].method != method && !(method == "HEAD" && rs[i].method == "GET") {
			continue
		}
		if score > bestScore {
			best, params, bestScore = &rs[i], ps, score
		}
	}
	return
}

// Ctx carries one request.
type Ctx struct {
	W    http.ResponseWriter
	R    *http.Request
	S    *Server
	P    map[string]string
	User *store.User
	Tok  *store.Token
	Info clientInfo
	q    url.Values
}

type clientInfo struct{ Token, Client, Device, DeviceID, Version string }

// httpError is an error with a status code that is safe to show to clients.
type httpError struct {
	code int
	msg  string
}

func (e httpError) Error() string { return e.msg }

func fail(code int, msg string) error { return httpError{code, msg} }

var errNotFound = fail(404, "Not Found")

// ServeHTTP answers Jellyfin API requests. ok is false when no route matches.
func (s *Server) serve(w http.ResponseWriter, r *http.Request) (ok bool) {
	path := r.URL.Path
	for _, p := range []string{"/emby/", "/mediabrowser/"} {
		if len(path) > len(p) && strings.EqualFold(path[:len(p)], p) {
			path = path[len(p)-1:]
		}
	}
	rt, params, known := s.router.find(r.Method, path)
	if rt == nil {
		if known {
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return known
	}
	c := &Ctx{W: w, R: r, S: s, P: params, q: url.Values{}}
	for k, v := range r.URL.Query() {
		c.q[strings.ToLower(k)] = append(c.q[strings.ToLower(k)], v...)
	}
	c.authenticate()
	if rt.access > public && (c.User == nil || c.User.Disabled) {
		w.WriteHeader(http.StatusUnauthorized)
		return true
	}
	if rt.access == admin && !c.User.Admin {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	if err := rt.handler(c); err != nil {
		var he httpError
		switch {
		case errors.As(err, &he):
		case errors.Is(err, store.ErrNotFound):
			he = httpError{404, "Not Found"}
		case r.Context().Err() != nil:
			return true
		default:
			s.Log.Error("request failed", "path", r.URL.Path, "err", err)
			he = httpError{500, "Error processing request."}
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(he.code)
		json.NewEncoder(w).Encode(M{"title": he.msg, "status": he.code})
	}
	return true
}

func parseAuthHeader(h string) map[string]string {
	out := map[string]string{}
	_, h, ok := strings.Cut(strings.TrimSpace(h), " ")
	if !ok {
		return out
	}
	for h != "" {
		k, rest, ok := strings.Cut(h, "=")
		if !ok {
			break
		}
		k = strings.ToLower(strings.Trim(k, ", "))
		var v string
		if strings.HasPrefix(rest, `"`) {
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				break
			}
			v, h = rest[1:end+1], rest[end+2:]
		} else {
			v, h, _ = strings.Cut(rest, ",")
		}
		if u, err := url.PathUnescape(v); err == nil {
			v = u
		}
		out[k] = strings.TrimSpace(v)
	}
	return out
}

func (c *Ctx) authenticate() {
	h := c.R.Header
	a := h.Get("Authorization")
	if a == "" || strings.HasPrefix(a, "Bearer") {
		a = h.Get("X-Emby-Authorization")
	}
	m := parseAuthHeader(a)
	c.Info = clientInfo{m["token"], m["client"], m["device"], m["deviceid"], m["version"]}
	for _, t := range []string{h.Get("X-Emby-Token"), h.Get("X-MediaBrowser-Token"), c.q.Get("apikey"), c.q.Get("api_key")} {
		if c.Info.Token == "" {
			c.Info.Token = t
		}
	}
	if c.Info.Token == "" {
		return
	}
	t := c.S.Store.Token(c.Info.Token)
	if t == nil {
		return
	}
	c.Tok = t
	if t.APIKey {
		// API keys act with full rights but belong to no one.
		c.User = &store.User{Name: t.Client, Admin: true}
		return
	}
	if c.User = c.S.Store.User(t.UserID); c.User == nil {
		return
	}
	if time.Since(t.LastSeen) > time.Minute {
		t.LastSeen = time.Now()
		c.S.Store.PutToken(t)
		c.User.LastActivity = t.LastSeen
		c.S.Store.PutUser(c.User)
	}
	c.S.sessions.touch(c)
}

func (c *Ctx) JSON(v any) error {
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	return json.NewEncoder(c.W).Encode(v)
}

func (c *Ctx) NoContent() error { c.W.WriteHeader(http.StatusNoContent); return nil }

func (c *Ctx) Body(v any) error {
	b, err := io.ReadAll(http.MaxBytesReader(c.W, c.R.Body, 8<<20))
	if err != nil {
		return fail(400, "The request could not be read.")
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if err := decodeLoose(b, v); err != nil {
		c.S.Log.Warn("a client sent a request that cannot be read", "path", c.R.URL.Path, "client", c.Info.Client, "err", err)
		return fail(400, "Invalid request body: "+err.Error())
	}
	return nil
}

func (c *Ctx) Q(k string) string { return c.q.Get(strings.ToLower(k)) }

func (c *Ctx) Has(k string) bool { return c.Q(k) != "" }

func (c *Ctx) Int(k string, def int) int {
	if n, err := strconv.Atoi(c.Q(k)); err == nil {
		return n
	}
	return def
}

func (c *Ctx) Int64(k string) int64 { n, _ := strconv.ParseInt(c.Q(k), 10, 64); return n }

func (c *Ctx) Bool(k string, def bool) bool {
	if b, err := strconv.ParseBool(strings.ToLower(c.Q(k))); err == nil {
		return b
	}
	return def
}

// List reads a list sent as "a,b", "a|b" or repeated parameters.
func (c *Ctx) List(k string) []string {
	var out []string
	for _, v := range c.q[strings.ToLower(k)] {
		for _, x := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '|' }) {
			if x = strings.TrimSpace(x); x != "" {
				out = append(out, x)
			}
		}
	}
	return out
}

// Set is List as a lower-case set, nil when absent.
func (c *Ctx) Set(k string) map[string]bool {
	var out map[string]bool
	for _, x := range c.List(k) {
		if out == nil {
			out = map[string]bool{}
		}
		out[strings.ToLower(x)] = true
	}
	return out
}

func (c *Ctx) ID(k string) string { return store.CleanID(c.P[k]) }

// UserID is the user a request concerns. Only administrators may act for others.
func (c *Ctx) UserID() (string, error) {
	id := store.CleanID(c.P["userId"])
	if id == "" {
		id = store.CleanID(c.Q("userId"))
	}
	if c.User == nil {
		return "", fail(401, "Unauthorized")
	}
	if id == "" || id == c.User.ID || strings.EqualFold(id, "me") {
		return c.User.ID, nil
	}
	if !c.User.Admin {
		return "", fail(403, "Forbidden")
	}
	if c.S.Store.User(id) == nil {
		return "", errNotFound
	}
	return id, nil
}

func (c *Ctx) RemoteIP() string {
	h, _, err := net.SplitHostPort(c.R.RemoteAddr)
	if err != nil {
		return c.R.RemoteAddr
	}
	return h
}

func (c *Ctx) BaseURL() string {
	scheme := "http"
	if c.R.TLS != nil || c.R.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + c.R.Host
}
