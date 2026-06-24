package salopulse

import "context"

// client returns the package-level singleton.
func client() *Client {
	defaultClientMu.Lock()
	defer defaultClientMu.Unlock()
	return defaultClient
}

// CaptureException records err on the default client. The context may carry a
// request scope (from Middleware); pass context.Background() if none. Safe to
// call before Init.
func CaptureException(ctx context.Context, err error) {
	client().CaptureException(ctx, err)
}

// CaptureMessage records a message at the given level ("info", "warning",
// "error"). Safe to call before Init.
func CaptureMessage(ctx context.Context, msg, level string) {
	client().CaptureMessage(ctx, msg, level)
}

// CaptureSQL records a SQL query. When ctx carries a request scope, the event
// participates in N+1 detection and is flushed at request end. Safe to call
// before Init.
func CaptureSQL(ctx context.Context, query string, durationMs, rowsReturned int) {
	client().CaptureSQL(ctx, query, durationMs, rowsReturned)
}

// SetUser attaches user attributes to the request scope carried by ctx. It is a
// no-op when ctx has no request scope. Mirrors Client#set_user.
func SetUser(ctx context.Context, attrs map[string]any) {
	if rc := RequestContextFrom(ctx); rc != nil {
		rc.SetUser(attrs)
	}
}

// Flush blocks until buffered events are sent (or a 5s timeout elapses).
func Flush() {
	client().Flush()
}

// Close flushes remaining events and stops the background flusher. Call on
// shutdown.
func Close() {
	client().Close()
}
