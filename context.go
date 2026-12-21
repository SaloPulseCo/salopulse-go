package salopulse

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// A single request that runs tens of thousands of queries must not hold all
// of them in memory until it ends. Past this many the queries are still
// counted (so N+1 detection keeps working) but no longer stored.
const maxSQLEvents = 1000

type ctxKey struct{}

var requestContextKey = ctxKey{}

type sqlEvent struct {
	event       *Event
	fingerprint string
}

// RequestContext ties the events of one request (or one job) together.
// Middleware creates it; code that runs outside net/http can create its own
// with NewRequestContext and WithRequestContext.
type RequestContext struct {
	mu sync.Mutex
	// RequestID, Endpoint and HTTPMethod identify the request. Change the
	// endpoint through SetEndpoint once the context is in use.
	RequestID  string
	Endpoint   string
	HTTPMethod string
	// Source says what kind of work this is: "http" for requests. Set it
	// (and ParentRequestID) before the context is used, for example to
	// "job" for background work started by a request.
	Source          string
	ParentRequestID string

	startedAt         time.Time
	user              map[string]any
	tags              map[string]any
	sqlEvents         []sqlEvent
	sqlTotal          int
	fingerprintCounts map[string]int
	sampleDecided     bool
	sampleKept        bool
	closed            bool
	endpointFixed     bool
	request           *http.Request
}

func NewRequestContext(endpoint, httpMethod string) *RequestContext {
	return &RequestContext{
		RequestID:         newUUID(),
		Endpoint:          cleanText(endpoint, maxEndpointBytes),
		HTTPMethod:        httpMethod,
		Source:            "http",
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
	if rc == nil {
		return nil
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.user
}

// SetTag attaches a key/value pair to every event of this request that is
// built afterwards.
func (rc *RequestContext) SetTag(key string, value any) {
	if rc == nil || key == "" {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.tags == nil {
		rc.tags = map[string]any{}
	}
	rc.tags[key] = value
}

// SetEndpoint names the endpoint explicitly, for example with the route
// template of a third-party router ("/orders/:id"). It wins over what the
// middleware works out on its own.
func (rc *RequestContext) SetEndpoint(endpoint string) {
	if rc == nil || endpoint == "" {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.Endpoint = cleanText(endpoint, maxEndpointBytes)
	rc.endpointFixed = true
}

// endpoint returns the best name known right now: an explicit one, else the
// route pattern the router matched, else the raw path.
func (rc *RequestContext) endpoint() string {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.endpointLocked()
}

func (rc *RequestContext) endpointLocked() string {
	if !rc.endpointFixed && rc.request != nil {
		if pattern := routePattern(rc.request); pattern != "" {
			return cleanText(pattern, maxEndpointBytes)
		}
	}
	return rc.Endpoint
}

// settleEndpoint fixes the endpoint once the response status is known.
func (rc *RequestContext) settleEndpoint(status int) string {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if !rc.endpointFixed {
		if rc.request != nil {
			pattern := routePattern(rc.request)
			// A catch-all pattern ("/", "/static/") that ends in a 404
			// matched nothing real. Keep the raw path there: the API's
			// scanner detection reads it.
			catchAllMiss := status == http.StatusNotFound && len(pattern) > 0 && pattern[len(pattern)-1] == '/'
			if pattern != "" && !catchAllMiss {
				rc.Endpoint = cleanText(pattern, maxEndpointBytes)
			}
		}
		rc.endpointFixed = true
	}
	return rc.Endpoint
}

func (rc *RequestContext) method() string {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.HTTPMethod
}

func (rc *RequestContext) envelopeFields() (id, parent, source string, tags map[string]any) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if len(rc.tags) > 0 {
		tags = make(map[string]any, len(rc.tags))
		for k, v := range rc.tags {
			tags[k] = v
		}
	}
	return rc.RequestID, rc.ParentRequestID, rc.Source, tags
}

func (rc *RequestContext) sampleOnce(roll func() bool) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if !rc.sampleDecided {
		rc.sampleKept = roll()
		rc.sampleDecided = true
	}
	return rc.sampleKept
}

// countSQLIfFull counts a query without keeping it once the per-request cap
// is reached. It reports whether the query was handled that way.
func (rc *RequestContext) countSQLIfFull(fingerprint string) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.closed || len(rc.sqlEvents) < maxSQLEvents {
		return false
	}
	rc.sqlTotal++
	rc.fingerprintCounts[fingerprint]++
	return true
}

// recordSQLEvent keeps the event until the request ends. It returns false
// when the request has already finished; the caller then sends the event on
// its own instead of losing it.
func (rc *RequestContext) recordSQLEvent(e *Event, fingerprint string) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.closed {
		return false
	}
	rc.sqlTotal++
	rc.fingerprintCounts[fingerprint]++
	if len(rc.sqlEvents) >= maxSQLEvents {
		return true
	}
	e.Data["sequence"] = rc.sqlTotal
	rc.sqlEvents = append(rc.sqlEvents, sqlEvent{event: e, fingerprint: fingerprint})
	return true
}

func (rc *RequestContext) sqlCount() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.sqlTotal
}

func (rc *RequestContext) ElapsedMs() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return int(time.Since(rc.startedAt).Round(time.Millisecond) / time.Millisecond)
}

// finishSQL closes the context and returns the stored SQL events, flagged
// for N+1 and named after the endpoint as it is known now. The route is only
// certain once the router has run, which is after most queries were captured.
func (rc *RequestContext) finishSQL(threshold int) []*Event {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	endpoint := rc.endpointLocked()
	out := make([]*Event, 0, len(rc.sqlEvents))
	for _, se := range rc.sqlEvents {
		if rc.fingerprintCounts[se.fingerprint] >= threshold {
			se.event.Data["n1_detected"] = true
		}
		if endpoint != "" {
			se.event.Data["endpoint"] = endpoint
		}
		out = append(out, se.event)
	}
	rc.sqlEvents = nil
	rc.closed = true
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
