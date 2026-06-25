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

func SetUser(ctx context.Context, attrs map[string]any) {
	if rc := RequestContextFrom(ctx); rc != nil {
		rc.SetUser(attrs)
	}
}

func Flush() {
	client().Flush()
}

func Close() {
	client().Close()
}
