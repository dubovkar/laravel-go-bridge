---
name: port-laravel-route-to-go
description: Move one route of a running Laravel PHP application to Laravel Go behind laravel-go-bridge, prove it answers identically with laravel-parity, and roll it out safely. Use when asked to port, migrate or speed up a Laravel PHP endpoint in Go while the PHP app keeps running.
---

# Port a Laravel PHP route to Laravel Go

Follow the steps in order. Do not skip the parity step.

## 1. Understand the PHP route completely

Read, for the one route you port:

- the route definition and every middleware on it (`routes/*.php`, `bootstrap/app.php`, route groups):
  auth guard, rate limit, permission/role checks, tenancy, CSRF;
- the controller method, its FormRequest (`authorize()` and `rules()`), the service it calls and the
  resource/DTO that shapes the JSON;
- every query: tables, soft deletes (`deleted_at is null` scopes), global scopes, eager-loaded
  relations and which columns they select (this decides e.g. whether a full name includes a middle
  name);
- every side effect: session writes (`session([...])`), cache reads and invalidations
  (`Cache::remember/forget/tags`), events, jobs, notifications, other tables written;
- error responses: validation (status and body), 401/403/404 bodies, `abort()` calls.

Write down the exact response shape: field names, types, nullability, number vs string (decimal casts
are strings), date formats and time zones (Carbon serializes to UTC with microseconds).

## 2. Decide what Go handles and what it hands back

Make a list of cases. For each: "Go handles" or "Fallback to PHP". Fallback when the PHP route would:

- write a session value;
- accept an input format you do not port yet (alternate date formats, legacy params);
- produce a validation error you do not reproduce exactly;
- trigger a side effect you have not ported (jobs, notifications, external APIs).

All Fallback checks go at the top of the handler, before any write.

## 3. Implement the Go handler

- Authenticate with `Sessions.Load` (session cookie) or laravel-go-sanctum (bearer tokens).
- Resolve the tenant and database exactly as PHP does (laravel-go-tenancy).
- Authorize exactly as PHP does (laravel-go-permission), including super roles from `Gate::before`.
- State-changing routes called with a session cookie: `Enc.VerifyCSRF` → 419 on mismatch.
- Port the queries 1:1. Same filters, same ordering, same soft-delete rules.
- Writes: inside a transaction, after all Fallback checks; then invalidate the PHP cache keys/tags the
  PHP code invalidates (`PHPCache`). Non-SQL side effects: `bridge.MarkWritten(ctx)`.
- Return the same JSON. Prefer typed structs with explicit `json` tags; pointers for nullable fields.

## 4. Prove parity

Create or extend `parity.json` (https://github.com/dubovkar/laravel-parity):

- profiles: at least an admin/owner, a restricted role, and a user with several tenants/branches if the
  app has them; one anonymous profile for 401;
- variants: normal inputs, empty, invalid, boundary values, every branch you found in step 1, and the
  inputs you hand back with Fallback;
- order `baseline-first` when PHP writes session state the route reads.

Run `parity -config parity.json`. Every difference must be fixed in Go, or — only if PHP is
demonstrably wrong — recorded in `known` with a reason and reported to the user.

For write routes, run against a throwaway tenant/database copy per backend and compare the resulting
rows as well as the responses.

## 5. Roll out

- Add `bridge.Route{Method, Path}` to `NewStrangler`.
- Enable for a test tenant/environment first; watch `X-Backend` (share of `php (fallback: …)` and any
  `go (fallback refused)`), error logs and latency.
- Roll back by removing the route.

## 6. Report

Tell the user: what was ported, which cases fall back to PHP and why, parity results (counts and any
known differences), performance before/after if measured, and anything in the PHP code that looked
like a bug.
