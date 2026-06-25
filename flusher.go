package salopulse

import (
	"sync"
	"time"
)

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

func (f *Flusher) FlushOnce() int {
	events := f.buffer.Drain(f.batchSize)
	if len(events) == 0 {
		return 0
	}
	f.transport.SendBatch(events)
	return len(events)
}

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

func (f *Flusher) Alive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.live
}
