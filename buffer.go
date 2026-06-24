package salopulse

import "sync"

// DefaultMaxBufferSize is the default bounded capacity of the event buffer.
const DefaultMaxBufferSize = 10000

// Buffer is a bounded FIFO queue of events with drop accounting, mirroring the
// Ruby SDK's Salopulse::Buffer. It is safe for concurrent use.
type Buffer struct {
	mu      sync.Mutex
	events  []*Event
	maxSize int
	dropped int
}

// NewBuffer creates a buffer bounded to maxSize events. A non-positive maxSize
// falls back to DefaultMaxBufferSize.
func NewBuffer(maxSize int) *Buffer {
	if maxSize <= 0 {
		maxSize = DefaultMaxBufferSize
	}
	return &Buffer{maxSize: maxSize}
}

// Push appends an event. It returns false (and increments the dropped counter)
// when the buffer is full.
func (b *Buffer) Push(e *Event) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.events) >= b.maxSize {
		b.dropped++
		return false
	}
	b.events = append(b.events, e)
	return true
}

// Drain removes and returns up to max events in FIFO order.
func (b *Buffer) Drain(max int) []*Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.events) == 0 {
		return nil
	}
	if max > len(b.events) {
		max = len(b.events)
	}
	out := make([]*Event, max)
	copy(out, b.events[:max])
	b.events = b.events[max:]
	return out
}

// Size returns the number of buffered events.
func (b *Buffer) Size() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.events)
}

// Empty reports whether the buffer holds no events.
func (b *Buffer) Empty() bool {
	return b.Size() == 0
}

// DroppedCount returns how many events were dropped due to the bound.
func (b *Buffer) DroppedCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped
}
