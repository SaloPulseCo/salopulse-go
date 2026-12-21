package salopulse

import "sync"

const DefaultMaxBufferSize = 10000

type Buffer struct {
	mu      sync.Mutex
	events  []*Event
	maxSize int
	dropped int
}

func NewBuffer(maxSize int) *Buffer {
	if maxSize <= 0 {
		maxSize = DefaultMaxBufferSize
	}
	return &Buffer{maxSize: maxSize}
}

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

func (b *Buffer) Drain(max int) []*Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.events) == 0 || max <= 0 {
		return nil
	}
	if max > len(b.events) {
		max = len(b.events)
	}
	out := make([]*Event, max)
	copy(out, b.events[:max])
	rest := b.events[max:]
	if len(rest) == 0 {
		// Let the backing array go instead of growing it forever.
		b.events = nil
	} else {
		b.events = rest
	}
	return out
}

func (b *Buffer) Size() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.events)
}

func (b *Buffer) Empty() bool {
	return b.Size() == 0
}

func (b *Buffer) DroppedCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped
}

// TakeDropped returns how many events were dropped since the last call and
// starts counting again, so each loss is reported exactly once.
func (b *Buffer) TakeDropped() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.dropped
	b.dropped = 0
	return n
}
