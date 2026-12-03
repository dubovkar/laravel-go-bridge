# laravel-go-bridge

**Move only your heaviest Laravel routes to [Laravel Go](https://laravel.com/go)** — the report that
takes seconds, the schedule grid, the search — and keep the rest of the application on Laravel PHP.
Same domain, same frontend, same logged-in users. And when you are ready, the same bridge lets you
migrate the whole app route by route.

> **Work in progress — not ready for production.** The API may change before 0.1 is tagged.
> Unofficial community package, not affiliated with the Laravel team.

## What problem it solves

Most Laravel apps are fast enough everywhere except a few routes that build big responses or crunch
data in PHP. Rewriting the whole app for those few routes makes no sense; leaving them slow hurts
every user. The bridge lets you rewrite **just those routes** in Go:

1. **Shared login.** Users keep logging in through Laravel PHP. Go reads the same encrypted session
   cookie with your `APP_KEY` and the same session store, so it knows who the user is — no second
   login, no changes to the PHP app.
2. **One origin.** nginx sends the chosen paths to Go; everything else stays on PHP. Or put the
   bridge's router in front of both.
3. **A safe way out.** A Go handler that meets a case it does not support yet returns
   `bridge.Fallback("reason")`, and PHP answers instead — the user never notices. Write routes are
   covered too: the body is replayed intact, and a fallback after Go already wrote data is refused.
4. **PHP stays consistent.** CSRF is checked exactly like Laravel, and the PHP cache entries the old
   code would drop are invalidated after Go writes.

Measured on a production CRM (2 vCPU staging, ~12,000 patients), the day-schedule endpoint ported this
way went from 222 ms to 39 ms median, and from 1.2 s to 0.2 s under 10 concurrent users, with
responses verified identical to PHP on more than a thousand request variants.

Pair it with [laravel-parity](https://github.com/dubovkar/laravel-parity) to prove each ported route
returns the same responses as the PHP original.

## How the three fit together

| Package | Role |
|---|---|
| [laravel-go-bridge](https://github.com/dubovkar/laravel-go-bridge) | Runs **Laravel Go** next to your Laravel PHP app: reads the PHP session, serves the routes you moved, hands everything else (and every case it does not support yet) back to PHP. |
| [laravel-rust-bridge](https://github.com/dubovkar/laravel-rust-bridge) | The same for **Laravel Rust**. |
| [laravel-parity](https://github.com/dubovkar/laravel-parity) | Proves a moved route answers **exactly like the PHP original** before you switch, and keeps proving it in CI. Works with either bridge (or any backend). |

```
                    ┌─► /api/heavy-route ─► Laravel Go / Rust service ──(fallback)──┐
browser / mobile ─► nginx                    (laravel-go-bridge or                   │
                    │                         laravel-rust-bridge)                   ▼
                    └─► everything else ───────────────────────────────────────► Laravel PHP

laravel-parity:  same requests, several users ─► PHP and Go/Rust ─► semantic JSON diff ─► CI
```

The workflow:

1. **Pick** a slow route (APM, slow logs, Telescope/Pulse).
2. **Port** it to Go or Rust behind the bridge — same URL, same JSON; unsupported cases fall back to PHP.
3. **Prove** it with laravel-parity: the same requests as different users against both backends, zero
   unexpected differences.
4. **Switch** the route (nginx or the bridge's route list) and watch the `X-Backend` header — parity
   reports how many requests the new code served and how many it handed back to PHP.
5. **Stop or continue.** Keep only the heavy routes on Go/Rust, or repeat route by route until PHP is
   gone. Rolling a route back is one line.

## Two ways to use it

**A. Offload selected routes (recommended start).** nginx routes a handful of paths to the Go
service; the bridge inside Go authenticates users from the PHP session and falls back to PHP for
anything the Go handler declines. Nothing else changes, and Go is not in the path of the rest of the
app.

```nginx
# Heavy routes → Go (the Go service falls back to PHP by itself when needed)
location = /api/calendar/data      { proxy_pass http://go_app; proxy_set_header Host $host; }
location = /api/reports/debts      { proxy_pass http://go_app; proxy_set_header Host $host; }
# Everything else → PHP as before
location / { try_files $uri /index.php?$query_string; }
```

**B. Migrate the whole app.** Put `bridge.NewStrangler` in front of both backends, start with an
empty route list, and move routes over one by one.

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

## Workflow (both modes)

1. Pick the route (mode A) or start with an empty route list (mode B).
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
