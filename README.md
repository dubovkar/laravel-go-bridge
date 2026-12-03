# laravel-go-bridge

Run **Laravel PHP and [Laravel Go](https://laravel.com/go) side by side** and move your application
to Go one endpoint at a time — same domain, same frontend, same logged-in users.

> **Work in progress — not ready for production.** The API may change before 0.1 is tagged.
> Unofficial community package, not affiliated with the Laravel team.

## What problem it solves

Rewriting a Laravel PHP application in one go is risky: months of parallel work, a big-bang switch,
and no way back. The safer path is the *strangler fig* pattern — put the new backend in front, serve
the endpoints you have already ported, and pass everything else to the old application. For that to
work with Laravel you need three things this package provides:

1. **Shared login.** Users keep logging in through Laravel PHP. The Go side reads the same encrypted
   session cookie with your `APP_KEY` and the same session store, so it knows who the user is —
   without a second login and without touching PHP code.
2. **One origin, per-route switching.** A small router serves listed routes with Go and proxies the
   rest to PHP, preserving the `Host` header (tenancy by domain keeps working).
3. **A safe way out.** A Go handler that meets a case it does not support yet returns
   `bridge.Fallback("reason")`, and the request is answered by PHP instead — the user never notices.

Pair it with [laravel-parity](https://github.com/dubovkar/laravel-parity) to prove each ported
endpoint returns the same responses as the PHP original.

## Features

- Decrypts Laravel PHP values and cookies: `aes-128-cbc`, `aes-256-cbc`, `aes-128-gcm`, `aes-256-gcm`,
  key rotation through `APP_PREVIOUS_KEYS`, constant-time MAC checks.
- Verifies the cookie value prefix (`CookieValuePrefix`), so a value encrypted for another cookie is
  rejected exactly like in PHP.
- Reads sessions from the **file**, **redis** and **database** drivers, encrypted sessions
  (`session.encrypt`) included. Read-only by design.
- Strict PHP `unserialize` decoder for session data (null, bool, int, float, string, arrays).
  **PHP objects are refused** — no deserialization attack surface.
- `SessionGuard` logins: `session.UserID("web")` for any guard name.
- `Strangler` router with per-route switching (`{param}` segments, `/*` prefixes), `Fallback`
  hand-back and an `X-Backend` response header telling which side answered.
- **Write routes:** the request body is kept so a declined POST/PUT/PATCH/DELETE is replayed to PHP
  intact; a Fallback *after* Go has written data is refused (PHP would repeat the action) — writes are
  detected by `WriteListener` on your connections or marked with `MarkWritten`.
- **CSRF exactly like Laravel** (`VerifyCSRF`: `_token`, `X-CSRF-TOKEN`, encrypted `X-XSRF-TOKEN`).
- **PHP cache invalidation** after Go writes: `PHPCache.Forget`, `ForgetTagged`, `FlushTags`,
  byte-compatible with Laravel's redis store and tagged cache.
- Tested against vectors produced by Laravel PHP itself (`testdata/vectors.json`).

## Install

```sh
go get github.com/dubovkar/laravel-go-bridge
```

Requires Go 1.27+ and Laravel Go 0.1.x.

## Usage

```go
enc, _ := bridge.NewEncrypter(os.Getenv("APP_KEY"), nil, "aes-256-cbc")

sessions := &bridge.Sessions{
    Encrypter:  enc,
    CookieName: "laravel_session",          // config('session.cookie')
    Store: bridge.RedisStore{                // or FileStore / DatabaseStore
        Client: redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"}),
        Prefix: "laravel_database_laravel_cache", // redis prefix + cache prefix
    },
}

// In a Laravel Go handler or middleware:
s, err := sessions.Load(r.Request)
if err != nil {
    return web.JSON(map[string]string{"message": "Unauthenticated."}).WithStatus(401)
}
userID, _ := s.UserID("web")

// A case this Go handler does not handle yet:
if needsSessionWrite {
    return bridge.Fallback("session-write")
}
```

One origin for both backends:

```go
app, _ := laravel.New(options)            // your Laravel Go application
php, _ := url.Parse("http://127.0.0.1:8000")

http.ListenAndServe(":8080", bridge.NewStrangler(app, php,
    bridge.Route{Method: "GET", Path: "/api/patients/search"},
    bridge.Route{Method: "GET", Path: "/api/calendar/*"},
))
```

In production you can route at nginx or your load balancer instead; the `Fallback` contract and the
session reader stay the same.

## For AI agents

Start with [AGENTS.md](AGENTS.md) (rules, decision table, recipes) and the skill
[`.agents/skills/port-laravel-route-to-go`](.agents/skills/port-laravel-route-to-go/SKILL.md).
A machine-readable index is in [llms.txt](llms.txt).

## Migration workflow

1. Put Laravel Go (with `Strangler`) in front of Laravel PHP with an empty route list.
2. Port one read endpoint, keep the URL and JSON shape, return `Fallback` for unsupported cases.
3. Prove parity with laravel-parity, then add the route.
4. Roll out per environment or per tenant; roll back by removing the route.
5. Repeat. Move login and session writing to Go last.

## What it deliberately does not do

- **Write PHP sessions.** PHP rewrites the whole session at the end of its requests; a concurrent Go
  write would be lost or would clobber PHP's. Requests that must change the session go to PHP.
- **Dispatch PHP jobs or events.** Port the side effects together with the route, or keep the route
  in PHP.
- **Decode PHP objects** in serialized data.
- Replace your load balancer. `Strangler` buffers Go responses (to support `Fallback`); for large
  downloads route them at the proxy level.

## Security

Report vulnerabilities privately — see [SECURITY.md](SECURITY.md). The application key gives full
access to every session: keep it in your secret store and pass it through the environment.

## License

MIT — see [LICENSE](LICENSE).
