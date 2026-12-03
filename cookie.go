package bridge

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"net/url"
)

// ErrInvalidCookie means the cookie is not a valid Laravel encrypted cookie
// for this name and these keys.
var ErrInvalidCookie = errors.New("bridge: invalid cookie")

// CookieValue decrypts a cookie set by Laravel PHP's EncryptCookies
// middleware and verifies its value prefix (CookieValuePrefix: hmac-sha1 of
// name+"v2"), so a value encrypted for another cookie name is rejected —
// the same check Laravel PHP performs.
func (e *Encrypter) CookieValue(name, raw string) (string, error) {
	if v, err := url.QueryUnescape(raw); err == nil {
		raw = v
	}
	plain, err := e.Decrypt(raw)
	if err != nil {
		return "", ErrInvalidCookie
	}
	for _, key := range e.keys {
		prefix := cookiePrefix(name, key)
		if len(plain) > len(prefix) && hmac.Equal(plain[:len(prefix)], []byte(prefix)) {
			return string(plain[len(prefix):]), nil
		}
	}
	return "", ErrInvalidCookie
}

func cookiePrefix(name string, key []byte) string {
	h := hmac.New(sha1.New, key)
	h.Write([]byte(name + "v2"))
	return hex.EncodeToString(h.Sum(nil)) + "|"
}
