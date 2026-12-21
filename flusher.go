package salopulse

import (
	"context"
	"strconv"
	"sync"
	"time"
)

const (
	defaultFlushInterval  = 5 * time.Second
	defaultFlushBatchSize = 100
	// The API refuses requests carrying more events than this.
	maxFlushBatchSize = 1000

	lossReportInterval = time.Minute
	// How long shutdown waits for the background goroutine to notice that
	// its request was cancelled.
	abortGrace = time.Second
)

// Flusher drains the buffer in the background and sends it batch by batch.
type Flusher struct {
	buffer    *Buffer
	transport *Transport
	interval  time.Duration
	batchSize int
	logger    Logger

	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	// ctx is cancelled when shutdown runs out of time, which aborts the
	// request the background goroutine may still be waiting on.
	ctx    context.Context
	cancel context.CancelFunc

	// sendMu allows one batch in flight at a time.
	sendMu sync.Mutex

	mu             sync.Mutex
	started        bool
	live           bool
	pending        []*Event
	pausedUntil    time.Time
	lastStatus     SendStatus
	lostSend       int
	lostSerialize  int
	lastLossReport time.Time
}

func NewFlusher(buffer *Buffer, transport *Transport, interval time.Duration, batchSize int, logger Logger) *Flusher {
	if interval <= 0 {
		interval = defaultFlushInterval
	}
	if batchSize <= 0 {
		batchSize = defaultFlushBatchSize
	}
	if batchSize > maxFlushBatchSize {
		batchSize = maxFlushBatchSize
	}
	if logger == nil {
		logger = defaultLogger()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Flusher{
		buffer:         buffer,
		transport:      transport,
		interval:       interval,
		batchSize:      batchSize,
		logger:         logger,
		stop:           make(chan struct{}),
		done:           make(chan struct{}),
		ctx:            ctx,
		cancel:         cancel,
		lastLossReport: time.Now(),
	}
}

func (f *Flusher) Start() {
	f.mu.Lock()
	if f.started {
		f.mu.Unlock()
		return
	}
	f.started = true
	f.live = true
	f.mu.Unlock()

	go f.loop()
}

func (f *Flusher) loop() {
	defer close(f.done)
	for {
		select {
		case <-f.stop:
			return
		default:
		}

		// A full batch that went through means more is probably waiting:
		// keep going instead of sleeping, otherwise a busy application
		// produces events faster than they leave.
		if f.safeFlushOnce() {
			continue
		}

		timer := time.NewTimer(f.interval)
		select {
		case <-f.stop:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (f *Flusher) safeFlushOnce() (moreWaiting bool) {
	defer func() {
		if r := recover(); r != nil {
			f.logger.Error("[Salopulse] flusher recovered from panic")
			moreWaiting = false
		}
	}()
	f.sendMu.Lock()
	sent := f.sendLocked(f.ctx, false)
	f.reportLosses(false)
	return sent >= f.batchSize && f.status() == SendOK
}

// FlushOnce sends one batch. It returns how many events left the buffer for
// good (delivered or given up on); 0 when nothing was sent.
func (f *Flusher) FlushOnce() int {
	f.sendMu.Lock()
	return f.sendLocked(f.ctx, false)
}

// sendLocked sends one batch and releases sendMu, which the caller holds,
// even when sending panics.
func (f *Flusher) sendLocked(ctx context.Context, force bool) int {
	defer f.sendMu.Unlock()
	return f.sendNext(ctx, force)
}

// FlushAll sends what is waiting, for at most timeout.
func (f *Flusher) FlushAll(timeout time.Duration) int {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return f.flushAll(ctx)
}

func (f *Flusher) flushAll(ctx context.Context) int {
	total := 0
	for ctx.Err() == nil {
		// The background goroutine may be in the middle of a request. Its
		// batch counts as waiting too, so wait for it — but keep checking
		// the deadline: waiting for the lock without a limit would let a
		// slow request decide how long shutdown takes.
		if !f.sendMu.TryLock() {
			sleepContext(ctx, 10*time.Millisecond)
			continue
		}
		if !f.waiting() {
			f.sendMu.Unlock()
			break
		}
		total += f.sendLocked(ctx, true)

		// Still rate limited: asking again in a tight loop helps nobody.
		if f.status() == SendRateLimited {
			break
		}
	}
	return total
}

// Stop ends the background goroutine and sends what is waiting. It returns
// after at most roughly timeout, even when the server does not answer.
func (f *Flusher) Stop(timeout time.Duration) int {
	total := 0
	f.stopOnce.Do(func() {
		close(f.stop)

		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		total = f.flushAll(ctx)

		f.mu.Lock()
		started := f.started
		f.live = false
		f.mu.Unlock()

		if started {
			select {
			case <-f.done:
			case <-ctx.Done():
				// Out of time: abort the request in flight rather than hold
				// up the shutdown any longer.
				f.cancel()
				select {
				case <-f.done:
				case <-time.After(abortGrace):
				}
			}
		}
		f.cancel()

		f.abandonWaiting()
		f.reportLosses(true)
		f.transport.closeIdle()
	})
	return total
}

func (f *Flusher) Alive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.live
}

func (f *Flusher) paused() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.pausedUntil.IsZero() && time.Now().Before(f.pausedUntil)
}

func (f *Flusher) status() SendStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastStatus
}

func (f *Flusher) waiting() bool {
	f.mu.Lock()
	pending := len(f.pending) > 0
	f.mu.Unlock()
	return pending || !f.buffer.Empty()
}

// sendNext must be called with sendMu held.
func (f *Flusher) sendNext(ctx context.Context, force bool) int {
	if !force && f.paused() {
		return 0
	}

	f.mu.Lock()
	events := f.pending
	f.pending = nil
	f.mu.Unlock()
	if len(events) == 0 {
		events = f.buffer.Drain(f.batchSize)
	}
	if len(events) == 0 {
		return 0
	}

	delivered := false
	defer func() {
		// The events are already out of the buffer; count them before a
		// panic travels on, or they would vanish without a trace.
		if !delivered {
			f.mu.Lock()
			f.lastStatus = SendFailed
			f.lostSend += len(events)
			f.mu.Unlock()
		}
	}()
	result := f.transport.Send(ctx, events)
	delivered = true

	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastStatus = result.Status

	if result.Status == SendRateLimited {
		// Keep the batch and wait as long as the server asked.
		wait := result.RetryAfter
		if wait <= 0 {
			wait = defaultRetryAfter
		}
		f.pending = events
		f.pausedUntil = time.Now().Add(wait)
		return 0
	}

	f.pausedUntil = time.Time{}
	f.lostSerialize += result.Skipped
	if result.Status != SendOK {
		f.lostSend += len(events) - result.Skipped
	}
	return len(events)
}

// abandonWaiting counts whatever could not be sent before shutdown as lost.
func (f *Flusher) abandonWaiting() {
	left := 0
	for {
		batch := f.buffer.Drain(maxFlushBatchSize)
		if len(batch) == 0 {
			break
		}
		left += len(batch)
	}
	f.mu.Lock()
	f.lostSend += len(f.pending) + left
	f.pending = nil
	f.mu.Unlock()
}

// Losing data silently is the worst failure for a monitoring tool, so every
// loss is said out loud — at most once a minute to keep logs quiet.
func (f *Flusher) reportLosses(force bool) {
	defer func() { _ = recover() }()

	f.mu.Lock()
	now := time.Now()
	if !force && now.Sub(f.lastLossReport) < lossReportInterval {
		f.mu.Unlock()
		return
	}
	f.lastLossReport = now
	failed, unserializable := f.lostSend, f.lostSerialize
	f.lostSend, f.lostSerialize = 0, 0
	f.mu.Unlock()

	dropped := f.buffer.TakeDropped()
	if dropped == 0 && failed == 0 && unserializable == 0 {
		return
	}
	f.logger.Warn("[Salopulse] events lost: " + strconv.Itoa(dropped) + " dropped because the buffer was full, " +
		strconv.Itoa(failed) + " could not be delivered, " + strconv.Itoa(unserializable) + " could not be serialized")
}
