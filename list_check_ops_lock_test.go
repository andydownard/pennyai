package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Check-offs take locks in the app's one order (users rows of the household
// in id order, then items), the same as swap accept. Housemates checking off
// crosswise at once, while an accept-like transaction holds the household's
// users rows, all finish: nobody waits in a cycle.
func TestCheckOp_LockOrder_HousematesAndAcceptNoDeadlock(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552930001")
	cookieB, userB := loginUser(t, server, "5552930002")
	l26JoinHousehold(t, server, userA, userB)
	milk := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	eggs := createListItem(t, server.db, userB, "Eggs", "Dairy & Eggs")

	// An accept in progress: it holds the household's users rows, then an item.
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := lockHouseholdUsers(tx, userA); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT id FROM list_items WHERE id = ? FOR UPDATE", milk); err != nil {
		t.Fatal(err)
	}

	codes := make(chan int, 20)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		for _, c := range []struct {
			cookie *http.Cookie
			item   int64
		}{{cookieA, eggs}, {cookieB, milk}, {cookieA, milk}, {cookieB, eggs}} {
			wg.Add(1)
			go func(cookie *http.Cookie, item int64, n int) {
				defer wg.Done()
				rr := l26Patch(server, togglePath(item), opBody(n%2 == 0, fmt.Sprintf("op-%d-%d-%p", item, n, cookie), nil), cookie)
				codes <- rr.Code
			}(c.cookie, c.item, i)
		}
	}
	time.Sleep(300 * time.Millisecond) // the check-offs queue behind the accept
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("check-offs did not finish: a lock cycle")
	}
	close(codes)
	for code := range codes {
		if code != http.StatusOK {
			t.Fatalf("a check-off answered %d", code)
		}
	}
}

// A check-off waits for an accept that holds the household's users rows,
// rather than reading the item first.
func TestCheckOp_WaitsForHouseholdUsersLock(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552930003")
	item := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := lockHouseholdUsers(tx, userID); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- l26Patch(server, togglePath(item), opBody(true, "op-wait", nil), cookie) }()
	select {
	case <-done:
		t.Fatal("the check-off did not wait for the users lock")
	case <-time.After(300 * time.Millisecond):
	}
	tx.Commit()
	if rr := <-done; rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
}
