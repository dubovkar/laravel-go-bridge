package bridge

import (
	"context"
	"strings"
	"sync/atomic"

	"go.laravel.com/db"
)

// A Fallback after the Go side has already written data would make PHP
// perform the same action a second time (double charge, duplicate row).
// Strangler therefore tracks writes per request and refuses such a
// fallback with 500 instead of proxying it.
//
// Writes are detected two ways:
//   - automatically, by WriteListener on your database connections, which
//     sees every successful statement with the request context;
//   - explicitly, by calling MarkWritten for side effects that are not SQL
//     (a queued job, an HTTP call to a payment provider, a file upload).

type writeKey struct{}

// writeFlag is shared by every copy of the request context.
type writeFlag struct{ written atomic.Bool }

func withWriteFlag(ctx context.Context) (context.Context, *writeFlag) {
	f := &writeFlag{}
	return context.WithValue(ctx, writeKey{}, f), f
}

// MarkWritten records that this request changed state. After it, Fallback
// is refused for the request.
func MarkWritten(ctx context.Context) {
	if f, ok := ctx.Value(writeKey{}).(*writeFlag); ok {
		f.written.Store(true)
	}
}

// Written reports whether the request has changed state so far. Check it
// before deciding to return Fallback in complex handlers.
func Written(ctx context.Context) bool {
	f, ok := ctx.Value(writeKey{}).(*writeFlag)
	return ok && f.written.Load()
}

// WriteListener is a db.Listener that calls MarkWritten for every
// statement that is not a read. Install it on the application connection
// (laravel.Options.QueryListener) and on tenant pools (db.Config.Listener).
//
//	laravel.Options{QueryListener: bridge.WriteListener}
func WriteListener(ctx context.Context, q db.ExecutedQuery) {
	if IsWriteSQL(q.SQL) {
		MarkWritten(ctx)
	}
}

// IsWriteSQL reports whether a statement may change data. Reads are SELECT,
// SHOW, DESCRIBE, EXPLAIN and WITH ... SELECT; everything else counts as a
// write, so unknown statements err on the safe side.
func IsWriteSQL(sql string) bool {
	s := strings.TrimSpace(sql)
	for strings.HasPrefix(s, "/*") { // leading comments
		end := strings.Index(s, "*/")
		if end < 0 {
			return true
		}
		s = strings.TrimSpace(s[end+2:])
	}
	s = strings.TrimLeft(s, "(")
	first := strings.ToUpper(firstWord(s))
	switch first {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "PRAGMA":
		// SELECT ... FOR UPDATE takes locks but writes nothing.
		return false
	case "WITH":
		up := strings.ToUpper(s)
		for _, w := range []string{"INSERT ", "UPDATE ", "DELETE ", "MERGE "} {
			if strings.Contains(up, w) {
				return true
			}
		}
		return false
	}
	return true
}

func firstWord(s string) string {
	for i, r := range s {
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' || r == '(' {
			return s[:i]
		}
	}
	return s
}
