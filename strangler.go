package bridge

import (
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

// Fallback returns a response that asks Strangler to pass the request to
// PHP unchanged. Use it when a ported handler meets a case it does not
// handle yet — typically a request that would write state PHP owns
// (session values, rows other PHP code caches), or input it does not parse.
func Fallback(reason string) *web.Response {
	res := web.NoContent()
	res.Header.Set(FallbackHeader, reason)
	return res
}

// Route selects requests served by Go. Method "" matches any method. A
// Path ending in "/*" matches that prefix; otherwise the match is exact.
type Route struct {
	Method string
	Path   string
}

func (rt Route) matches(r *http.Request) bool {
	if rt.Method != "" && !strings.EqualFold(rt.Method, r.Method) {
		return false
	}
	if p, ok := strings.CutSuffix(rt.Path, "/*"); ok {
		return r.URL.Path == p || strings.HasPrefix(r.URL.Path, p+"/")
	}
	return r.URL.Path == rt.Path
}

// Strangler serves the listed routes with the Go application and proxies
// everything else to the PHP application, so a frontend talks to one origin
// while endpoints move to Go one by one.
//
// In production you may route at the load balancer instead; Strangler is
// then still useful in development and for parity testing.
type Strangler struct {
	// Go is the Laravel Go application (an *laravel.App is an http.Handler).
	Go http.Handler
	// PHP is the Laravel PHP base URL, e.g. http://127.0.0.1:8000.
	PHP *url.URL
	// Routes served by Go.
	Routes []Route

	proxy *httputil.ReverseProxy
}

// NewStrangler builds a Strangler. The Host header is preserved when
// proxying, which tenancy-by-domain on the PHP side requires.
func NewStrangler(goApp http.Handler, php *url.URL, routes ...Route) *Strangler {
	s := &Strangler{Go: goApp, PHP: php, Routes: routes}
	s.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(php)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
		},
	}
	return s
}

func (s *Strangler) servedByGo(r *http.Request) bool {
	for _, rt := range s.Routes {
		if rt.matches(r) {
			return true
		}
	}
	return false
}

// ServeHTTP implements http.Handler.
func (s *Strangler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.servedByGo(r) {
		w.Header().Set(BackendHeader, "php")
		s.proxy.ServeHTTP(w, r)
		return
	}
	// Buffer the Go answer: the handler may decline with Fallback, and then
	// nothing of it may reach the client.
	rec := httptest.NewRecorder()
	s.Go.ServeHTTP(rec, r)
	if reason := rec.Header().Get(FallbackHeader); reason != "" {
		w.Header().Set(BackendHeader, "php (fallback: "+reason+")")
		s.proxy.ServeHTTP(w, r)
		return
	}
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	w.Header().Set(BackendHeader, "go")
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}
