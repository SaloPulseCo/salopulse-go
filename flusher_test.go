package salopulse

import (
	"math"
	"net/http"
	"runtime"
	"testing"
	"time"
)

func newTestFlusher(ingest *fakeIngest, interval time.Duration, batchSize, bufferSize int) (*Flusher, *Buffer, *memLogger) {
	logger := &memLogger{}
	buffer := NewBuffer(bufferSize)
	tr := testTransport(ingest)
	tr.logger = logger
	return NewFlusher(buffer, tr, interval, batchSize, logger), buffer, logger
}

// The old flusher sent one batch per interval: 100 events every 5 seconds.
func TestFlusherKeepsSendingWhileFullBatchesWait(t *testing.T) {
	ingest := &fakeIngest{}
	f, buffer, _ := newTestFlusher(ingest, time.Hour, 100, 10000)
	for _, e := range testEvents(350) {
		buffer.Push(e)
	}
	f.Start()
	defer f.Stop(time.Second)

	// With a one-hour interval only "keep going" can deliver more than the
	// first batch.
	waitFor(t, "all batches", func() bool { return len(ingest.accepted()) == 350 })
	ingest.mu.Lock()
	batches := append([]int(nil), ingest.batches...)
	ingest.mu.Unlock()
	want := []int{100, 100, 100, 50}
	if len(batches) != len(want) {
		t.Fatalf("batches = %v, want %v", batches, want)
	}
	for i := range want {
		if batches[i] != want[i] {
			t.Fatalf("batches = %v, want %v", batches, want)
		}
	}
}

func TestFlusherKeepsBatchWhenRateLimited(t *testing.T) {
	limited := true
	ingest := &fakeIngest{}
	ingest.respond = func(int) fakeResponse {
		if limited {
			h := http.Header{}
			h.Set("Retry-After", "120")
			return fakeResponse{code: 429, header: h}
		}
		return fakeResponse{code: 202}
	}
	f, buffer, logger := newTestFlusher(ingest, time.Hour, 100, 10000)
	for _, e := range testEvents(10) {
		buffer.Push(e)
	}

	if sent := f.FlushOnce(); sent != 0 {
		t.Fatalf("FlushOnce = %d, want 0 while rate limited", sent)
	}
	if got := ingest.requestCount(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if !f.paused() {
		t.Fatal("flusher should pause after a 429")
	}

	// Paused: nothing is sent, nothing is lost.
	if sent := f.FlushOnce(); sent != 0 || ingest.requestCount() != 1 {
		t.Fatalf("paused flusher sent again: sent=%d requests=%d", sent, ingest.requestCount())
	}

	// The pause is over and the server accepts again: the same batch goes out.
	limited = false
	f.mu.Lock()
	f.pausedUntil = time.Now().Add(-time.Second)
	f.mu.Unlock()
	if sent := f.FlushOnce(); sent != 10 {
		t.Fatalf("FlushOnce after the pause = %d, want 10", sent)
	}
	if got := len(ingest.accepted()); got != 10 {
		t.Errorf("events delivered = %d, want 10", got)
	}

	f.Stop(time.Second)
	if n := logger.count("events lost"); n != 0 {
		t.Errorf("nothing was lost, but a loss was logged:\n%s", logger.all())
	}
}

func TestFlusherLogsLossesOnceAtShutdown(t *testing.T) {
	ingest := &fakeIngest{respond: func(int) fakeResponse { return fakeResponse{code: 400} }}
	f, buffer, logger := newTestFlusher(ingest, time.Hour, 100, 5)

	events := testEvents(8)
	events[0].Data["bad"] = math.Inf(1)
	for _, e := range events {
		buffer.Push(e) // three do not fit
	}
	if sent := f.FlushOnce(); sent != 5 {
		t.Fatalf("FlushOnce = %d, want 5", sent)
	}
	if n := logger.count("events lost"); n != 0 {
		t.Fatalf("loss logged before the minute was up:\n%s", logger.all())
	}

	f.Stop(time.Second)
	want := "events lost: 3 dropped because the buffer was full, 4 could not be delivered, 1 could not be serialized"
	if logger.count(want) != 1 {
		t.Errorf("want one line %q, got:\n%s", want, logger.all())
	}
}

func TestFlusherReportsLossesAtMostOnceAMinute(t *testing.T) {
	ingest := &fakeIngest{respond: func(int) fakeResponse { return fakeResponse{code: 400} }}
	f, buffer, logger := newTestFlusher(ingest, time.Hour, 100, 10)
	defer f.Stop(time.Second)

	for round := 0; round < 3; round++ {
		buffer.Push(testEvents(1)[0])
		f.FlushOnce()
		f.reportLosses(false)
	}
	if n := logger.count("events lost"); n != 0 {
		t.Fatalf("losses logged %d times inside the first minute", n)
	}

	f.mu.Lock()
	f.lastLossReport = time.Now().Add(-2 * lossReportInterval)
	f.mu.Unlock()
	f.reportLosses(false)
	f.reportLosses(false)
	if n := logger.count("3 could not be delivered"); n != 1 {
		t.Errorf("want exactly one report for the three losses, got:\n%s", logger.all())
	}
}

// Close used to take 46 seconds against a server that accepts the connection
// and never answers.
func TestFlusherStopIsBoundedWhenServerHangs(t *testing.T) {
	ingest := &fakeIngest{hang: true}
	f, buffer, logger := newTestFlusher(ingest, 10*time.Millisecond, 100, 10000)
	for _, e := range testEvents(300) {
		buffer.Push(e)
	}
	f.Start()
	time.Sleep(50 * time.Millisecond) // the background sender is now stuck in a request

	start := time.Now()
	f.Stop(300 * time.Millisecond)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Stop took %v with a 300ms budget", took)
	}
	if n := logger.count("300 could not be delivered"); n != 1 {
		t.Errorf("abandoned events were not reported:\n%s", logger.all())
	}
}

func TestFlusherStopEndsItsGoroutine(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		f, _, _ := newTestFlusher(&fakeIngest{}, time.Hour, 100, 10)
		f.Start()
		f.Start() // idempotent
		f.Stop(time.Second)
		if f.Alive() {
			t.Fatal("flusher still alive after Stop")
		}
	}
	waitFor(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= before+1 })
}

func TestBufferDropsWhenFullAndCountsOnce(t *testing.T) {
	b := NewBuffer(2)
	for _, e := range testEvents(5) {
		b.Push(e)
	}
	if b.Size() != 2 || b.DroppedCount() != 3 {
		t.Fatalf("size=%d dropped=%d, want 2 and 3", b.Size(), b.DroppedCount())
	}
	if got := b.TakeDropped(); got != 3 {
		t.Errorf("TakeDropped = %d, want 3", got)
	}
	if got := b.TakeDropped(); got != 0 {
		t.Errorf("second TakeDropped = %d, want 0", got)
	}
	if got := len(b.Drain(10)); got != 2 || !b.Empty() {
		t.Errorf("Drain returned %d, empty=%v", got, b.Empty())
	}
}

// Flush has to wait for a batch the background sender already picked up;
// otherwise it returns while those events are still on their way.
func TestFlushAllWaitsForTheBatchInFlight(t *testing.T) {
	for i := 0; i < 200; i++ {
		ingest := &fakeIngest{}
		f, buffer, _ := newTestFlusher(ingest, time.Hour, 100, 100)
		buffer.Push(testEvents(1)[0])
		f.Start() // its first pass races with the FlushAll below
		f.FlushAll(time.Second)
		if got := len(ingest.accepted()); got != 1 {
			t.Fatalf("round %d: FlushAll returned with %d of 1 events delivered", i, got)
		}
		f.Stop(time.Second)
	}
}
