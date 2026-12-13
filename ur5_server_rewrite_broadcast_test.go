package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Ultrareview 5: a swipe delete carries the row version (xmin) the client saw.
// Server-only rewrites of list_items (the enrichment retry, a brand pick) must
// tell every client to reload, or the next swipe delete trips a 409 on a
// change nobody was shown.

func ur5AwaitListUpdate(t *testing.T, c *sseClient) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case m := <-c.ch:
			if strings.HasPrefix(string(m), "event: list-update") {
				return
			}
		case <-deadline:
			t.Fatal("no list-update broadcast after the server rewrote the item")
		}
	}
}

func TestRetryEnrichItems_BroadcastsListUpdate(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginPhonelessUser(t, server, "UR5 01")
	itemID := createListItem(t, server.db, userID, "yoghurt", "Other")
	server.db.Exec("UPDATE list_items SET needs_enrichment = 1 WHERE id = ?", itemID)
	// The model stub answers 500 at once: the retry gives up and clears the
	// flag, which is still a server-side rewrite of the row.
	l28StubAI(t, server).release()
	stream := l28Stream(server, userID)

	server.retryEnrichItems(userID)

	var flag int
	server.db.QueryRow("SELECT needs_enrichment FROM list_items WHERE id = ?", itemID).Scan(&flag)
	if flag != 0 {
		t.Fatalf("needs_enrichment = %d, want the retry to have rewritten it to 0", flag)
	}
	ur5AwaitListUpdate(t, stream)
}

func TestRetryEnrichItems_NothingPendingNoBroadcast(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginPhonelessUser(t, server, "UR5 02")
	createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	stream := l28Stream(server, userID)

	server.retryEnrichItems(userID)

	select {
	case m := <-stream.ch:
		t.Fatalf("unexpected frame with nothing rewritten: %q", m)
	case <-time.After(200 * time.Millisecond):
	}
}

// A retry whose update touches no row (the item was deleted while the model
// call ran) changed nothing, so it tells no one to reload.
func TestRetryEnrichItems_NoRowChangedNoBroadcast(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginPhonelessUser(t, server, "UR5 05")
	itemID := createListItem(t, server.db, userID, "yoghurt", "Other")
	server.db.Exec("UPDATE list_items SET needs_enrichment = 1 WHERE id = ?", itemID)
	ai := l28StubAI(t, server)
	stream := l28Stream(server, userID)

	done := make(chan struct{})
	go func() { server.retryEnrichItems(userID); close(done) }()
	ai.awaitHit(t)
	server.db.Exec("DELETE FROM list_items WHERE id = ?", itemID)
	ai.release()
	<-done

	select {
	case m := <-stream.ch:
		t.Fatalf("unexpected frame when no row changed: %q", m)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestBrandResolve_BroadcastsListUpdate(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginPhonelessUser(t, server, "UR5 03")
	itemID := createListItem(t, server.db, userID, "Yogurt", "Dairy & Eggs")
	stream := l28Stream(server, userID)

	body := map[string]interface{}{"item_id": itemID, "brand": "Chobani", "product_category": "yogurt"}
	rr := doRequest(server.handleBrandResolve, "POST", "/api/list/brand-resolve", body, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("brand resolve: %d %s", rr.Code, rr.Body.String())
	}
	ur5AwaitListUpdate(t, stream)
}

// The 409 names no one: the change may have come from the server itself.
func TestListDelete_VersionConflictMessageIsNeutral(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginPhonelessUser(t, server, "UR5 04")
	itemID := createListItem(t, server.db, userID, "Bread", "Bakery & Deli")

	rr := doRequest(server.handleList, "DELETE", fmt.Sprintf("/api/list/%d?version=1", itemID), nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusConflict {
		t.Fatalf("stale version delete: %d %s, want 409", rr.Code, rr.Body.String())
	}
	if got := parseJSON(rr)["error"]; got != "This item just changed, so it stayed on your list." {
		t.Errorf("409 error = %q", got)
	}
}
