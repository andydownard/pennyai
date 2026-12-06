package main

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// HYG-11: background goroutines recover from panics instead of killing the
// server.

// syncLogBuffer is a log sink that goroutines may write to while the test
// reads it.
type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogAsync redirects the standard logger for the rest of the test.
func captureLogAsync(t *testing.T) *syncLogBuffer {
	t.Helper()
	b := &syncLogBuffer{}
	prev := log.Writer()
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(prev) })
	return b
}

func waitForLog(t *testing.T, b *syncLogBuffer, want string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s := b.String(); strings.Contains(s, want) {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("log never contained %q; got:\n%s", want, b.String())
	return ""
}

func TestSafeGo_RecoversPanic(t *testing.T) {
	logs := captureLogAsync(t)
	started := make(chan struct{})
	safeGo("hyg11-test", func() {
		close(started)
		panic("boom")
	})
	<-started
	out := waitForLog(t, logs, "[panic] background hyg11-test: boom")
	// The stack trace names the panicking goroutine's frames.
	if !strings.Contains(out, "goroutine ") || !strings.Contains(out, "hyg_safego_test.go") {
		t.Errorf("panic log has no stack trace:\n%s", out)
	}
	// The process is still alive: a second goroutine still runs.
	ran := make(chan struct{})
	safeGo("hyg11-after", func() { close(ran) })
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("goroutine after the panic never ran")
	}
}

func TestSafeGo_RunsFunctionNormally(t *testing.T) {
	logs := captureLogAsync(t)
	done := make(chan struct{})
	var flag atomic.Bool
	safeGo("hyg11-ok", func() {
		defer close(done)
		flag.Store(true)
	})
	<-done
	time.Sleep(20 * time.Millisecond)
	if !flag.Load() {
		t.Error("safeGo did not run fn")
	}
	if strings.Contains(logs.String(), "[panic]") {
		t.Errorf("panic logged for a normal run:\n%s", logs.String())
	}
}

func TestSafely_ContinuesAfterPanic(t *testing.T) {
	logs := captureLogAsync(t)
	calls := 0
	safely("hyg11-a", func() { panic("x") })
	safely("hyg11-b", func() { calls++ })
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
	if !strings.Contains(logs.String(), "[panic] background hyg11-a: x") {
		t.Errorf("panic in safely not logged:\n%s", logs.String())
	}
}

// A ticker loop survives a panicking iteration and keeps running.
func TestTickLoop_ContinuesAfterPanickingIteration(t *testing.T) {
	captureLogAsync(t)
	ticks := make(chan time.Time)
	var runs atomic.Int32
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tickLoop("hyg11-loop", ticks, func() {
			if runs.Add(1) == 1 {
				panic("first iteration")
			}
		})
	}()
	for i := 0; i < 3; i++ {
		select {
		case ticks <- time.Now():
		case <-time.After(5 * time.Second):
			t.Fatalf("loop stopped receiving ticks after %d", i)
		}
	}
	close(ticks)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("loop did not end when the ticker channel closed")
	}
	if got := runs.Load(); got != 3 {
		t.Errorf("iterations = %d, want 3", got)
	}
}
