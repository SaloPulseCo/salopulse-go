# Changelog

All notable changes to this project are documented here. This project adheres
to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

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
