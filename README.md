# SaloPulse Go SDK

Standard-library-only Go SDK for [SaloPulse](https://salopulse.dev). It captures
errors, SQL queries (with N+1 detection) and per-request performance, and ships
them to your SaloPulse ingest endpoint.

- Module: `github.com/mersieS/salopulse-go`
- Package: `salopulse`
- No third-party dependencies. Requires Go 1.21; route templates need Go 1.23.

The SDK is built so that it cannot break the application it observes: its own
failures are swallowed and logged once, your handlers' panics are passed on
untouched, and wrapping a `database/sql` driver or an `http.ResponseWriter`
takes nothing away from them.

## Install

```sh
go get github.com/mersieS/salopulse-go
```

## Quickstart

```go
package main

import (
	"log"
	"net/http"
	"os"

	salopulse "github.com/mersieS/salopulse-go"
)

func main() {
	if err := salopulse.Init(salopulse.Config{DSN: os.Getenv("SALOPULSE_DSN")}); err != nil {
		log.Printf("salopulse disabled: %v", err) // the app keeps running
	}
	defer salopulse.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) { // Go 1.22+ pattern
		w.Write([]byte("ok"))
	})

	http.ListenAndServe(":8080", salopulse.Middleware(mux))
}
```

If `Config.DSN` is empty, the SDK reads `SALOPULSE_DSN` from the environment.
A DSN looks like `https://<api_key>@host[:port]`. An invalid DSN is returned as
an error from `Init` and leaves the SDK disabled; every call is then a no-op.

## Configuration

```go
salopulse.Init(salopulse.Config{
	DSN:         os.Getenv("SALOPULSE_DSN"),
	Release:     "v1.2.3",     // announces a deploy event, once per release
	Service:     "checkout",
	Environment: "production",

	SampleRate:    0.25,       // share of requests to keep
	SampleRateSet: true,       // needed because 0 is a valid rate

	FilterKeys:        []string{"tc_kimlik"},                              // extra keys to mask
	FilterKeyPatterns: []*regexp.Regexp{regexp.MustCompile(`^X-Internal-`)},
	IgnoredErrors:     []error{context.Canceled},                          // never reported

	BeforeSend: func(e *salopulse.Event) *salopulse.Event {
		return e // return nil to drop the event
	},
})
```

| Field | Default | Meaning |
|---|---|---|
| `Enabled` + `EnabledSet` | on | Set both to switch the SDK off (`Enabled: false, EnabledSet: true`). |
| `SampleRate` + `SampleRateSet` | 1.0 | Decided once per request: a request arrives with all of its events or none. |
| `N1Threshold` | 10 | The same query shape this many times in one request is flagged as N+1. |
| `FlushInterval` | 5s | Pause between sends when no full batch is waiting. |
| `FlushBatchSize` | 100 | Events per request (at most 1000, the API limit). |
| `MaxBufferSize` | 10000 | Events held in memory; beyond that new events are dropped and counted. |
| `DisableSQLObfuscation` | off | Send queries as written. By default literal values become `?`. |
| `FilterKeys`, `FilterKeyPatterns` | none | Extra keys to mask in headers, user context and tags. |
| `IgnoredErrors`, `IgnoredErrorClasses`, `IgnoredErrorPatterns` | none | Errors that are never reported (`errors.Is`, type name, regexp on the type name). |
| `DisableDeploys` | off | Do not send a deploy event on `Init`. |
| `AppRoot` | auto | Directory of your code; frames under it are marked as application frames. Without it the main module from the build info decides. |
| `HTTPClient` | built in | Client used for sending (proxy, tests). Redirects are never followed. |
| `Logger` | stderr | Receives the SDK's own warnings. |

Invalid numbers (a sample rate outside 0–1, a negative interval, a batch size
above 1000) are logged and replaced by the default.

## What leaves your application

- **SQL**: the statement text with every literal replaced by `?`. Driver
  arguments are never read. A statement the SDK cannot read reliably loses
  everything after its first quote.
- **Request headers** and the client IP, on performance events and panics.
  Request bodies and query parameters are not sent.
- **User context and tags** you set yourself.

Keys are masked when they contain `password`, `secret`, `token`, `apikey`,
`authorization`, `cookie`, `credential`, card or key names (case and
separators ignored, so `current_password`, `clientSecret` and `X-Api-Key`
match), or when a short name such as `pin`, `otp`, `ssn`, `cvv` is a whole
word of the key. Values are cut at 1 KB, collections at 100 items and 8
levels, and a header set over 8 KB becomes `{"_truncated": true}`. Queries,
error messages and stack traces are cut at 8 KB.

## Middleware

`salopulse.Middleware(next http.Handler) http.Handler`:

- Opens a per-request context and emits one `performance` event per request
  (duration, status, `span_count` = queries + 1).
- Names the endpoint after the route template (`/orders/{id}`) when the
  request went through a Go 1.23+ `http.ServeMux` that the middleware wraps
  directly. Requests nothing matched keep their raw path. With another router,
  name the endpoint yourself:

  ```go
  salopulse.SetEndpoint(r.Context(), chi.RouteContext(r.Context()).RoutePattern())
  ```

- Collects the SQL captured during the request, flags N+1 and sends it when
  the request ends. At most 1000 queries per request are stored; the rest are
  still counted.
- Reports a panic and passes it on exactly as it was raised. It never writes
  to the response. `http.ErrAbortHandler` is not reported.
- Keeps `http.Hijacker` (WebSockets), `http.Pusher`, `http.Flusher`,
  `io.ReaderFrom` and `http.ResponseController` working.

## Capture API

```go
salopulse.CaptureException(ctx, err)
salopulse.CaptureMessage(ctx, "something happened", "warning")
salopulse.CaptureSQL(ctx, "SELECT * FROM users WHERE id = 1", 12 /*ms*/, 1 /*rows*/)
salopulse.SetUser(ctx, map[string]any{"id": 42, "email": "a@b.com"})
salopulse.SetTag(ctx, "plan", "pro")
salopulse.SetEndpoint(ctx, "/orders/:id")
salopulse.Flush() // send what is waiting, at most 5s
salopulse.Close() // flush and stop, at most ~5s even if the server is down
```

Pass the request's `context.Context` (available inside handlers wrapped by
`Middleware`) so events are tied to the request and take part in N+1
detection. Outside a request, pass `context.Background()`.

For work outside `net/http` (a queue consumer, a cron job) open a context
yourself:

```go
rc := salopulse.NewRequestContext("ReportJob", "JOB")
rc.Source = "job"
ctx := salopulse.WithRequestContext(ctx, rc)
```

## database/sql capture (optional)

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
```

With a connector: `sql.OpenDB(salopulse.WrapConnector(connector, "postgres"))`.

Use `db.QueryContext(ctx, ...)` / `db.ExecContext(ctx, ...)` with the request
context so queries are tied to the request. The dialect (`postgres`, `mysql`,
`sqlite`, `mssql`) belongs to the wrapped driver; several drivers can be
wrapped side by side.

The wrapper passes every optional driver feature through (transaction
options, `Ping`, session reset, the driver's own argument types, prepared
statements with context). Code that reaches for the driver's connection type
through `(*sql.Conn).Raw` receives the wrapper; call its
`Unwrap() driver.Conn` to get the real connection.

Not recorded: the number of rows a `SELECT` returns (only rows affected by
`Exec`), and `BEGIN`/`COMMIT`.

Prefer to record queries yourself? Call `salopulse.CaptureSQL` and set the
dialect once with `salopulse.SetDatabaseDialect("postgres")`.

## Delivery

Events wait in a bounded in-memory buffer and are sent in batches by one
background goroutine. A full batch is followed by the next one without a
pause. Any `2xx` answer is success; `5xx` and network errors are retried
twice; other `4xx` are not retried; after `429` the SDK waits as long as
`Retry-After` says (60s without it, at most 300s) and sends the same batch
again. Events that are lost — buffer full, undeliverable, not serializable —
are counted and logged at most once a minute and at shutdown.

## Compatibility with the other SDKs

Events use the same envelope and field names as the Ruby SDK, including the
stack frame keys (`file`, `line`, `method`, `in_app`) and the
`file:line:in 'method'` stack trace lines the API groups errors by. Known
differences: no request parameters, no source context lines in stack frames,
`error_class` is a Go type name.

## License

MIT — see [LICENSE](LICENSE).
