package main

import (
	"fmt"
	"testing"
	"time"
)

// HYG-5: upsertListItem must not borrow a second pooled connection while it
// holds its own transaction. If it does, a pool whose every connection is held
// by an upsert transaction deadlocks: each one waits forever for another.

// waitOrUnblock waits for done up to timeout. On timeout it closes the pool,
// which wakes every call waiting for a connection so the stuck goroutines
// finish (the test database is dropped WITH (FORCE) at cleanup), then fails.
func waitOrUnblock(t *testing.T, server *Server, done <-chan struct{}, timeout time.Duration, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(timeout):
		server.db.DB.Close()
		<-done
		t.Fatalf("deadlock: %s did not return within %s on a small pool", what, timeout)
	}
}

func TestUpsertListItem_DoesNotNeedSecondConnection(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552710001")
	server.db.DB.SetMaxOpenConns(1)

	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, err = upsertListItem(server.db, userID, "Milk", "", "Dairy & Eggs", "", 1, "app", "", "")
	}()
	waitOrUnblock(t, server, done, 5*time.Second, "upsertListItem")
	if err != nil {
		t.Fatalf("upsertListItem: %v", err)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ? AND name = 'Milk'", userID).Scan(&n)
	if n != 1 {
		t.Errorf("Milk rows = %d, want 1", n)
	}
}

func TestUpsertListItem_ConcurrentAddsWithSmallPool(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552710002")
	server.db.DB.SetMaxOpenConns(2)

	errs := make([]error, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		hammer(t, 8, func(i int) {
			_, _, errs[i] = upsertListItem(server.db, userID, fmt.Sprintf("Item %d", i), "", "Other", "", 1, "app", "", "")
		})
	}()
	waitOrUnblock(t, server, done, 10*time.Second, "8 concurrent upserts")
	for i, err := range errs {
		if err != nil {
			t.Errorf("upsert %d: %v", i, err)
		}
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ?", userID).Scan(&n)
	if n != 8 {
		t.Errorf("rows = %d, want 8", n)
	}
}

func TestUpsertListItem_SameItemTwiceStillOneRow(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552710003")

	for i := 0; i < 2; i++ {
		if _, _, err := upsertListItem(server.db, userID, "Eggs", "", "Dairy & Eggs", "", 1, "app", "", ""); err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
	}
	var n, qty int
	server.db.QueryRow("SELECT COUNT(*), COALESCE(MAX(quantity), 0) FROM list_items WHERE user_id = ? AND LOWER(name) = 'eggs'", userID).Scan(&n, &qty)
	if n != 1 {
		t.Errorf("Eggs rows = %d, want 1", n)
	}
	if qty != 2 {
		t.Errorf("Eggs quantity = %d, want 2 (typed re-add still merges)", qty)
	}
}
