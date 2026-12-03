package bridge

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrNoSession means the request carries no valid Laravel PHP session.
var ErrNoSession = errors.New("bridge: no session")

// Store reads raw session payloads written by Laravel PHP. Bridge only ever
// reads: writing PHP sessions from Go would race with PHP rewriting the same
// session at the end of its own requests.
type Store interface {
	Read(ctx context.Context, id string) ([]byte, error)
}

// FileStore reads the "file" session driver (storage/framework/sessions).
// Lifetime mirrors SESSION_LIFETIME: older files count as expired, like
// FileSessionHandler::read.
type FileStore struct {
	Dir      string
	Lifetime time.Duration
}

func (s FileStore) Read(_ context.Context, id string) ([]byte, error) {
	path := filepath.Join(s.Dir, id)
	info, err := os.Stat(path)
	if err != nil {
		return nil, ErrNoSession
	}
	if s.Lifetime > 0 && time.Since(info.ModTime()) > s.Lifetime {
		return nil, ErrNoSession
	}
	return os.ReadFile(path)
}

// RedisStore reads the "redis" session driver. Laravel stores the session
// through its cache layer: key = database.redis.options.prefix +
// cache.prefix + session id, value = serialize(payload). Expiry is Redis TTL.
type RedisStore struct {
	Client *redis.Client
	// Prefix is the full key prefix, e.g. "myapp_database_myapp_cache".
	Prefix string
}

func (s RedisStore) Read(ctx context.Context, id string) ([]byte, error) {
	raw, err := s.Client.Get(ctx, s.Prefix+id).Bytes()
	if err != nil {
		return nil, ErrNoSession
	}
	// The cache layer serialized the payload string once more.
	if v, err := Unserialize(raw); err == nil {
		if str, ok := v.(string); ok {
			return []byte(str), nil
		}
	}
	return raw, nil
}

// QueryFunc runs a query and returns (payload, last_activity) for an id;
// it lets DatabaseStore work with any database layer, e.g. Laravel Go's db.
type QueryFunc func(ctx context.Context, id string) (payload string, lastActivity int64, err error)

// DatabaseStore reads the "database" session driver (sessions table,
// base64 payload, last_activity unix time).
type DatabaseStore struct {
	Query    QueryFunc
	Lifetime time.Duration
}

func (s DatabaseStore) Read(ctx context.Context, id string) ([]byte, error) {
	p, last, err := s.Query(ctx, id)
	if err != nil {
		return nil, ErrNoSession
	}
	if s.Lifetime > 0 && time.Since(time.Unix(last, 0)) > s.Lifetime {
		return nil, ErrNoSession
	}
	return base64.StdEncoding.DecodeString(p)
}

// Sessions loads Laravel PHP sessions for incoming requests.
type Sessions struct {
	Encrypter *Encrypter
	// CookieName is config('session.cookie'), e.g. "laravel_session" or
	// Str::slug(APP_NAME, '_').'_session'.
	CookieName string
	Store      Store
	// Encrypted mirrors config('session.encrypt'): the payload itself is
	// encrypted (in addition to the cookie).
	Encrypted bool
}

// Session is a read-only view of a Laravel PHP session.
type Session struct {
	ID   string
	Data *Array
}

// Load returns the session of r, or ErrNoSession.
func (s *Sessions) Load(r *http.Request) (*Session, error) {
	c, err := r.Cookie(s.CookieName)
	if err != nil {
		return nil, ErrNoSession
	}
	id, err := s.Encrypter.CookieValue(s.CookieName, c.Value)
	if err != nil || !validSessionID(id) {
		return nil, ErrNoSession
	}
	raw, err := s.Store.Read(r.Context(), id)
	if err != nil {
		return nil, ErrNoSession
	}
	if s.Encrypted {
		if raw, err = s.Encrypter.Decrypt(string(raw)); err != nil {
			return nil, ErrNoSession
		}
		// encrypt() serialized the payload string.
		if v, err := Unserialize(raw); err == nil {
			if str, ok := v.(string); ok {
				raw = []byte(str)
			}
		}
	}
	v, err := Unserialize(raw)
	if err != nil {
		return nil, ErrNoSession
	}
	arr, ok := v.(*Array)
	if !ok {
		return nil, ErrNoSession
	}
	return &Session{ID: id, Data: arr}, nil
}

// Session::isValidId — 40 alphanumeric characters.
func validSessionID(id string) bool {
	if len(id) != 40 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// Get returns a top-level session value.
func (s *Session) Get(key string) (any, bool) { return s.Data.Get(key) }

// String returns a top-level value as a string; ints and floats are
// formatted, other types report false.
func (s *Session) String(key string) (string, bool) {
	switch v, _ := s.Get(key); t := v.(type) {
	case string:
		return t, true
	case int64:
		return strconv.FormatInt(t, 10), true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	}
	return "", false
}

// Int returns a top-level value as int64, accepting numeric strings the way
// PHP's (int) cast does for plain integers.
func (s *Session) Int(key string) (int64, bool) {
	switch v, _ := s.Get(key); t := v.(type) {
	case int64:
		return t, true
	case string:
		n, err := strconv.ParseInt(t, 10, 64)
		return n, err == nil
	}
	return 0, false
}

// Bool returns a top-level boolean value.
func (s *Session) Bool(key string) (bool, bool) {
	v, _ := s.Get(key)
	b, ok := v.(bool)
	return b, ok
}

// LoginKey is the session key SessionGuard uses for a guard:
// 'login_'.$name.'_'.sha1(SessionGuard::class).
func LoginKey(guard string) string {
	sum := sha1.Sum([]byte(`Illuminate\Auth\SessionGuard`))
	return "login_" + guard + "_" + hex.EncodeToString(sum[:])
}

// UserID returns the authenticated user's identifier for a guard ("web",
// or a custom guard such as "doctor"), as an int64 or a string key.
func (s *Session) UserID(guard string) (any, bool) {
	v, ok := s.Get(LoginKey(guard))
	if !ok || v == nil {
		return nil, false
	}
	return v, true
}
