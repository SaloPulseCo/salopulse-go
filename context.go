package salopulse

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"time"
)

type ctxKey struct{}

var requestContextKey = ctxKey{}

type sqlEvent struct {
	event       *Event
	fingerprint string
}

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

func NewRequestContext(endpoint, httpMethod string) *RequestContext {
	return &RequestContext{
		RequestID:         newUUID(),
		Endpoint:          endpoint,
		HTTPMethod:        httpMethod,
		startedAt:         time.Now(),
		fingerprintCounts: map[string]int{},
	}
}

func WithRequestContext(parent context.Context, rc *RequestContext) context.Context {
	return context.WithValue(parent, requestContextKey, rc)
}

func RequestContextFrom(ctx context.Context) *RequestContext {
	if ctx == nil {
		return nil
	}
	rc, _ := ctx.Value(requestContextKey).(*RequestContext)
	return rc
}

func (rc *RequestContext) SetUser(attrs map[string]any) {
	if rc == nil {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.user = attrs
}

func (rc *RequestContext) User() map[string]any {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.user
}

func (rc *RequestContext) recordSQLEvent(e *Event, fingerprint string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	e.Data["sequence"] = len(rc.sqlEvents) + 1
	rc.sqlEvents = append(rc.sqlEvents, sqlEvent{event: e, fingerprint: fingerprint})
	rc.fingerprintCounts[fingerprint]++
}

func (rc *RequestContext) sqlCount() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.sqlEvents)
}

func (rc *RequestContext) ElapsedMs() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return int(time.Since(rc.startedAt).Milliseconds())
}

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

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%016x-fallback", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
