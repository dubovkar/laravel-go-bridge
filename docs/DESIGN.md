# Design: laravel-go-bridge

## Goal

Let a Laravel Go application take over a Laravel PHP application's endpoints gradually, while users,
sessions and the frontend stay exactly as they are.

## Origin

Extracted from a production migration of a multi-tenant SaaS from Laravel PHP to Laravel Go. Three
endpoints were ported with this approach and compared with the PHP originals on more than a thousand
request variants; responses were identical (the only difference found was a bug in the PHP code).

## Components

| Component | Role |
|---|---|
| `Encrypter` | Byte-compatible with `Illuminate\Encryption\Encrypter`: JSON payload `{iv, value, mac, tag}`, base64; CBC with HMAC-SHA256 over `base64(iv) . base64(value)`; GCM with a 12-byte IV and 16-byte tag; current key first, then `APP_PREVIOUS_KEYS`. |
| `CookieValue` | `EncryptCookies` stores `hmac_sha1(name . "v2", key) . "|" . value`, encrypted without serialization. The prefix is verified for each configured key; a cookie encrypted for another name fails. |
| `Unserialize` | Minimal, strict decoder for `serialize()` output. Byte-length strings, ordered arrays with int/string keys. Objects (`O:`), custom (`C:`), references (`r:`/`R:`) are refused. |
| `Store` | `FileStore` (respects `SESSION_LIFETIME` via mtime like `FileSessionHandler`), `RedisStore` (cache-backed: one extra `serialize` layer), `DatabaseStore` (base64 payload + `last_activity`, query function injected so any DB layer works). |
| `Sessions` | Cookie → session id (`Session::isValidId`: 40 alphanumerics) → store → optional `session.encrypt` decryption → array. |
| `LoginKey` / `UserID` | `SessionGuard::getName()` is `'login_'.$name.'_'.sha1(SessionGuard::class)` — the hash is of the guard class, not the user model. |
| `Strangler` | Route list → Go; everything else → PHP via `httputil.ReverseProxy` with the original `Host`. Go responses are buffered so a handler can decline with `Fallback`. The marker header never reaches the client. |

## Why read-only sessions

Laravel PHP loads the whole session at the start of a request and writes it back at the end. If Go
wrote the same session concurrently, one of the writes would be lost. Making the bridge read-only and
routing "would write" requests to PHP keeps one writer per session. Login, logout, CSRF token
rotation and flash data therefore stay in PHP until the very end of the migration.

## Fallback rules that worked in practice

A ported handler returns `Fallback` when the PHP original would:

- write a session value (for example a remembered filter or selected branch),
- persist a preference row that other PHP code caches,
- accept an input format the port does not parse yet,
- reject the input with a validation error the port does not reproduce yet.

Measure the fallback share per route (the `X-Backend` header); a route is done when it is near zero.

## Security notes

- MAC/tag verification happens before decryption; comparisons are constant-time.
- The session id is validated before it is used as a file name or a key.
- Objects are never decoded.
- `APP_KEY` grants access to every session — treat it like a database password.

## Roadmap

- Encrypted cookies other than the session (e.g. `XSRF-TOKEN` read helper).
- Sanctum SPA cookie authentication helper (with laravel-go-sanctum).
- Session writes for the final cut-over phase, behind an explicit opt-in.
- Metrics hooks (route, backend, fallback reason).
