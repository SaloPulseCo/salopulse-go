package salopulse

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"time"
)

// ctxKey is the unexported type for the context value key, preventing
// collisions with keys defined in other packages.
type ctxKey struct{}

var requestContextKey = ctxKey{}

// sqlEvent pairs a captured SQL event with its fingerprint so N+1 detection can
// flag events at request end (mirrors Ruby's [event, fingerprint] tuples).
type sqlEvent struct {
	event       *Event
	fingerprint string
}

// RequestContext holds per-request state collected during a request lifecycle.
// It mirrors Salopulse::RequestContext but is carried explicitly via
// context.Context (idiomatic Go) rather than thread-locals.
type RequestContext struct {
	mu                sync.Mutex
	RequestID         string
	Endpoint          string
	HTTPMethod        string
	startedAt         time.Time
	user              map[string]any
	sqlEvents         []sqlEvent
	fingerprintCounts map[string]int
}

// NewRequestContext starts a new request context with a generated request_id.
func NewRequestContext(endpoint, httpMethod string) *RequestContext {
	return &RequestContext{
		RequestID:         newUUID(),
		Endpoint:          endpoint,
		HTTPMethod:        httpMethod,
		startedAt:         time.Now(),
		fingerprintCounts: map[string]int{},
	}
}

// WithRequestContext returns a child context carrying rc.
func WithRequestContext(parent context.Context, rc *RequestContext) context.Context {
	return context.WithValue(parent, requestContextKey, rc)
}

// RequestContextFrom extracts the request context from ctx, or nil if absent.
func RequestContextFrom(ctx context.Context) *RequestContext {
	if ctx == nil {
		return nil
	}
	rc, _ := ctx.Value(requestContextKey).(*RequestContext)
	return rc
}

// SetUser attaches user attributes to the request context.
func (rc *RequestContext) SetUser(attrs map[string]any) {
	if rc == nil {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.user = attrs
}

// User returns the attached user attributes (may be nil).
func (rc *RequestContext) User() map[string]any {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.user
}

// recordSQLEvent stores a captured SQL event, assigns a 1-based sequence, and
// increments the fingerprint count. Mirrors RequestContext.record_sql_event.
func (rc *RequestContext) recordSQLEvent(e *Event, fingerprint string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	e.Data["sequence"] = len(rc.sqlEvents) + 1
	rc.sqlEvents = append(rc.sqlEvents, sqlEvent{event: e, fingerprint: fingerprint})
	rc.fingerprintCounts[fingerprint]++
}

// sqlCount returns the number of SQL events captured (used for span_count).
func (rc *RequestContext) sqlCount() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.sqlEvents)
}

// ElapsedMs returns milliseconds elapsed since the request started.
func (rc *RequestContext) ElapsedMs() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return int(time.Since(rc.startedAt).Milliseconds())
}

// drainSQLForFlush returns the captured SQL events with n1_detected set on any
// whose fingerprint count reached the threshold. Mirrors
// Client#flush_request_scope_events. It clears the stored events.
func (rc *RequestContext) drainSQLForFlush(threshold int) []*Event {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	out := make([]*Event, 0, len(rc.sqlEvents))
	for _, se := range rc.sqlEvents {
		if rc.fingerprintCounts[se.fingerprint] >= threshold {
			se.event.Data["n1_detected"] = true
		}
		out = append(out, se.event)
	}
	rc.sqlEvents = nil
	return out
}

// newUUID returns a random RFC 4122 version 4 UUID string using crypto/rand,
// avoiding any third-party dependency.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Extremely unlikely; fall back to a timestamp-derived value.
		return fmt.Sprintf("%016x-fallback", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
