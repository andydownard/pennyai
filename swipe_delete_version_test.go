package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
)

// Release review of PRs 155/156, data-loss item #7.

// --- #7: a delayed swipe DELETE must not erase a housemate's change ---

func rrItemVersion(t *testing.T, server *Server, cookie *http.Cookie, id int64) string {
	t.Helper()
	rr := doRequest(server.handleList, "GET", "/api/list", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/list: %d", rr.Code)
	}
	var items []map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &items); err != nil {
		t.Fatalf("GET /api/list body: %v", err)
	}
	for _, m := range items {
		if int64(m["id"].(float64)) == id {
			v, _ := m["version"].(string)
			if v == "" {
				t.Fatalf("item %d has no version: %v", id, m)
			}
			return v
		}
	}
	t.Fatalf("item %d not in list", id)
	return ""
}

func rrDelete(server *Server, cookie *http.Cookie, id int64, version string) int {
	path := fmt.Sprintf("/api/list/%d", id)
	if version != "" {
		path += "?version=" + url.QueryEscape(version)
	}
	return doRequest(server.handleList, "DELETE", path, nil, []*http.Cookie{cookie}).Code
}

func rrItemCount(t *testing.T, server *Server, id int64) (n, qty int) {
	t.Helper()
	server.db.QueryRow("SELECT COUNT(*), COALESCE(SUM(quantity),0) FROM list_items WHERE id = ?", id).Scan(&n, &qty)
	return
}

func TestSwipeDelete_HousemateChangeMeanwhileIs409AndKeepsItem(t *testing.T) {
	server := newTestServer(t)
	c1, owner := loginUser(t, server, "5558030011")
	_, mate := loginUser(t, server, "5558030012")
	l26JoinHousehold(t, server, owner, mate)
	id := w7Seed(t, server, owner, "Milk", false)

	seen := rrItemVersion(t, server, c1, id) // the version at swipe time
	// During the Undo window a housemate adds more milk.
	if _, _, err := upsertListItem(server.db, mate, "Milk", "", "Other", "", 2, "app", "", ""); err != nil {
		t.Fatal(err)
	}
	if code := rrDelete(server, c1, id, seen); code != http.StatusConflict {
		t.Fatalf("delayed DELETE: %d, want 409", code)
	}
	if n, qty := rrItemCount(t, server, id); n != 1 || qty != 3 {
		t.Fatalf("after 409: %d rows, quantity %d; want the housemate's 3", n, qty)
	}
}

func TestSwipeDelete_ReAddOfCheckedItemMeanwhileIs409(t *testing.T) {
	server := newTestServer(t)
	c1, owner := loginUser(t, server, "5558030013")
	_, mate := loginUser(t, server, "5558030014")
	l26JoinHousehold(t, server, owner, mate)
	id := w7Seed(t, server, owner, "Eggs", true)
	seen := rrItemVersion(t, server, c1, id)
	if _, _, err := upsertListItem(server.db, mate, "Eggs", "", "Other", "", 1, "app", "", ""); err != nil {
		t.Fatal(err)
	}
	if code := rrDelete(server, c1, id, seen); code != http.StatusConflict {
		t.Fatalf("delayed DELETE: %d, want 409", code)
	}
	if n, _ := rrItemCount(t, server, id); n != 1 {
		t.Fatalf("re-added item was deleted")
	}
}

func TestSwipeDelete_UnchangedVersionDeletesAndRepeatIs404(t *testing.T) {
	server := newTestServer(t)
	c1, owner := loginUser(t, server, "5558030015")
	id := w7Seed(t, server, owner, "Bread", false)
	seen := rrItemVersion(t, server, c1, id)
	if code := rrDelete(server, c1, id, seen); code != http.StatusOK {
		t.Fatalf("DELETE: %d, want 200", code)
	}
	if n, _ := rrItemCount(t, server, id); n != 0 {
		t.Fatalf("item still there")
	}
	if code := rrDelete(server, c1, id, seen); code != http.StatusNotFound {
		t.Fatalf("repeat DELETE: %d, want 404", code)
	}
}

func TestSwipeDelete_NoVersionKeepsLegacyDelete(t *testing.T) {
	server := newTestServer(t)
	c1, owner := loginUser(t, server, "5558030016")
	id := w7Seed(t, server, owner, "Jam", false)
	if code := rrDelete(server, c1, id, ""); code != http.StatusOK {
		t.Fatalf("DELETE without version: %d", code)
	}
}

func TestSwipeDelete_OtherHouseholdVersionedDeleteIs404(t *testing.T) {
	server := newTestServer(t)
	c1, owner := loginUser(t, server, "5558030017")
	c2, _ := loginUser(t, server, "5558030018")
	id := w7Seed(t, server, owner, "Tea", false)
	seen := rrItemVersion(t, server, c1, id)
	if code := rrDelete(server, c2, id, seen); code != http.StatusNotFound {
		t.Fatalf("stranger DELETE: %d, want 404", code)
	}
	if n, _ := rrItemCount(t, server, id); n != 1 {
		t.Fatalf("stranger deleted the item")
	}
}
