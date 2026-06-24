# SaloPulse Go SDK

Lightweight, standard-library-only Go SDK for [SaloPulse](https://salopulse.dev).
It captures errors, SQL queries (with N+1 detection), and per-request
performance, then ships them to your SaloPulse ingest endpoint. It mirrors the
behavior of the official Ruby SDK and produces byte-compatible payloads.

- Module: `github.com/mersieS/salopulse-go`
- Package: `salopulse`
- No third-party dependencies (net/http, net/url, database/sql, encoding/json, context, sync, time).

## Install

```sh
go get github.com/mersieS/salopulse-go
```

## Quickstart

```go
package main

import (
	"net/http"
	"os"

	salopulse "github.com/mersieS/salopulse-go"
)

func main() {
	salopulse.Init(salopulse.Config{DSN: os.Getenv("SALOPULSE_DSN")})
	defer salopulse.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	http.ListenAndServe(":8080", salopulse.Middleware(mux))
}
```

If `Config.DSN` is empty, the SDK reads `SALOPULSE_DSN` from the environment.
A DSN looks like: `https://<api_key>@host[:port]`.

## Configuration

```go
salopulse.Init(salopulse.Config{
	DSN:         os.Getenv("SALOPULSE_DSN"),
	Release:     "v1.2.3",      // announces a deploy event on Init
	Service:     "checkout",
	Environment: "production",
	SampleRate:    1.0,           // see SampleRateSet below
	SampleRateSet: true,          // honor SampleRate (incl. 0 = drop all)
	Enabled:    true,
	EnabledSet: true,             // honor Enabled=false
	BeforeSend: func(e *salopulse.Event) *salopulse.Event {
		return e // return nil to drop
	},
})
```

Notes on the boolean/float "Set" flags: because Go zero values are `false`/`0`,
the SDK defaults `Enabled` to true and `SampleRate` to `1.0`. To force
`Enabled=false` or `SampleRate=0`, set the matching `EnabledSet` /
`SampleRateSet` to `true`.

## Middleware

`salopulse.Middleware(next http.Handler) http.Handler`:

- Opens a per-request context (request_id, endpoint = URL path, http_method).
- Emits one `performance` event per request (duration_ms, status_code via a
  wrapped ResponseWriter, span_count = #sql + 1).
- Collects SQL captured during the request and runs N+1 detection
  (same fingerprint repeated >= N1Threshold => `n1_detected=true`), flushing at
  request end.
- Recovers panics, captures them as exceptions, responds 500 if nothing was
  written, then re-panics so your upstream recovery still runs.

## Capture API

```go
salopulse.CaptureException(ctx, err)
salopulse.CaptureMessage(ctx, "something happened", "warning")
salopulse.CaptureSQL(ctx, "SELECT * FROM users WHERE id = 1", 12 /*ms*/, 1 /*rows*/)
salopulse.SetUser(ctx, map[string]any{"id": 42, "email": "a@b.com"})
salopulse.Flush()
salopulse.Close()
```

Pass the request's `context.Context` (available inside handlers wrapped by
`Middleware`) so events are correlated to the request and participate in N+1
detection. Outside a request, pass `context.Background()`.

Every function is safe to call before `Init` or when the SDK is disabled / the
DSN is invalid — it simply becomes a no-op and never panics into your app.

## database/sql capture (optional)

Wrap your driver to capture every query automatically:

```go
import (
	"database/sql"
	"github.com/lib/pq"
	salopulse "github.com/mersieS/salopulse-go"
)

func init() {
	sql.Register("salopulse-postgres", salopulse.WrapDriver(&pq.Driver{}, "postgres"))
}

db, _ := sql.Open("salopulse-postgres", dsn)
// Use db.QueryContext(ctx, ...) / db.ExecContext(ctx, ...) with the request
// context so queries correlate to the request and feed N+1 detection.
```

Prefer a manual helper? Call `salopulse.CaptureSQL(ctx, query, durationMs, rows)`
yourself. Set the dialect once with `salopulse.SetDatabaseDialect("postgres")`.

## License

MIT — see [LICENSE](LICENSE).
