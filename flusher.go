package salopulse

import (
	"sync"
	"time"
)

// Flusher periodically drains the buffer and sends batches via the transport on
// a background goroutine, mirroring the Ruby SDK's Salopulse::Flusher. It can
// be stopped, which flushes remaining events first.
type Flusher struct {
	buffer    *Buffer
	transport *Transport
	interval  time.Duration
	batchSize int
	logger    Logger

	stop chan struct{}
	done chan struct{}
	once sync.Once
	mu   sync.Mutex
	live bool
}

// NewFlusher constructs a Flusher. A non-positive interval defaults to 5s and a
// non-positive batchSize defaults to 100.
func NewFlusher(buffer *Buffer, transport *Transport, interval time.Duration, batchSize int, logger Logger) *Flusher {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	if batchSize <= 0 {
		batchSize = 100
	}
	return &Flusher{
		buffer:    buffer,
		transport: transport,
		interval:  interval,
		batchSize: batchSize,
		logger:    logger,
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
}

// Start launches the background flush loop.
func (f *Flusher) Start() {
	f.mu.Lock()
	if f.live {
		f.mu.Unlock()
		return
	}
	f.live = true
	f.mu.Unlock()

	go f.loop()
}

func (f *Flusher) loop() {
	defer close(f.done)
	ticker := time.NewTicker(f.interval)
	defer ticker.Stop()
	for {
		select {
		case <-f.stop:
			return
		case <-ticker.C:
			f.safeFlushOnce()
		}
	}
}

func (f *Flusher) safeFlushOnce() {
	defer func() {
		if r := recover(); r != nil {
			f.logger.Error("[Salopulse] flusher recovered from panic")
		}
	}()
	f.FlushOnce()
}

// FlushOnce drains one batch and sends it. Returns the number of events sent.
func (f *Flusher) FlushOnce() int {
	events := f.buffer.Drain(f.batchSize)
	if len(events) == 0 {
		return 0
	}
	f.transport.SendBatch(events)
	return len(events)
}

// FlushAll drains and sends everything currently buffered, up to a deadline.
func (f *Flusher) FlushAll(timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	total := 0
	for !f.buffer.Empty() && time.Now().Before(deadline) {
		n := f.FlushOnce()
		if n == 0 {
			break
		}
		total += n
	}
	return total
}

// Stop signals the loop to exit, flushing remaining events first. It is safe to
// call multiple times.
func (f *Flusher) Stop(timeout time.Duration) int {
	total := 0
	f.once.Do(func() {
		close(f.stop)
		select {
		case <-f.done:
		case <-time.After(timeout):
		}
		total = f.FlushAll(timeout)
		f.mu.Lock()
		f.live = false
		f.mu.Unlock()
	})
	return total
}

// Alive reports whether the flush loop is running.
func (f *Flusher) Alive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.live
}
