package salopulse

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
)

// CaptureSQL records one executed query. Pass the request's context so the
// query is tied to the request and counted for N+1 detection.
// rowsReturned < 0 means unknown.
func (c *Client) CaptureSQL(ctx context.Context, query string, durationMs, rowsReturned int) {
	c.captureSQL(ctx, query, durationMs, rowsReturned, "")
}

func (c *Client) captureSQL(ctx context.Context, query string, durationMs, rowsReturned int, dialect string) {
	rt := c.rt.Load()
	if rt == nil {
		return
	}
	defer rt.guard.recoverAs("capture_sql")

	rc := RequestContextFrom(ctx)
	if !rt.sampled(rc) {
		return
	}

	fingerprint := Fingerprint(query)
	// Past the per-request cap the query is only counted, not stored.
	if rc != nil && rc.countSQLIfFull(fingerprint) {
		return
	}

	if dialect == "" {
		dialect = defaultDialect()
	}

	data := map[string]any{
		"query":       rt.sqlText(query, dialect),
		"duration_ms": durationMs,
		"n1_detected": false,
	}
	if rowsReturned >= 0 {
		data["rows_returned"] = rowsReturned
	}
	if rc != nil {
		data["endpoint"] = rc.endpoint()
		data["http_method"] = rc.method()
	}

	e := rt.buildEvent("sql", data, rc, map[string]any{"database_dialect": dialect})

	// A query that finishes after its request ended (a background goroutine
	// still holding the request's context) is sent on its own.
	if rc != nil && rc.recordSQLEvent(e, fingerprint) {
		return
	}
	rt.enqueue(e)
}

// sqlText strips literal values before the query leaves the host
// application, unless the user explicitly opted out.
func (rt *runtimeState) sqlText(query, dialect string) string {
	// Obfuscate first, cut second: cutting a raw statement could split a
	// string literal and leave half of it looking like SQL.
	if !rt.cfg.DisableSQLObfuscation {
		query = obfuscateSQL(query, dialect)
	}
	return cleanText(query, maxTextBytes)
}

// CaptureException reports an error. A nil error and errors listed in
// Config.IgnoredErrors* are skipped.
func (c *Client) CaptureException(ctx context.Context, err error) {
	if rt := c.rt.Load(); rt != nil {
		rt.captureException(ctx, err, nil)
	}
}

func (rt *runtimeState) captureException(ctx context.Context, err error, environmentData map[string]any) {
	if err == nil {
		return
	}
	defer rt.guard.recoverAs("capture_exception")

	if rt.ignoredError(err) {
		return
	}
	rc := RequestContextFrom(ctx)
	if !rt.sampled(rc) {
		return
	}

	frames := rt.frames.capture()

	data := map[string]any{
		"error_class":  errorClass(err),
		"message":      cleanText(errorMessage(err), maxTextBytes),
		"stack_trace":  cleanText(stackTrace(frames), maxTextBytes),
		"stack_frames": frames,
	}
	if rc != nil {
		data["endpoint"] = rc.endpoint()
		data["http_method"] = rc.method()
		if user := rc.User(); user != nil {
			data["user_context"] = rt.keys.scrub(user)
		}
	}
	if environmentData != nil {
		data["environment_data"] = environmentData
	}

	rt.enqueue(rt.buildEvent("error", data, rc, nil))
}

func (c *Client) CaptureMessage(ctx context.Context, message, level string) {
	rt := c.rt.Load()
	if rt == nil {
		return
	}
	defer rt.guard.recoverAs("capture_message")

	rc := RequestContextFrom(ctx)
	if !rt.sampled(rc) {
		return
	}
	if level == "" {
		level = "info"
	}

	data := map[string]any{
		"error_class": "Salopulse::Message",
		"message":     cleanText(message, maxTextBytes),
		"stack_trace": "",
		"level":       level,
	}
	if rc != nil {
		data["endpoint"] = rc.endpoint()
		data["http_method"] = rc.method()
	}

	rt.enqueue(rt.buildEvent("error", data, rc, nil))
}

func (rt *runtimeState) capturePerformance(rc *RequestContext, statusCode int, ip string, headers map[string]any) {
	if rc == nil || !rt.sampled(rc) {
		return
	}

	data := map[string]any{
		"endpoint":    rc.endpoint(),
		"http_method": rc.method(),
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

	rt.enqueue(rt.buildEvent("performance", data, rc, nil))
}

// flushRequestScopeEvents sends the SQL events the request collected.
func (rt *runtimeState) flushRequestScopeEvents(rc *RequestContext) {
	if rc == nil {
		return
	}
	for _, e := range rc.finishSQL(rt.n1Threshold) {
		rt.enqueue(e)
	}
}

// ignoredError reports whether the error must not be reported.
func (rt *runtimeState) ignoredError(err error) bool {
	// A handler that aborts its response on purpose is not a fault.
	if errors.Is(err, http.ErrAbortHandler) {
		return true
	}
	for _, target := range rt.cfg.IgnoredErrors {
		if target != nil && errors.Is(err, target) {
			return true
		}
	}
	if len(rt.cfg.IgnoredErrorClasses) > 0 {
		for _, name := range errorChainTypes(err) {
			for _, ignored := range rt.cfg.IgnoredErrorClasses {
				if name == ignored {
					return true
				}
			}
		}
	}
	if len(rt.cfg.IgnoredErrorPatterns) > 0 {
		class := errorClass(err)
		for _, pattern := range rt.cfg.IgnoredErrorPatterns {
			if pattern != nil && pattern.MatchString(class) {
				return true
			}
		}
	}
	return false
}

func errorMessage(err error) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprintf("<error message unavailable: %v>", r)
		}
	}()
	return err.Error()
}

// Types that only carry another error. Their names say nothing about what
// went wrong, so the first error inside them names the class instead.
var wrapperErrorTypes = map[string]struct{}{
	"fmt.wrapError":    {},
	"fmt.wrapErrors":   {},
	"errors.joinError": {},
}

// errorClass names the kind of error: the type of the error itself, or of
// the first error it wraps when it is a plain wrapper (fmt.Errorf("%w")).
func errorClass(err error) string {
	current := err
	for depth := 0; depth < 32 && current != nil; depth++ {
		name := errorTypeName(current)
		if _, wrapper := wrapperErrorTypes[name]; !wrapper {
			return name
		}
		next := unwrapFirst(current)
		if next == nil {
			return name
		}
		current = next
	}
	return errorTypeName(err)
}

// errorChainTypes lists the type names of the error and everything it wraps.
func errorChainTypes(err error) []string {
	var names []string
	var walk func(error, int)
	walk = func(e error, depth int) {
		if e == nil || depth > 32 || len(names) > 64 {
			return
		}
		names = append(names, errorTypeName(e))
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			walk(u.Unwrap(), depth+1)
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				walk(inner, depth+1)
			}
		}
	}
	walk(err, 0)
	return names
}

func unwrapFirst(err error) error {
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return u.Unwrap()
	case interface{ Unwrap() []error }:
		for _, inner := range u.Unwrap() {
			if inner != nil {
				return inner
			}
		}
	}
	return nil
}

func errorTypeName(err error) string {
	if _, ok := err.(*panicError); ok {
		return "panic"
	}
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
