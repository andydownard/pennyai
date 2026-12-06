package main

import (
	"log"
	"runtime/debug"
	"time"

	"github.com/getsentry/sentry-go"
)

// HYG-11: a panic in a background goroutine must not kill the server. The
// request wrapper in main recovers panics in handlers; these helpers do the
// same for work started with `go`.

// recoverBackground logs a recovered panic with its stack and reports it to
// Sentry. It logs only the job name, the panic value and the stack, never the
// job's inputs. Call it deferred.
func recoverBackground(name string) {
	if rv := recover(); rv != nil {
		log.Printf("[panic] background %s: %v\n%s", name, rv, debug.Stack())
		sentry.CurrentHub().Recover(rv)
	}
}

// safeGo runs fn in a new goroutine that recovers from a panic instead of
// crashing the process.
func safeGo(name string, fn func()) {
	go func() {
		defer recoverBackground(name)
		fn()
	}()
}

// safely runs fn now and recovers from a panic, so one bad iteration of a
// loop does not end the loop.
func safely(name string, fn func()) {
	defer recoverBackground(name)
	fn()
}

// tickLoop runs fn once per tick until ticks is closed. A panic in one
// iteration is recovered and the loop goes on.
func tickLoop(name string, ticks <-chan time.Time, fn func()) {
	for range ticks {
		safely(name, fn)
	}
}

// goBroadcastListUpdate is `go s.broadcastListUpdate(...)` with panic
// recovery. The arguments are evaluated by the caller, as with `go`.
func (s *Server) goBroadcastListUpdate(householdID int64, userID string) {
	safeGo("broadcastListUpdate", func() { s.broadcastListUpdate(householdID, userID) })
}
