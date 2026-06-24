package salopulse

import (
	"context"
	"reflect"
)

// CaptureSQL records a SQL query. When ctx carries a request context, the event
// is buffered in request scope (so N+1 detection and sequence numbering apply)
// and flushed at request end; otherwise it is enqueued immediately. Mirrors
// Client#capture_sql.
func (c *Client) CaptureSQL(ctx context.Context, query string, durationMs, rowsReturned int) {
	defer func() { _ = recover() }()
	if c.disabled() || !c.sample() {
		return
	}

	rc := RequestContextFrom(ctx)
	fingerprint := Fingerprint(query)

	data := map[string]any{
		"query":       query,
		"duration_ms": durationMs,
		"n1_detected": false,
	}
	// rows_returned is nullable; a negative sentinel means "unknown" and is
	// omitted (matching the Ruby SDK's nil/compact behavior).
	if rowsReturned >= 0 {
		data["rows_returned"] = rowsReturned
	}
	requestID := ""
	if rc != nil {
		data["endpoint"] = rc.Endpoint
		data["http_method"] = rc.HTTPMethod
		requestID = rc.RequestID
	}

	e := c.buildEvent("sql", data, requestID, map[string]any{
		"database_dialect": detectDialect(query),
	})

	if rc != nil {
		rc.recordSQLEvent(e, fingerprint)
		return
	}
	c.enqueue(e)
}

// CaptureException records an error with a stack trace. Mirrors
// Client#capture_exception.
func (c *Client) CaptureException(ctx context.Context, err error) {
	defer func() { _ = recover() }()
	if c.disabled() || !c.sample() || err == nil {
		return
	}

	rc := RequestContextFrom(ctx)
	frames := captureStackFrames(3, c.cfg.AppRoot)

	data := map[string]any{
		"error_class":  errorClass(err),
		"message":      err.Error(),
		"stack_trace":  stackTrace(frames),
		"stack_frames": frames,
		"level":        "error",
	}
	requestID := ""
	if rc != nil {
		data["endpoint"] = rc.Endpoint
		data["http_method"] = rc.HTTPMethod
		requestID = rc.RequestID
		if user := rc.User(); user != nil {
			data["user_context"] = ScrubHash(user)
		}
	}

	c.enqueue(c.buildEvent("error", data, requestID, nil))
}

// CaptureMessage records a message as an error-type event with the given level.
// Mirrors Client#capture_message.
func (c *Client) CaptureMessage(ctx context.Context, message, level string) {
	defer func() { _ = recover() }()
	if c.disabled() || !c.sample() {
		return
	}
	if level == "" {
		level = "info"
	}

	rc := RequestContextFrom(ctx)
	data := map[string]any{
		"error_class": "Salopulse::Message",
		"message":     message,
		"stack_trace": "",
		"level":       level,
	}
	requestID := ""
	if rc != nil {
		data["endpoint"] = rc.Endpoint
		data["http_method"] = rc.HTTPMethod
		requestID = rc.RequestID
	}

	c.enqueue(c.buildEvent("error", data, requestID, nil))
}

// capturePerformance records a performance event for a request. Mirrors
// Client#capture_performance. span_count = #sql + 1 when a request context is
// present.
func (c *Client) capturePerformance(rc *RequestContext, statusCode int, ip string, headers map[string]any, params map[string]any) {
	defer func() { _ = recover() }()
	if c.disabled() || !c.sample() || rc == nil {
		return
	}

	data := map[string]any{
		"endpoint":    rc.Endpoint,
		"http_method": rc.HTTPMethod,
		"duration_ms": rc.ElapsedMs(),
		"status_code": statusCode,
		"span_count":  rc.sqlCount() + 1,
	}
	if ip != "" {
		data["ip"] = ip
	}
	if headers != nil {
		data["request_headers"] = headers
	}
	if params != nil {
		data["request_params"] = params
	}

	c.enqueue(c.buildEvent("performance", data, rc.RequestID, nil))
}

// flushRequestScopeEvents flushes the SQL events collected during a request,
// applying N+1 detection. Mirrors Client#flush_request_scope_events.
func (c *Client) flushRequestScopeEvents(rc *RequestContext) {
	defer func() { _ = recover() }()
	if c.disabled() || rc == nil {
		return
	}
	for _, e := range rc.drainSQLForFlush(c.n1Threshold) {
		c.enqueue(e)
	}
}

// errorClass derives a stable class name for an error value.
func errorClass(err error) string {
	t := reflect.TypeOf(err)
	if t == nil {
		return "error"
	}
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.PkgPath() != "" && t.Name() != "" {
		return t.PkgPath() + "." + t.Name()
	}
	if t.Name() != "" {
		return t.Name()
	}
	return t.String()
}
