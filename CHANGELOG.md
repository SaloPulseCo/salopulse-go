# Changelog

All notable changes to this project are documented here. This project adheres
to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.1.0] - unreleased

Hardening release. No exported function, type or field was removed or changed
in signature; several behaviours changed and are listed first.

### Changed
- **SQL is obfuscated by default.** Literal values in captured queries are
  replaced with `?` before the event is built, per database dialect. A
  statement the SDK cannot read reliably loses everything after its first
  quote. Set `DisableSQLObfuscation: true` to send raw queries as before.
- **The middleware no longer writes to the response when a handler panics.**
  It used to answer 500 before passing the panic on, which took the response
  away from the application's own recovery middleware. The panic is still
  reported and still passed on; the performance event records status 500.
- **Stack frames use the keys the API and dashboard read**: `file`, `line`,
  `method` (were `filename`, `lineno`, `function`), plus `package` for
  dependency frames. The SDK's own frames and `runtime.gopanic` are left out,
  so the first frame is the line that failed. `stack_trace` lines read
  `file:line:in 'method'`, the shape the API groups errors by. Existing error
  groups will regroup once.
- Exceptions no longer carry `level: "error"` (the Ruby SDK sends none), so a
  new error starts at the same severity whichever SDK reported it.
  `CaptureMessage` keeps its level.
- `error_class` looks through plain wrappers: `fmt.Errorf("...: %w", err)`
  reports the type of `err` instead of `fmt.wrapError`. A non-error panic
  value is reported as `panic`.
- Sensitive keys are matched by fragment instead of an exact list, so
  `current_password`, `clientSecret`, `auth_token` and `X-Csrf-Token` are now
  masked. Short names (`pin`, `otp`, `ssn`, `cvv`, `cvc`, `pwd`) match as
  whole words. Typed containers (`map[string]string`, structs, slices of
  maps) are walked too.
- Sampling is decided once per request instead of once per event, so with a
  sample rate below 1 a request arrives with all of its events or none.
- A `429` answer is no longer retried after half a second. The SDK pauses for
  the `Retry-After` time (60 s when absent, at most 300 s) and then sends the
  same batch again.
- Any `2xx` answer counts as success, not only `202`. Redirects are not
  followed.
- The endpoint is the route template (`/orders/{id}`) when the request went
  through a Go 1.23+ `http.ServeMux`; unmatched requests keep their raw path.
- A second `Init` replaces the running client instead of leaving its
  goroutine and buffer behind; the old buffer is flushed first.
- `Init` returns an error instead of `nil` when it recovers from a panic.
- The deploy event is sent once per release value, not on every `Init`.
- `http.ErrAbortHandler` is not reported as an error.
- `duration_ms` values are rounded instead of cut.
- `WrapDriver` no longer overwrites a dialect chosen earlier with
  `SetDatabaseDialect`; each wrapped driver reports its own.

### Added
- `Config.FilterKeys`, `Config.FilterKeyPatterns`: extra keys to mask.
- `Config.DisableSQLObfuscation`, `Config.DisableDeploys`, `Config.HTTPClient`.
- `Config.IgnoredErrors`, `IgnoredErrorClasses`, `IgnoredErrorPatterns`.
- `SetTag`, `SetEndpoint` and the matching `RequestContext` methods;
  `RequestContext.Source` and `ParentRequestID`.
- `WrapConnector` for `sql.OpenDB`; wrapped connections have `Unwrap()`.
- `Transport.Send` (context, full result) and `Buffer.TakeDropped`.
- The envelope carries `environment`, `source`, `parent_request_id` and
  `tags`. `Config.Environment` existed before but was never sent. The API does
  not store these yet.
- Panics reported by the middleware carry `environment_data` (IP and masked
  headers).
- Size limits: queries, error messages and stack traces are cut at 8 KB;
  header, tag and user-context values at 1 KB; collections at 100 items and
  8 levels; a header set over 8 KB becomes `{"_truncated": true}`.
- Lost events are logged: events dropped because the buffer was full, batches
  that could not be delivered and events that could not be serialized are
  counted and written to the logger at most once a minute and at shutdown.
- Invalid numbers in `Config` are logged and replaced by their defaults;
  `FlushBatchSize` is capped at the API limit of 1000.
- CI workflow (gofmt, vet, race tests on Go 1.21, 1.23 and stable).

### Fixed
- `WrapDriver` hid the driver's optional features from `database/sql`:
  transactions with an isolation level or read-only flag failed, the driver's
  own argument types were rejected, `Ping` and session reset never reached
  the driver, and prepared statements lost their context. The wrapper now
  passes every optional interface through and behaves like the bare driver.
- A query the driver declined with `driver.ErrSkip` (MySQL without
  `interpolateParams`) was recorded twice, once outside its request.
- The middleware's `ResponseWriter` hid `http.Hijacker`, which broke
  WebSocket upgrades, and gave `http.ResponseController` nothing to unwrap.
- Data race between `Close`/`Init` and every capture call.
- `Close` could block for 46 seconds when the server accepted connections
  but did not answer. It now returns within about five seconds and reports
  what it had to leave behind.
- The flusher sent one batch per interval, capping a process at 20 events per
  second by default. It now keeps sending while full batches are waiting.
- One event that could not be serialized (a `NaN`, a `func` in the user
  context) made the whole batch fail. Such values are turned into strings up
  front, and an event that still cannot be encoded is left out on its own.
- `Flush` returned while a batch picked up by the background sender was still
  in flight.
- A request running a very large number of queries kept every one of them in
  memory. At most 1000 are stored per request; the rest are still counted.
- A query that finished after its request had ended was dropped.
- A panicking `BeforeSend` hook, logger or `Error()`/`String()` method could
  reach the application or take the rest of the request's events with it.
- With `AppRoot` unset every frame outside the Go installation counted as
  application code, including the SDK's own; `/app` also claimed `/app-old`.
- The test suite no longer makes network requests.

## [1.0.0] - 2026-06-25

### Added
- Initial release of the SaloPulse Go SDK.
- `salopulse.Init(Config)` with DSN parsing (env fallback `SALOPULSE_DSN`),
  sampling, enabled flag, and a `BeforeSend` hook.
- `salopulse.Middleware` (net/http): per-request context, performance events,
  panic capture + re-panic, request-scope SQL flush with N+1 detection.
- Capture API: `CaptureException`, `CaptureMessage`, `CaptureSQL`, `SetUser`,
  `Flush`, `Close`.
- Optional `database/sql` driver wrapper (`WrapDriver`) for automatic SQL
  capture, plus `SetDatabaseDialect`.
- Background buffer + flusher with bounded buffer and exponential-backoff
  transport (202 success; retry 5xx/429; no retry other 4xx).
- PII sanitizer for user context, headers, and params.
- Deploy event announced on `Init` when `Release` is set.
- Byte-compatible wire protocol with the reference Ruby SDK.
