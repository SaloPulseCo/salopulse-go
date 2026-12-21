package salopulse

import (
	"fmt"
	"sync"
)

// guard is the SDK's safety net: the SDK must never break the application
// it observes. Every piece of SDK code that runs inside the host's request
// or query path recovers through here, so an SDK bug costs a telemetry event
// instead of a customer request.
type guard struct {
	mu       sync.Mutex
	reported map[string]bool
	logger   Logger
}

func newGuard(logger Logger) *guard {
	return &guard{reported: map[string]bool{}, logger: logger}
}

// recoverAs must be deferred directly: defer g.recoverAs("label").
func (g *guard) recoverAs(label string) {
	if r := recover(); r != nil {
		g.report(label, r)
	}
}

// run calls fn and swallows a panic. It reports whether fn completed.
func (g *guard) run(label string, fn func()) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			g.report(label, r)
			ok = false
		}
	}()
	fn()
	return true
}

// report logs the first failure per label. A failing hook usually fails on
// every request, and repeating the line would flood the host's log.
func (g *guard) report(label string, cause any) {
	defer func() { _ = recover() }() // the host's logger may panic too

	g.mu.Lock()
	first := !g.reported[label]
	g.reported[label] = true
	g.mu.Unlock()
	if !first || g.logger == nil {
		return
	}
	g.logger.Warn(fmt.Sprintf("[Salopulse] %s failed: %v (further %s failures will not be logged)", label, cause, label))
}
