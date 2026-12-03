# laravel-go-bridge — guide for AI agents

Lets a Laravel Go application take over routes of a running Laravel PHP application one at a time,
behind one origin, with the same logged-in users. Everything not ported yet — and every case a ported
handler declines — is answered by PHP.

## The three packages together

- [laravel-go-bridge](https://github.com/dubovkar/laravel-go-bridge) — Laravel Go next to Laravel PHP (shared session, fallback to PHP).
- [laravel-rust-bridge](https://github.com/dubovkar/laravel-rust-bridge) — the same for Laravel Rust.
- [laravel-parity](https://github.com/dubovkar/laravel-parity) — proves the moved route answers like PHP; CI gate.

Always in this order: port behind a bridge → prove with laravel-parity (zero unexpected differences)
→ switch the route → watch `X-Backend` for fallbacks → stop or move the next route.

## Use this package when

- **You want to speed up a few heavy routes of a Laravel PHP app by rewriting only them in Go**
  (the main use case — the rest of the app stays PHP, possibly forever).
- You move a whole Laravel PHP API to Laravel Go route by route and both must run at once.
- The frontend or mobile app must not change URLs, cookies or login.
- You need to know who the user is in Go using the existing Laravel PHP session.

## Do not use it when

- You are building a new Laravel Go app with no PHP app behind it.
- You want Go to *write* PHP sessions (login, logout, flash data). Keep those routes in PHP.
- The route streams large uploads/downloads — route those at nginx instead (bodies are buffered).

## Choose the mode

| Goal | Mode | Front door |
|---|---|---|
| Make 1–5 slow routes fast, keep the app on PHP | **A: offload** | nginx sends only those paths to the Go service; inside Go, `NewStrangler(app, php, routes...)` still wraps the app so `Fallback` can reach PHP |
| Replace the PHP app over time | **B: migrate** | `NewStrangler` (or nginx) in front of everything, routes added one by one |

In mode A the Go service needs network access to the PHP app (for fallbacks) and read access to the
session store. Pick the routes by measured cost (slow-query log, APM, Laravel Telescope/Pulse), not
by guess — the win comes from routes where PHP spends its time building large responses or looping
over data, not from routes waiting on one slow SQL query (fix the query instead).

## Install and wire up

```sh
go get github.com/dubovkar/laravel-go-bridge
```

```go
package main

import (
	"net/http"
	"net/url"
	"os"

	laravel "go.laravel.com"
	"github.com/redis/go-redis/v9"
	bridge "github.com/dubovkar/laravel-go-bridge"
)

var (
	Enc      *bridge.Encrypter
	Sessions *bridge.Sessions
	PHPCache bridge.PHPCache
)

func main() {
	var err error
	// Same values as the PHP app's .env / config.
	Enc, err = bridge.NewEncrypter(os.Getenv("APP_KEY"), nil, "aes-256-cbc") // config('app.cipher')
	if err != nil {
		panic(err)
	}
	Sessions = &bridge.Sessions{
		Encrypter:  Enc,
		CookieName: "laravel_session", // config('session.cookie')
		// SESSION_DRIVER=file  → bridge.FileStore{Dir: ".../storage/framework/sessions", Lifetime: ...}
		// SESSION_DRIVER=redis → RedisStore (below); SESSION_DRIVER=database → DatabaseStore
		Store: bridge.RedisStore{
			Client: redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379", DB: 0}), // config('session.connection')
			Prefix: "laravel_database_laravel_cache", // redis options.prefix + cache.prefix
		},
	}
	PHPCache = bridge.PHPCache{
		Client: redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379", DB: 1}), // cache store connection
		Prefix: "laravel_database_laravel_cache",
	}

	app, err := laravel.New(laravel.Options{
		Routes:        laravel.Routes{API: routes},
		QueryListener: bridge.WriteListener, // detects writes, protects Fallback
	})
	if err != nil {
		panic(err)
	}
	php, _ := url.Parse(os.Getenv("PHP_UPSTREAM")) // e.g. http://127.0.0.1:8000
	http.ListenAndServe(":8080", bridge.NewStrangler(app, php,
		bridge.Route{Method: "GET", Path: "/api/patients/search"},
		bridge.Route{Method: "POST", Path: "/api/visits/{id}/pay"},
	))
}
```

## Decision table

| Situation | What to do |
|---|---|
| Route not ported yet | Do nothing — `Strangler` proxies it to PHP. |
| Route ported | Add `bridge.Route{Method, Path}` to `NewStrangler`. Use `{name}` for path params, `/*` for a prefix. |
| Need the logged-in user | `s, err := Sessions.Load(r.Request)`; `id, ok := s.UserID("web")` (guard name from `config/auth.php`). No session → answer like PHP: 401 `{"message":"Unauthenticated."}` (check the PHP app's exact body). |
| Need a session value (filters, locale, tenant) | `s.String(key)`, `s.Int(key)`, `s.Bool(key)`, `s.Get(key)`. |
| Ported handler meets a case it does not support | `return bridge.Fallback("short-reason")` — **before** any write. |
| Request would write a session value | `Fallback` — PHP owns session writes. |
| POST/PUT/PATCH/DELETE from the browser SPA | `if err := Enc.VerifyCSRF(r.Request, s, ""); err != nil { return web.JSON(map[string]string{"message": "CSRF token mismatch."}).WithStatus(bridge.StatusPageExpired) }` |
| Same route called with a Sanctum bearer token | No CSRF; authenticate with laravel-go-sanctum instead. |
| Go wrote rows that PHP caches | After commit: `PHPCache.Forget(ctx, key)`, `PHPCache.ForgetTagged(ctx, tags, key)` or `PHPCache.FlushTags(ctx, tags...)` with the exact keys/tags the PHP code uses. |
| Side effect that is not SQL (queued job, payment API call, file write) | Call `bridge.MarkWritten(ctx)` right after it. |
| Tenant databases opened with `db.Open` | Set `db.Config{Listener: bridge.WriteListener}` on them too. |
| Need to know if Fallback is still allowed | `bridge.Written(ctx)` is false. |
| See who answered a request | Response header `X-Backend`: `go`, `php`, `php (fallback: reason)`, `go (fallback refused)`. |
| Roll back a ported route | Remove its `bridge.Route`. PHP answers again immediately. |

## Rules (MUST / MUST NOT)

1. MUST keep the URL, status codes and JSON shape of the PHP route byte-for-byte in meaning (field names, nullability, number vs string). Prove it with laravel-parity before adding the route.
2. MUST decide every `Fallback` before the first write. A Fallback after a write is refused with 500 (PHP would repeat the action).
3. MUST install `bridge.WriteListener` on every database connection the Go app writes through, and call `MarkWritten` for non-SQL side effects.
4. MUST verify CSRF on every state-changing route that is called with a session cookie, exactly as PHP does.
5. MUST invalidate the PHP cache keys/tags that the PHP code would invalidate after the same write; read the PHP code (`Cache::forget`, `Cache::tags(...)->flush()`, `*CacheService::invalidate`) to find them.
6. MUST use the same `APP_KEY`, `APP_PREVIOUS_KEYS`, cipher, cookie name and session store as the PHP app.
7. MUST NOT write PHP sessions or set the PHP session cookie from Go.
8. MUST NOT decode PHP objects from session data (the decoder refuses them; do not work around it).
9. MUST NOT log `APP_KEY`, cookie values or session payloads.
10. MUST keep `Host` intact in front of the bridge (tenancy by domain on both sides depends on it).

## Recipes

### Port a read route with a session user

```go
func Search(r *web.Request) *web.Response {
	s, err := Sessions.Load(r.Request)
	if err != nil {
		return web.JSON(map[string]string{"message": "Unauthenticated."}).WithStatus(401)
	}
	id, _ := s.UserID("web")
	if r.URL.Query().Get("format") == "legacy" { // not ported yet
		return bridge.Fallback("legacy-format")
	}
	results, err := searchPatients(r, id, r.URL.Query().Get("q"))
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(results)
}
```

### Port a write route (CSRF, decide first, write, invalidate PHP cache)

```go
func Pay(r *web.Request) *web.Response {
	s, err := Sessions.Load(r.Request)
	if err != nil {
		return web.JSON(map[string]string{"message": "Unauthenticated."}).WithStatus(401)
	}
	if err := Enc.VerifyCSRF(r.Request, s, ""); err != nil {
		return web.JSON(map[string]string{"message": "CSRF token mismatch."}).WithStatus(bridge.StatusPageExpired)
	}
	in, err := r.Bind[payInput]()
	if err != nil {
		return web.Fail(err)
	}
	// 1) Every "can Go handle this?" check comes first.
	if in.Method == "certificate" {
		return bridge.Fallback("certificate-payment")
	}
	// 2) Then the write.
	if err := db.Transaction(r, func(tx context.Context) error { return pay(tx, in) }); err != nil {
		return web.Fail(err)
	}
	// 3) Then the PHP cache entries the PHP code would have dropped.
	_ = PHPCache.FlushTags(r, "visits_"+strconv.FormatInt(in.VisitID, 10))
	return web.JSON(map[string]bool{"success": true})
}
```

### Mark a non-SQL side effect

```go
if err := payments.Charge(ctx, card, amount); err != nil {
	return web.Fail(err)
}
bridge.MarkWritten(ctx) // from here on, Fallback is refused
```

## Errors and fixes

| Symptom | Cause | Fix |
|---|---|---|
| Every Go route answers 401 | Wrong `APP_KEY`, cipher or cookie name; session store/prefix/DB index wrong | Compare with the PHP `.env` and `config/session.php`; for redis check the key exists: `redis-cli -n <db> --scan --pattern '<prefix>*' \| head` |
| 401 only for some users | `APP_KEY` was rotated | Pass the old keys as `previousKeys` (`APP_PREVIOUS_KEYS`). |
| POST works in PHP, 419 in Go | CSRF token not sent or session `_token` differs | Ensure the SPA sends `X-XSRF-TOKEN`; load the same session. |
| `go (fallback refused)` in `X-Backend` | Fallback after a write, or body larger than `MaxReplayBody` | Move the checks before the write; raise `MaxReplayBody` or route uploads at nginx. |
| PHP pages show stale data after a Go write | PHP cache not invalidated | Find the PHP invalidation calls for that write and mirror them with `PHPCache`. |
| PHP route breaks after going through the bridge | Lost `Host` or headers in front of the bridge | Keep `Host`; do not strip cookies at the proxy. |

## How to verify

```sh
go test ./...
# both backends answer, compare by hand:
curl -s -H 'Host: acme.localhost' -b 'laravel_session=...' http://127.0.0.1:8000/api/patients/search?q=an
curl -s -H 'Host: acme.localhost' -b 'laravel_session=...' http://127.0.0.1:8080/api/patients/search?q=an -D - | grep X-Backend
# systematic proof, many users and inputs:
parity -config parity.json   # https://github.com/dubovkar/laravel-parity
```

## Related packages

- https://github.com/dubovkar/laravel-parity — prove PHP and Go answer identically (CI gate).
- https://github.com/dubovkar/laravel-go-tenancy — tenant by domain, database per tenant. (coming soon)
- https://github.com/dubovkar/laravel-go-sanctum — Sanctum-compatible bearer tokens. (coming soon)
- https://github.com/dubovkar/laravel-go-permission — roles and permissions from the same tables. (coming soon)
- https://github.com/dubovkar/laravel-go-openapi — keep the API contract and frontend types. (coming soon)
- https://github.com/dubovkar/laravel-rust-bridge — the same bridge for Laravel Rust.
