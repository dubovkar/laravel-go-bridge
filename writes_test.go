package bridge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"go.laravel.com/db"
)

func TestRoutePatterns(t *testing.T) {
	cases := []struct {
		route  Route
		method string
		path   string
		want   bool
	}{
		{Route{Method: "PUT", Path: "/api/visits/{id}"}, "PUT", "/api/visits/42", true},
		{Route{Method: "PUT", Path: "/api/visits/{id}"}, "PUT", "/api/visits/42/pay", false},
		{Route{Method: "PUT", Path: "/api/visits/{id}"}, "PUT", "/api/visits/", false},
		{Route{Method: "PUT", Path: "/api/visits/{id}"}, "GET", "/api/visits/42", false},
		{Route{Path: "/api/visits/{id}/pay"}, "POST", "/api/visits/7/pay", true},
		{Route{Path: "/api/calendar/*"}, "GET", "/api/calendar/month", true},
		{Route{Path: "/api/calendar/*"}, "GET", "/api/calendar", true},
		{Route{Path: "/api/calendar/*"}, "GET", "/api/calendars", false},
		{Route{Path: "/api/search"}, "GET", "/api/search/", true},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := c.route.matches(r); got != c.want {
			t.Errorf("%+v %s %s = %v, want %v", c.route, c.method, c.path, got, c.want)
		}
	}
}

func TestIsWriteSQL(t *testing.T) {
	for sql, want := range map[string]bool{
		"select * from visits":                          false,
		"  SELECT 1 FOR UPDATE":                         false,
		"(select 1) union (select 2)":                   false,
		"/* app */ select 1":                            false,
		"show tables":                                   false,
		"with x as (select 1) select * from x":          false,
		"with x as (select 1) update visits set paid=1": true,
		"insert into visits values (1)":                 true,
		"UPDATE visits SET paid = 1":                    true,
		"delete from visits":                            true,
		"replace into t values (1)":                     true,
		"call do_something()":                           true,
		"/* unterminated":                               true,
	} {
		if got := IsWriteSQL(sql); got != want {
			t.Errorf("IsWriteSQL(%q) = %v, want %v", sql, got, want)
		}
	}
}

func TestWriteListenerMarksContext(t *testing.T) {
	ctx, _ := withWriteFlag(context.Background())
	WriteListener(ctx, db.ExecutedQuery{SQL: "select 1"})
	if Written(ctx) {
		t.Fatal("a read must not count as a write")
	}
	WriteListener(ctx, db.ExecutedQuery{SQL: "update t set a = 1"})
	if !Written(ctx) {
		t.Fatal("an update must count as a write")
	}
	MarkWritten(context.Background()) // no flag: must not panic
}

// php echoes method, path and body so replay can be checked.
func echoPHP(t *testing.T) *url.URL {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Write([]byte("php:" + r.Method + " " + r.URL.Path + " " + string(b)))
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u
}

func TestFallbackReplaysBody(t *testing.T) {
	goApp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body) // the handler consumes the body...
		if strings.Contains(string(b), "unsupported") {
			w.Header().Set(FallbackHeader, "not-ported") // ...then declines
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Write([]byte("go:" + string(b)))
	})
	s := NewStrangler(goApp, echoPHP(t), Route{Method: "POST", Path: "/api/visits/{id}/pay"})

	for body, want := range map[string]string{
		`{"amount":100}`:         `go:{"amount":100}`,
		`{"kind":"unsupported"}`: `php:POST /api/visits/9/pay {"kind":"unsupported"}`,
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("POST", "/api/visits/9/pay", strings.NewReader(body)))
		if w.Body.String() != want {
			t.Errorf("body %s: got %q, want %q", body, w.Body.String(), want)
		}
	}
}

func TestFallbackAfterWriteIsRefused(t *testing.T) {
	goApp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteListener(r.Context(), db.ExecutedQuery{SQL: "insert into payments values (1)"})
		w.Header().Set(FallbackHeader, "too-late")
		w.WriteHeader(http.StatusNoContent)
	})
	s := NewStrangler(goApp, echoPHP(t), Route{Method: "POST", Path: "/api/pay"})
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/api/pay", strings.NewReader("x")))
	if w.Code != http.StatusInternalServerError || strings.HasPrefix(w.Body.String(), "php:") {
		t.Fatalf("fallback after a write must not reach PHP: %d %q", w.Code, w.Body.String())
	}
}

func TestFallbackWithOversizedBodyIsRefused(t *testing.T) {
	goApp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if len(b) != 64 {
			t.Errorf("Go handler must still receive the whole body, got %d bytes", len(b))
		}
		w.Header().Set(FallbackHeader, "nope")
		w.WriteHeader(http.StatusNoContent)
	})
	s := NewStrangler(goApp, echoPHP(t), Route{Path: "/upload"})
	s.MaxReplayBody = 16
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/upload", strings.NewReader(strings.Repeat("a", 64))))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d", w.Code)
	}
}

type csrfVectors struct {
	AppKey          string   `json:"app_key"`
	SessionToken    string   `json:"session_token"`
	XSRFHeader      string   `json:"xsrf_header"`
	XSRFHeaderOther string   `json:"xsrf_header_other"`
	Tags            []string `json:"tags"`
	Item            string   `json:"item"`
	TaggedItemKey   string   `json:"tagged_item_key"`
}

func loadCSRF(t *testing.T) csrfVectors {
	b, err := os.ReadFile("testdata/vectors_csrf_cache.json")
	if err != nil {
		t.Fatal(err)
	}
	var v csrfVectors
	json.Unmarshal(b, &v)
	return v
}

func TestVerifyCSRF(t *testing.T) {
	v := loadCSRF(t)
	e, _ := NewEncrypter(v.AppKey, nil, AES256CBC)
	s := &Session{Data: &Array{Values: map[any]any{"_token": v.SessionToken}, Keys: []any{"_token"}}}

	req := func(method string, headers map[string]string) *http.Request {
		r := httptest.NewRequest(method, "/x", nil)
		for k, val := range headers {
			r.Header.Set(k, val)
		}
		return r
	}
	ok := []*http.Request{
		req("GET", nil),
		req("POST", map[string]string{"X-XSRF-TOKEN": v.XSRFHeader}),
		req("PUT", map[string]string{"X-CSRF-TOKEN": v.SessionToken}),
	}
	for _, r := range ok {
		if err := e.VerifyCSRF(r, s, ""); err != nil {
			t.Errorf("%s %v: %v", r.Method, r.Header, err)
		}
	}
	if err := e.VerifyCSRF(req("POST", nil), s, v.SessionToken); err != nil {
		t.Errorf("form _token: %v", err)
	}
	bad := []*http.Request{
		req("POST", nil),
		req("POST", map[string]string{"X-XSRF-TOKEN": v.XSRFHeaderOther}),
		req("DELETE", map[string]string{"X-CSRF-TOKEN": "wrong"}),
		req("PATCH", map[string]string{"X-XSRF-TOKEN": "garbage"}),
	}
	for _, r := range bad {
		if err := e.VerifyCSRF(r, s, ""); err == nil {
			t.Errorf("%s %v must fail", r.Method, r.Header)
		}
	}
	if err := e.VerifyCSRF(req("POST", map[string]string{"X-CSRF-TOKEN": v.SessionToken}), nil, ""); err == nil {
		t.Error("no session must fail")
	}
}

func TestPHPCache(t *testing.T) {
	v := loadCSRF(t)
	if got := TaggedKey(v.Tags, v.Item); got != v.TaggedItemKey {
		t.Fatalf("TaggedKey = %s, want %s (PHP)", got, v.TaggedItemKey)
	}

	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	ctx := context.Background()
	c := PHPCache{Client: client, Prefix: "app_database_app_cache"}
	p := c.Prefix
	mr.Set(p+"plain", "1")
	mr.Set(p+v.TaggedItemKey, "2")
	other := TaggedKey([]string{"users"}, "list")
	mr.Set(p+other, "3")
	mr.Set(p+"untouched", "4")
	mr.ZAdd(p+"tag:users:entries", -1, v.TaggedItemKey)
	mr.ZAdd(p+"tag:users:entries", -1, other)

	if err := c.Forget(ctx, "plain"); err != nil || mr.Exists(p+"plain") {
		t.Fatal("Forget")
	}
	if err := c.FlushTags(ctx, "users"); err != nil {
		t.Fatal(err)
	}
	if mr.Exists(p+v.TaggedItemKey) || mr.Exists(p+other) || mr.Exists(p+"tag:users:entries") {
		t.Fatal("FlushTags must delete tagged entries and the tag set")
	}
	if !mr.Exists(p + "untouched") {
		t.Fatal("unrelated keys must survive")
	}
}

func TestProxyKeepsForwardedHeaders(t *testing.T) {
	var got http.Header
	php := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer php.Close()
	u, _ := url.Parse(php.URL)
	s := NewStrangler(http.NotFoundHandler(), u)
	r := httptest.NewRequest("GET", "/page", nil)
	r.Host = "acme.example.com:8443"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("X-Forwarded-Port", "8443")
	r.Header.Set("X-Forwarded-Host", "acme.example.com:8443")
	s.ServeHTTP(httptest.NewRecorder(), r)
	if got.Get("X-Forwarded-Proto") != "https" || got.Get("X-Forwarded-Port") != "8443" || got.Get("X-Forwarded-Host") != "acme.example.com:8443" {
		t.Fatalf("forwarded headers lost: %v", got)
	}
	if got.Get("X-Forwarded-For") == "" {
		t.Fatal("X-Forwarded-For must still be set")
	}
}
