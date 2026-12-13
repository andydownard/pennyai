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
	_, userID := loginUser(t, server, "5552990501")
	itemID := createListItem(t, server.db, userID, "yoghurt", "Other")
	server.db.Exec("UPDATE list_items SET needs_enrichment = 1 WHERE id = ?", itemID)
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		return &ParsedCommand{Action: "add", Items: []ParsedItem{{Name: "Yogurt", Department: "Dairy & Eggs"}}}, nil
	}
	stream := l28Stream(server, userID)

	server.retryEnrichItems(userID)

	var dept string
	server.db.QueryRow("SELECT department FROM list_items WHERE id = ?", itemID).Scan(&dept)
	if dept != "Dairy & Eggs" {
		t.Fatalf("department = %q, want the enriched one", dept)
	}
	ur5AwaitListUpdate(t, stream)
}

func TestRetryEnrichItems_NothingPendingNoBroadcast(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552990502")
	createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	stream := l28Stream(server, userID)

	server.retryEnrichItems(userID)

	select {
	case m := <-stream.ch:
		t.Fatalf("unexpected frame with nothing rewritten: %q", m)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestBrandResolve_BroadcastsListUpdate(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552990503")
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
	cookie, userID := loginUser(t, server, "5552990504")
	itemID := createListItem(t, server.db, userID, "Bread", "Bakery & Deli")

	rr := doRequest(server.handleList, "DELETE", fmt.Sprintf("/api/list/%d?version=1", itemID), nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusConflict {
		t.Fatalf("stale version delete: %d %s, want 409", rr.Code, rr.Body.String())
	}
	if got := parseJSON(rr)["error"]; got != "This item just changed, so it stayed on your list." {
		t.Errorf("409 error = %q", got)
	}
}
