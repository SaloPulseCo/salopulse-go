package salopulse

import "context"

func client() *Client {
	defaultClientMu.Lock()
	defer defaultClientMu.Unlock()
	return defaultClient
}

func CaptureException(ctx context.Context, err error) {
	client().CaptureException(ctx, err)
}

func CaptureMessage(ctx context.Context, msg, level string) {
	client().CaptureMessage(ctx, msg, level)
}

func CaptureSQL(ctx context.Context, query string, durationMs, rowsReturned int) {
	client().CaptureSQL(ctx, query, durationMs, rowsReturned)
}

// SetUser attaches the current user to errors reported for this request.
func SetUser(ctx context.Context, attrs map[string]any) {
	if rc := RequestContextFrom(ctx); rc != nil {
		rc.SetUser(attrs)
	}
}

// SetTag attaches a key/value pair to the events of this request.
func SetTag(ctx context.Context, key string, value any) {
	if rc := RequestContextFrom(ctx); rc != nil {
		rc.SetTag(key, value)
	}
}

// SetEndpoint names the endpoint of this request, for routers the middleware
// cannot read a route template from (chi, gin, echo, gorilla/mux):
//
//	salopulse.SetEndpoint(r.Context(), chi.RouteContext(r.Context()).RoutePattern())
func SetEndpoint(ctx context.Context, endpoint string) {
	if rc := RequestContextFrom(ctx); rc != nil {
		rc.SetEndpoint(endpoint)
	}
}

func Flush() {
	client().Flush()
}

func Close() {
	client().Close()
}
