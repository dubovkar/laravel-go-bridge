package bridge

import (
	"crypto/subtle"
	"errors"
	"net/http"
)

// ErrCSRFMismatch means a state-changing request carried no valid CSRF
// token. Laravel PHP answers it with 419 (Page Expired); so should you.
var ErrCSRFMismatch = errors.New("bridge: CSRF token mismatch")

// StatusPageExpired is the status Laravel PHP returns on a CSRF mismatch.
const StatusPageExpired = 419

// VerifyCSRF checks a request the way Laravel PHP's PreventRequestForgery
// (formerly VerifyCsrfToken) middleware does, against the PHP session:
//
//   - GET, HEAD and OPTIONS are never checked;
//   - the token comes from the "_token" form field, else the X-CSRF-TOKEN
//     header, else the X-XSRF-TOKEN header (the encrypted XSRF-TOKEN cookie
//     that axios and the Laravel SPA tooling send automatically);
//   - it must equal the session "_token" (constant-time comparison).
//
// Use it on every ported route that changes state and is called by a
// browser with a session cookie. Token-authenticated API clients (Sanctum
// bearer tokens) do not use CSRF.
//
// formToken is the "_token" field if the handler already parsed the body;
// pass "" for JSON APIs.
func (e *Encrypter) VerifyCSRF(r *http.Request, s *Session, formToken string) error {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	if s == nil {
		return ErrCSRFMismatch
	}
	want, ok := s.String("_token")
	if !ok || want == "" {
		return ErrCSRFMismatch
	}
	got := formToken
	if got == "" {
		got = r.Header.Get("X-CSRF-TOKEN")
	}
	if got == "" {
		if h := r.Header.Get("X-XSRF-TOKEN"); h != "" {
			// decrypt($header, serialized: false), then CookieValuePrefix::remove:
			// the prefix is dropped without being verified, as in PHP.
			if plain, err := e.Decrypt(h); err == nil && len(plain) > 41 {
				got = string(plain[41:])
			}
		}
	}
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return ErrCSRFMismatch
	}
	return nil
}
