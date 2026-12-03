// Package bridge lets a Laravel Go application run side by side with the
// Laravel PHP application it replaces, so endpoints can move to Go one at
// a time behind a single origin:
//
//   - Encrypter and CookieValue read cookies encrypted by Laravel PHP
//     (APP_KEY, APP_PREVIOUS_KEYS, all four Laravel ciphers);
//   - Sessions reads Laravel PHP sessions (file, redis, database drivers)
//     and SessionGuard logins, read-only;
//   - Strangler serves ported routes with Go and proxies the rest to PHP,
//     and Fallback lets a Go handler hand a request back to PHP.
//
// See README.md and docs/DESIGN.md.
package bridge
