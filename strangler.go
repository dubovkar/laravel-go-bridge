package bridge

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"

	"go.laravel.com/web"
)

// FallbackHeader marks a Go response that must be replaced by the PHP
// backend's response to the same request. Handlers set it with Fallback.
const FallbackHeader = "X-Bridge-Fallback"

// BackendHeader tells which backend answered: "go", "php" or
// "php (fallback: <reason>)". Useful in browser dev tools and parity runs.
const BackendHeader = "X-Backend"

// DefaultMaxReplayBody is the largest request body Strangler keeps so a
// declined request can be replayed to PHP (10 MiB).
const DefaultMaxReplayBody = 10 << 20

// Fallback returns a response that asks Strangler to pass the request to
// PHP unchanged. Use it when a ported handler meets a case it does not
// handle yet — typically a request that would write state PHP owns
// (session values, rows other PHP code caches), or input it does not parse.
//
// Decide before writing: a Fallback after the request changed data (see
// MarkWritten / WriteListener) is refused with 500, because PHP would
// perform the same action a second time.
func Fallback(reason string) *web.Response {
	res := web.NoContent()
	res.Header.Set(FallbackHeader, reason)
	return res
}

// Route selects requests served by Go. Method "" matches any method.
// Path is matched segment by segment: "{name}" matches one segment, a
// trailing "/*" matches the rest of the path, anything else must be equal.
//
//	Route{Method: "PUT", Path: "/api/visits/{id}"}
//	Route{Path: "/api/calendar/*"}
type Route struct {
	Method string
	Path   string
}

func (rt Route) matches(r *http.Request) bool {
	if rt.Method != "" && !strings.EqualFold(rt.Method, r.Method) {
		return false
	}
	pattern, path := strings.Trim(rt.Path, "/"), strings.Trim(r.URL.Path, "/")
	if prefix, ok := strings.CutSuffix(pattern, "/*"); ok || pattern == "*" {
		if pattern == "*" {
			return true
		}
		return segmentsMatch(strings.Split(prefix, "/"), strings.Split(path, "/"), true)
	}
	return segmentsMatch(strings.Split(pattern, "/"), strings.Split(path, "/"), false)
}

func segmentsMatch(pattern, path []string, prefix bool) bool {
	if len(path) < len(pattern) || (!prefix && len(path) != len(pattern)) {
		return false
	}
	for i, p := range pattern {
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
			if path[i] == "" {
				return false
			}
			continue
		}
		if p != path[i] {
			return false
		}
	}
	return true
}

// Strangler serves the listed routes with the Go application and proxies
// everything else to the PHP application, so a frontend talks to one origin
// while endpoints move to Go one by one.
//
// For Go routes it keeps a copy of the request body (up to MaxReplayBody)
// so a handler that returns Fallback can still have the full request
// replayed to PHP — required for POST, PUT, PATCH and DELETE.
type Strangler struct {
	// Go is the Laravel Go application (an *laravel.App is an http.Handler).
	Go http.Handler
	// PHP is the Laravel PHP base URL, e.g. http://127.0.0.1:8000.
	PHP *url.URL
	// Routes served by Go.
	Routes []Route
	// MaxReplayBody limits the body kept for replay; larger requests are
	// still served by Go, but a Fallback for them is refused (500).
	MaxReplayBody int64
	// Logger receives refused fallbacks. Default: slog.Default().
	Logger *slog.Logger

	proxy *httputil.ReverseProxy
}

// NewStrangler builds a Strangler. The Host header is preserved when
// proxying, which tenancy-by-domain on the PHP side requires.
func NewStrangler(goApp http.Handler, php *url.URL, routes ...Route) *Strangler {
	s := &Strangler{Go: goApp, PHP: php, Routes: routes, MaxReplayBody: DefaultMaxReplayBody}
	s.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(php)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			// Behind a TLS-terminating proxy (nginx, a load balancer) the
			// original scheme, host and port arrive in X-Forwarded-*; keep them,
			// or PHP would build http:// links and redirects for an https site.
			for _, h := range []string{"X-Forwarded-Proto", "X-Forwarded-Host", "X-Forwarded-Port"} {
				if v := pr.In.Header.Get(h); v != "" {
					pr.Out.Header.Set(h, v)
				}
			}
		},
	}
	return s
}

// ServedByGo reports whether r matches one of the Go routes.
func (s *Strangler) ServedByGo(r *http.Request) bool {
	for _, rt := range s.Routes {
		if rt.matches(r) {
			return true
		}
	}
	return false
}

var errBodyTooLarge = errors.New("request body larger than MaxReplayBody")

// ServeHTTP implements http.Handler.
func (s *Strangler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.ServedByGo(r) {
		w.Header().Set(BackendHeader, "php")
		s.proxy.ServeHTTP(w, r)
		return
	}

	// Keep the body so a declined request can be replayed to PHP.
	body, replayable, err := s.readBody(r)
	if err != nil && !errors.Is(err, errBodyTooLarge) {
		http.Error(w, "could not read request body", http.StatusBadRequest)
		return
	}

	ctx, flag := withWriteFlag(r.Context())
	goReq := r.WithContext(ctx)
	if replayable {
		goReq.Body = io.NopCloser(bytes.NewReader(body))
		goReq.ContentLength = int64(len(body))
	}

	// Buffer the Go answer: the handler may decline with Fallback, and then
	// nothing of it may reach the client.
	rec := httptest.NewRecorder()
	s.Go.ServeHTTP(rec, goReq)

	if reason := rec.Header().Get(FallbackHeader); reason != "" {
		switch {
		case flag.written.Load():
			s.refuse(w, r, reason, "the request already changed data in Go")
			return
		case !replayable:
			s.refuse(w, r, reason, "the request body is too large to replay")
			return
		}
		phpReq := r.Clone(r.Context())
		phpReq.Body = io.NopCloser(bytes.NewReader(body))
		phpReq.ContentLength = int64(len(body))
		w.Header().Set(BackendHeader, "php (fallback: "+reason+")")
		s.proxy.ServeHTTP(w, phpReq)
		return
	}
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	w.Header().Set(BackendHeader, "go")
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func (s *Strangler) readBody(r *http.Request) ([]byte, bool, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, true, nil
	}
	limit := s.MaxReplayBody
	if limit <= 0 {
		limit = DefaultMaxReplayBody
	}
	buf, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(buf)) > limit {
		// Too large to keep: hand Go the bytes read so far plus the rest.
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(buf), r.Body))
		return nil, false, errBodyTooLarge
	}
	return buf, true, nil
}

func (s *Strangler) refuse(w http.ResponseWriter, r *http.Request, reason, why string) {
	log := s.Logger
	if log == nil {
		log = slog.Default()
	}
	log.Error("bridge: fallback refused", "method", r.Method, "path", r.URL.Path, "reason", reason, "why", why)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(BackendHeader, "go (fallback refused)")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte(`{"message":"Server Error"}`))
}
