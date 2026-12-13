package main

import (
	"sync"
	"testing"
	"time"
)

// The brand-deal write, bug-report, A/B resolve and brand-deposit limiters are
// package-level sync.Maps of *rateBucket keyed by (server, user). pruneLimiters
// must drop their stale entries like every other limiter, and keep fresh ones.

func bucketAt(ts time.Time) *rateBucket { return &rateBucket{times: []time.Time{ts}} }

func TestPruneLimiters_DropsStaleBucketKeyedLimiters(t *testing.T) {
	server := newTestServer(t)
	cases := []struct {
		name         string
		store        *sync.Map
		stale, fresh any
		window       time.Duration
	}{
		{"brandDealWriteLimiter", &brandDealWriteLimiter, brandDealWriteKey{server, "prune-stale"}, brandDealWriteKey{server, "prune-fresh"}, brandDealWriteWindow},
		{"bugReportLimiter", &bugReportLimiter, bugReportKey{server, "prune-stale"}, bugReportKey{server, "prune-fresh"}, time.Hour},
		{"abResolveLimiter", &abResolveLimiter, abResolveKey{server, "prune-stale"}, abResolveKey{server, "prune-fresh"}, abResolveWindow},
		{"brandDepositLimiter", &brandDepositLimiter, brandDepositKey{server, "prune-stale"}, brandDepositKey{server, "prune-fresh"}, brandDepositWindow},
		{"adminPayoutLimiter", &adminPayoutLimiter, adminPayoutKey{server, "prune-stale"}, adminPayoutKey{server, "prune-fresh"}, adminPayoutWindow},
		{"cashOutLimiter", &cashOutLimiter, cashOutKey{server, "prune-stale"}, cashOutKey{server, "prune-fresh"}, cashOutWindow},
		{"venmoSaveLimiter", &venmoSaveLimiter, cashOutKey{server, "prune-stale"}, cashOutKey{server, "prune-fresh"}, cashOutWindow},
	}
	for _, c := range cases {
		c := c
		t.Cleanup(func() {
			c.store.Delete(c.stale)
			c.store.Delete(c.fresh)
		})
		c.store.Store(c.stale, bucketAt(time.Now().Add(-c.window-time.Minute)))
		c.store.Store(c.fresh, bucketAt(time.Now()))
	}

	pruneLimiters(server)

	for _, c := range cases {
		if _, ok := c.store.Load(c.stale); ok {
			t.Errorf("%s: stale key survived the prune", c.name)
		}
		if _, ok := c.store.Load(c.fresh); !ok {
			t.Errorf("%s: fresh key was pruned", c.name)
		}
	}
}

// Every limiter store holds *rateBucket values (FIX_LIST S9: one limiter
// type), so pruneLimiters prunes each one with pruneBucketLimiter at the
// store's own age: a bucket idle past it goes, one with a younger hit stays.
func TestPruneLimiters_PrunesEveryStoreAtItsAge(t *testing.T) {
	server := newTestServer(t)
	cases := []struct {
		name  string
		store *sync.Map
		age   time.Duration
	}{
		{"clerkExchangeIPLimiter", &server.clerkExchangeIPLimiter, clerkExchangeWindow},
		{"parseLimiter", &server.parseLimiter, time.Hour},
		{"earningsUploadLimiter", &server.earningsUploadLimiter, 24 * time.Hour},
		{"npsSubmitLimiter", &server.npsSubmitLimiter, time.Hour},
		{"placesLimiter", &server.placesLimiter, 24 * time.Hour},
		{"inviteLimiter", &server.inviteLimiter, inviteLinkWindow},
		{"logoFetchLimiter", &server.logoFetchLimiter, time.Minute},
		{"brandLoginIPLimiter", &brandLoginIPLimiter, 10 * time.Minute},
		{"receiptAttemptLimiter", &receiptAttemptLimiter, 7 * 24 * time.Hour},
		{"receiptSlotLimiter", &receiptSlotLimiter, 7 * 24 * time.Hour},
	}
	for _, c := range cases {
		c := c
		stale, live := "prune-stale-"+c.name, "prune-live-"+c.name
		t.Cleanup(func() {
			c.store.Delete(stale)
			c.store.Delete(live)
		})
		c.store.Store(stale, bucketAt(time.Now().Add(-c.age-time.Minute)))
		c.store.Store(live, &rateBucket{times: []time.Time{
			time.Now().Add(-c.age - time.Minute), // one stale hit does not doom the bucket
			time.Now().Add(-c.age / 2),
		}})
	}

	pruneLimiters(server)

	for _, c := range cases {
		if _, ok := c.store.Load("prune-stale-" + c.name); ok {
			t.Errorf("%s: a bucket idle past %v survived the prune", c.name, c.age)
		}
		if _, ok := c.store.Load("prune-live-" + c.name); !ok {
			t.Errorf("%s: a bucket with a hit younger than %v was pruned", c.name, c.age)
		}
	}
}

// A key the limiter itself created, still inside its window, must survive the
// prune and keep counting: pruning never resets a live limit.
func TestPruneLimiters_KeepsLiveBugReportLimit(t *testing.T) {
	server := newTestServer(t)
	key := bugReportKey{server, "prune-live-user"}
	t.Cleanup(func() { bugReportLimiter.Delete(key) })
	for i := 0; i < 5; i++ {
		if checkRateLimitBucket(&bugReportLimiter, key, time.Hour, 5) {
			t.Fatalf("request %d blocked early", i+1)
		}
	}
	pruneLimiters(server)
	if !checkRateLimitBucket(&bugReportLimiter, key, time.Hour, 5) {
		t.Error("sixth bug report allowed after prune: the live limit was reset")
	}
}
