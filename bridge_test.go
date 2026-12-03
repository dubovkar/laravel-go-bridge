package bridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// testdata/vectors.json is produced by Laravel PHP itself
// (Illuminate\Encryption\Encrypter + CookieValuePrefix + serialize).
type vectors struct {
	Encrypter []struct {
		Cipher          string `json:"cipher"`
		AppKey          string `json:"app_key"`
		PreviousKey     string `json:"previous_key"`
		CookieName      string `json:"cookie_name"`
		SessionID       string `json:"session_id"`
		Cookie          string `json:"cookie"`
		CookieOldKey    string `json:"cookie_old_key"`
		CookieWrongName string `json:"cookie_wrong_name"`
		Serialized      string `json:"serialized"`
	} `json:"encrypter"`
	SessionPayload string `json:"session_payload"`
	RedisValue     string `json:"redis_value"`
}

func load(t *testing.T) vectors {
	t.Helper()
	b, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCookiesFromPHP(t *testing.T) {
	for _, c := range load(t).Encrypter {
		t.Run(c.Cipher, func(t *testing.T) {
			e, err := NewEncrypter(c.AppKey, nil, c.Cipher)
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.CookieValue(c.CookieName, c.Cookie)
			if err != nil || got != c.SessionID {
				t.Fatalf("CookieValue = %q, %v", got, err)
			}
			if _, err := e.CookieValue(c.CookieName, c.CookieWrongName); err == nil {
				t.Fatal("a value encrypted for another cookie name must be rejected")
			}
			if _, err := e.CookieValue(c.CookieName, c.CookieOldKey); err == nil {
				t.Fatal("old-key cookie must fail without APP_PREVIOUS_KEYS")
			}
			rotated, _ := NewEncrypter(c.AppKey, []string{c.PreviousKey}, c.Cipher)
			if got, err := rotated.CookieValue(c.CookieName, c.CookieOldKey); err != nil || got != c.SessionID {
				t.Fatalf("rotation: %q, %v", got, err)
			}
		})
	}
}

func TestSerializedValueFromPHP(t *testing.T) {
	for _, c := range load(t).Encrypter {
		e, _ := NewEncrypter(c.AppKey, nil, c.Cipher)
		plain, err := e.Decrypt(c.Serialized)
		if err != nil {
			t.Fatalf("%s: %v", c.Cipher, err)
		}
		v, err := Unserialize(plain)
		if err != nil {
			t.Fatal(err)
		}
		arr := v.(*Array)
		b, _ := arr.Get("b")
		list := b.(*Array)
		s, _ := list.Get(3)
		if one, _ := arr.Get("a"); one != int64(1) || s != "Привіт" {
			t.Fatalf("%s: unexpected %#v / %#v", c.Cipher, one, s)
		}
	}
}

func TestEncryptRoundTrip(t *testing.T) {
	for _, c := range load(t).Encrypter {
		e, _ := NewEncrypter(c.AppKey, nil, c.Cipher)
		out, err := e.Encrypt([]byte("hello"))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := e.Decrypt(out); err != nil || string(got) != "hello" {
			t.Fatalf("%s: %q %v", c.Cipher, got, err)
		}
	}
}

func TestTamperedPayloadRejected(t *testing.T) {
	c := load(t).Encrypter[1] // aes-256-cbc
	e, _ := NewEncrypter(c.AppKey, nil, c.Cipher)
	raw, _ := url.QueryUnescape(c.Cookie)
	b := []byte(raw)
	b[20] ^= 1
	if _, err := e.Decrypt(string(b)); err == nil {
		t.Fatal("tampered payload must not decrypt")
	}
}

func TestUnserializeSession(t *testing.T) {
	v, err := Unserialize([]byte(load(t).SessionPayload))
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{Data: v.(*Array)}
	if id, ok := s.UserID("doctor"); !ok || id != int64(148) {
		t.Fatalf("UserID = %v %v", id, ok)
	}
	if _, ok := s.UserID("web"); ok {
		t.Fatal("other guard must not be logged in")
	}
	if v, ok := s.Get("schedule_branch_id"); !ok || v != nil {
		t.Fatalf("null value: %v %v", v, ok)
	}
	if b, ok := s.Bool("schedule_show_empty_columns"); !ok || b {
		t.Fatal("bool")
	}
	if name, _ := s.String("name"); name != `Ольга "O"` {
		t.Fatalf("multibyte string with quotes: %q", name)
	}
	if p, _ := s.String("price"); p != "12.5" {
		t.Fatalf("float: %q", p)
	}
}

func TestUnserializeRejectsObjects(t *testing.T) {
	if _, err := Unserialize([]byte(`O:8:"stdClass":0:{}`)); err == nil {
		t.Fatal("objects must be refused")
	}
	for _, bad := range []string{`s:5:"abc";`, `a:1:{i:0;}`, `i:x;`, `s:3:"abc"`, `a:1:{d:1.5;i:1;}`} {
		if _, err := Unserialize([]byte(bad)); err == nil {
			t.Errorf("malformed %q accepted", bad)
		}
	}
}

func TestSessionsLoadFileAndRedisFormat(t *testing.T) {
	v := load(t)
	c := v.Encrypter[1]
	e, _ := NewEncrypter(c.AppKey, nil, c.Cipher)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, c.SessionID), []byte(v.SessionPayload), 0o600); err != nil {
		t.Fatal(err)
	}
	sessions := &Sessions{Encrypter: e, CookieName: c.CookieName, Store: FileStore{Dir: dir, Lifetime: time.Hour}}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: c.CookieName, Value: c.Cookie})
	s, err := sessions.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := s.UserID("doctor"); id != int64(148) {
		t.Fatalf("UserID = %v", id)
	}

	// Expired file.
	old := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(filepath.Join(dir, c.SessionID), old, old)
	if _, err := sessions.Load(r); err == nil {
		t.Fatal("expired file session must not load")
	}

	// Redis values are serialize(payload): unwrap once.
	inner, err := Unserialize([]byte(v.RedisValue))
	if err != nil || inner.(string) != v.SessionPayload {
		t.Fatal("redis value must unwrap to the session payload")
	}
}

func TestLoginKey(t *testing.T) {
	if got := LoginKey("web"); got != "login_web_59ba36addc2b2f9401580f014c7f58ea4e30989d" {
		t.Fatalf("LoginKey = %s", got)
	}
}

func TestStrangler(t *testing.T) {
	php := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("php:" + r.Host + r.URL.Path))
	}))
	defer php.Close()
	goApp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("decline") == "1" {
			w.Header().Set(FallbackHeader, "not-ported")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Write([]byte("go:" + r.URL.Path))
	})
	u, _ := url.Parse(php.URL)
	s := NewStrangler(goApp, u, Route{Method: "GET", Path: "/api/search"}, Route{Path: "/api/calendar/*"})

	cases := []struct{ method, target, body, backend string }{
		{"GET", "/api/search", "go:/api/search", "go"},
		{"POST", "/api/search", "php:acme.example.com/api/search", "php"},
		{"GET", "/api/calendar/month", "go:/api/calendar/month", "go"},
		{"GET", "/api/calendars", "php:acme.example.com/api/calendars", "php"},
		{"GET", "/api/search?decline=1", "php:acme.example.com/api/search", "php (fallback: not-ported)"},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.target, nil)
		r.Host = "acme.example.com"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Body.String() != c.body || w.Header().Get(BackendHeader) != c.backend {
			t.Errorf("%s %s: body %q backend %q", c.method, c.target, w.Body.String(), w.Header().Get(BackendHeader))
		}
		if w.Header().Get(FallbackHeader) != "" {
			t.Errorf("%s %s: fallback marker leaked to the client", c.method, c.target)
		}
	}
}

func TestFallbackResponse(t *testing.T) {
	if Fallback("x").Header.Get(FallbackHeader) != "x" {
		t.Fatal("Fallback must set the marker header")
	}
}
