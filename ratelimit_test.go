package main

// FIX_LIST S9: one sliding-window limiter backs every in-memory rate limit. A
// limit is a sync.Map of key -> *rateBucket, checked by checkRateLimitBucket
// and pruned by pruneBucketLimiter. The limits below used other
// implementations before (a []time.Time map under one global lock, inline
// bucket copies, four receipt maps). Each row drives the real handler and
// proves the limit still trips at the same count, records under the same key,
// and forgets a hit after the same window.

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

// setHitsAge makes every hit recorded under key in store age old.
func setHitsAge(t *testing.T, store *sync.Map, key any, age time.Duration) {
	t.Helper()
	val, ok := store.Load(key)
	if !ok {
		t.Fatalf("no hits recorded under %v", key)
	}
	b := val.(*rateBucket)
	b.mu.Lock()
	defer b.mu.Unlock()
	at := time.Now().Add(-age)
	for i := range b.times {
		b.times[i] = at
	}
}

func TestRateLimits_TripAtSameCountKeyAndWindow(t *testing.T) {
	cases := []struct {
		name   string
		max    int
		window time.Duration
		// start sets up one user or client and returns a request through the
		// real handler (it returns the status) and where the limit records.
		start func(t *testing.T) (hit func() int, store *sync.Map, key any)
	}{
		{"brand login per IP", 10, 10 * time.Minute, func(t *testing.T) (func() int, *sync.Map, any) {
			const ip = "10.77.0.1"
			brandLoginIPLimiter.Delete(ip)
			t.Cleanup(func() { brandLoginIPLimiter.Delete(ip) })
			server := newTestServer(t)
			n := 0
			return func() int {
				// A new unknown email each time, so only the per-IP limit counts.
				n++
				return doRequestFromIP(server.handleBrandLogin, "/brand/login",
					map[string]string{"email": fmt.Sprintf("nobody%d@brand.com", n), "password": "whatever1"}, ip+":1").Code
			}, &brandLoginIPLimiter, ip
		}},
		{"Rally sign-in exchange per IP", clerkExchangeMax, clerkExchangeWindow, func(t *testing.T) (func() int, *sync.Map, any) {
			h := newClerkExchangeHarness(t)
			jwt := h.token(t, "user_rl", nil)
			return func() int { return h.post(jwt).Code }, &h.server.clerkExchangeIPLimiter, "192.0.2.1"
		}},
		{"list share links per user", shareLinksPerUserPerDay, inviteLinkWindow, func(t *testing.T) (func() int, *sync.Map, any) {
			server := newTestServer(t)
			cookie, userID := loginPhonelessUser(t, server, "Sharer")
			return func() int {
				return doRequest(server.handleShareList, "POST", "/api/list/share", nil, []*http.Cookie{cookie}).Code
			}, &server.inviteLimiter, "share:" + userID
		}},
		{"household invites per inviter", inviteLinksPerInviterPerDay, inviteLinkWindow, func(t *testing.T) (func() int, *sync.Map, any) {
			server := newTestServer(t)
			cookie, userID := loginPhonelessUser(t, server, "Inviter")
			return func() int {
				return doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{cookie}).Code
			}, &server.inviteLimiter, "inviter:" + userID
		}},
		{"leave household per user", socialActionsPerUserPerHour, socialActionWindow, func(t *testing.T) (func() int, *sync.Map, any) {
			server := newTestServer(t)
			cookie, userID := loginPhonelessUser(t, server, "Leaver")
			return func() int {
				return doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{cookie}).Code
			}, &server.inviteLimiter, "leave:" + userID
		}},
		{"logo fetches per IP", logoFetchPerMinute, time.Minute, func(t *testing.T) (func() int, *sync.Map, any) {
			server := newTestServer(t)
			server.config.LogoDevToken = "pk_test"
			logoStub(t, func(string) bool { return false })
			n := 0
			return func() int {
				// A new domain each time, so every request reaches the fetch.
				n++
				return logoRequest(server, fmt.Sprintf("domain=rl%d.example", n), "10.0.0.7:1234").Code
			}, &server.logoFetchLimiter, "10.0.0.7"
		}},
		{"earnings uploads per user", 5, time.Hour, func(t *testing.T) (func() int, *sync.Map, any) {
			server := newTestServer(t)
			cookie, userID := loginPhonelessUser(t, server, "Uploader")
			return func() int {
				return doRequest(server.handleEarnings, "POST", "/api/earnings/1/upload", nil, []*http.Cookie{cookie}).Code
			}, &server.earningsUploadLimiter, userID
		}},
		{"fully free verifications per user", 5, 24 * time.Hour, func(t *testing.T) (func() int, *sync.Map, any) {
			server := newTestServer(t)
			_, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
			return func() int {
				// No receipt claim yet: 409, which still uses an attempt.
				code, _ := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, cookies)
				return code
			}, &server.earningsUploadLimiter, "ff_user-1"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hit, store, key := c.start(t)
			for i := 1; i <= c.max; i++ {
				if code := hit(); code == http.StatusTooManyRequests {
					t.Fatalf("request %d of %d: got 429 early", i, c.max)
				}
			}
			if code := hit(); code != http.StatusTooManyRequests {
				t.Fatalf("request %d: got %d, want 429", c.max+1, code)
			}
			// The hits still count just inside the window and are forgotten
			// just past it.
			setHitsAge(t, store, key, c.window-30*time.Second)
			if code := hit(); code != http.StatusTooManyRequests {
				t.Fatalf("hits 30s inside the window: got %d, want 429", code)
			}
			setHitsAge(t, store, key, c.window+time.Second)
			if code := hit(); code == http.StatusTooManyRequests {
				t.Fatal("hits past the window: still 429")
			}
		})
	}
}

// The fully free verification limit is five a day. Its hits live in
// earningsUploadLimiter, so the prune loop must keep them for the whole day:
// an idle hour must not hand the user five more verifications.
func TestRateLimit_FullyFreeVerifyLimitSurvivesThePrune(t *testing.T) {
	server := newTestServer(t)
	_, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
	verify := func() int {
		code, _ := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, cookies)
		return code
	}
	for i := 1; i <= 5; i++ {
		if code := verify(); code == http.StatusTooManyRequests {
			t.Fatalf("verification %d: got 429 early", i)
		}
	}
	setHitsAge(t, &server.earningsUploadLimiter, "ff_user-1", 2*time.Hour)
	pruneLimiters(server)
	if code := verify(); code != http.StatusTooManyRequests {
		t.Fatalf("sixth verification two hours later, after a prune: got %d, want 429", code)
	}
}

// Receipt slots are capped at receiptSlotsPerWeek a week as well as
// receiptSlotsPerDay a day.
func TestReceiptSlot_WeeklySlotCap(t *testing.T) {
	if receiptSlotsPerWeek != 10 {
		t.Fatalf("receiptSlotsPerWeek = %d, want 10", receiptSlotsPerWeek)
	}
	user := "user-rl-weekly-slots"
	key := "receipt_" + user
	t.Cleanup(func() {
		receiptAttemptLimiter.Delete(key)
		receiptSlotLimiter.Delete(key)
	})
	old := time.Now().Add(-48 * time.Hour)
	b := lockedBucket(&receiptSlotLimiter, key)
	for i := 0; i < receiptSlotsPerWeek-1; i++ {
		b.times = append(b.times, old.Add(time.Duration(i)*time.Second))
	}
	b.mu.Unlock()

	if _, blocked := reserveReceiptSlot(user); blocked {
		t.Fatal("the 10th slot of the week was blocked")
	}
	if _, blocked := reserveReceiptSlot(user); !blocked {
		t.Fatal("the 11th slot of the week was allowed")
	}
}

// pruneBucketLimiter marks a bucket it removes, so a caller that loaded the
// bucket just before records into a fresh one that is in the store.
func TestPruneBucketLimiter_MarksRemovedBucket(t *testing.T) {
	var store sync.Map
	old := bucketAt(time.Now().Add(-2 * time.Hour))
	store.Store("k", old)

	pruneBucketLimiter(&store, time.Hour)

	if !old.pruned {
		t.Fatal("a removed bucket is not marked pruned")
	}
	b := lockedBucket(&store, "k")
	b.mu.Unlock()
	if b == old {
		t.Fatal("lockedBucket returned the pruned bucket")
	}
	if v, _ := store.Load("k"); v != b {
		t.Fatal("lockedBucket returned a bucket that is not in the store")
	}
}

// A prune running beside the hits never drops one: every key ends with
// exactly the one hit recorded for it, in a bucket still in the store.
func TestCheckRateLimitBucket_PruneNeverLosesAHit(t *testing.T) {
	const keys = 64
	for round := 0; round < 100; round++ {
		var store sync.Map
		for k := 0; k < keys; k++ {
			store.Store(k, bucketAt(time.Now().Add(-2*time.Hour)))
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(keys + 1)
		go func() {
			defer wg.Done()
			<-start
			pruneBucketLimiter(&store, time.Hour)
		}()
		for k := 0; k < keys; k++ {
			go func(k int) {
				defer wg.Done()
				<-start
				checkRateLimitBucket(&store, k, time.Hour, 10)
			}(k)
		}
		close(start)
		wg.Wait()
		now := time.Now()
		for k := 0; k < keys; k++ {
			v, ok := store.Load(k)
			if !ok {
				t.Fatalf("round %d: the hit for key %d was lost", round, k)
			}
			b := v.(*rateBucket)
			b.mu.Lock()
			n := b.count(now, time.Hour)
			b.mu.Unlock()
			if n != 1 {
				t.Fatalf("round %d: key %d has %d recent hits, want 1", round, k, n)
			}
		}
	}
}
