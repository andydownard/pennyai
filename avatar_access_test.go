package main

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
)

// uploadTestAvatar stores a JPEG of the given size as the user's photo.
func uploadTestAvatar(t *testing.T, server *Server, cookie *http.Cookie, size int) []byte {
	t.Helper()
	jpeg := makeJPEG(size)
	rr := doRequest(server.handleAvatar, "POST", "/api/avatar",
		map[string]string{"photo": base64.StdEncoding.EncodeToString(jpeg)}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("upload: got %d: %s", rr.Code, rr.Body.String())
	}
	return jpeg
}

// userHouseholdID returns users.household_id for a user.
func userHouseholdID(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var hid int
	if err := server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", userID).Scan(&hid); err != nil {
		t.Fatalf("household lookup: %v", err)
	}
	return hid
}

// moveToHousehold puts a user in a household. household_members.user_id is
// UNIQUE, so the row is updated, not inserted.
func moveToHousehold(t *testing.T, server *Server, userID string, hid int) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hid, userID); err != nil {
		t.Fatalf("move user: %v", err)
	}
	if _, err := server.db.Exec("UPDATE household_members SET household_id = ? WHERE user_id = ?", hid, userID); err != nil {
		t.Fatalf("move member: %v", err)
	}
}

func TestAvatarGet_Anonymous_401(t *testing.T) {
	server := newTestServer(t)
	cookieA, idA := loginUser(t, server, "5550140001")
	jpeg := uploadTestAvatar(t, server, cookieA, 120)

	rr := doRequest(server.handleAvatarGet, "GET", "/api/avatar/"+idA, nil, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: got %d, want 401", rr.Code)
	}
	if bytes.Contains(rr.Body.Bytes(), jpeg) {
		t.Error("anonymous response carries the photo bytes")
	}
	// Through the multiplexer too.
	rr = doRequest(server.handleAvatar, "GET", "/api/avatar/"+idA, nil, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("anonymous via handleAvatar: got %d, want 401", rr.Code)
	}
}

func TestAvatarGet_OtherHousehold_404(t *testing.T) {
	server := newTestServer(t)
	cookieA, idA := loginUser(t, server, "5550140002")
	cookieB, _ := loginUser(t, server, "5550140003")
	jpeg := uploadTestAvatar(t, server, cookieA, 120)

	rr := doRequest(server.handleAvatarGet, "GET", "/api/avatar/"+idA, nil, []*http.Cookie{cookieB})
	if rr.Code != http.StatusNotFound {
		t.Errorf("other household: got %d, want 404", rr.Code)
	}
	if bytes.Contains(rr.Body.Bytes(), jpeg) {
		t.Error("other household response carries the photo bytes")
	}
	if got := parseJSON(rr)["error"]; got != "No profile photo" {
		t.Errorf("error = %v, want the same 404 as a missing photo", got)
	}
}

func TestAvatarGet_Self_200(t *testing.T) {
	server := newTestServer(t)
	cookieA, idA := loginUser(t, server, "5550140004")
	jpeg := uploadTestAvatar(t, server, cookieA, 150)

	rr := doRequest(server.handleAvatarGet, "GET", "/api/avatar/"+idA, nil, []*http.Cookie{cookieA})
	if rr.Code != http.StatusOK {
		t.Fatalf("self: got %d: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("Content-Type = %q, want image/jpeg", ct)
	}
	if !bytes.Equal(rr.Body.Bytes(), jpeg) {
		t.Errorf("body is %d bytes, want the uploaded %d", rr.Body.Len(), len(jpeg))
	}
}

func TestAvatarGet_HouseholdMember_200(t *testing.T) {
	server := newTestServer(t)
	cookieA, idA := loginUser(t, server, "5550140005")
	cookieB, idB := loginUser(t, server, "5550140006")
	jpeg := uploadTestAvatar(t, server, cookieA, 130)
	moveToHousehold(t, server, idB, userHouseholdID(t, server, idA))

	rr := doRequest(server.handleAvatarGet, "GET", "/api/avatar/"+idA, nil, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("household member: got %d: %s", rr.Code, rr.Body.String())
	}
	if !bytes.Equal(rr.Body.Bytes(), jpeg) {
		t.Error("household member got different bytes")
	}
}

func TestAvatarGet_CacheIsPrivate(t *testing.T) {
	server := newTestServer(t)
	cookieA, idA := loginUser(t, server, "5550140007")
	uploadTestAvatar(t, server, cookieA, 100)

	rr := doRequest(server.handleAvatarGet, "GET", "/api/avatar/"+idA, nil, []*http.Cookie{cookieA})
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d", rr.Code)
	}
	if cc := rr.Header().Get("Cache-Control"); !strings.HasPrefix(cc, "private") {
		t.Errorf("Cache-Control = %q, want private", cc)
	}
}

func TestAvatarGet_AfterLeavingHousehold_404(t *testing.T) {
	server := newTestServer(t)
	cookieA, idA := loginUser(t, server, "5550140008")
	cookieB, idB := loginUser(t, server, "5550140009")
	uploadTestAvatar(t, server, cookieA, 100)
	ownHID := userHouseholdID(t, server, idB)

	moveToHousehold(t, server, idB, userHouseholdID(t, server, idA))
	if rr := doRequest(server.handleAvatarGet, "GET", "/api/avatar/"+idA, nil, []*http.Cookie{cookieB}); rr.Code != http.StatusOK {
		t.Fatalf("while a member: got %d, want 200", rr.Code)
	}

	moveToHousehold(t, server, idB, ownHID)
	rr := doRequest(server.handleAvatarGet, "GET", "/api/avatar/"+idA, nil, []*http.Cookie{cookieB})
	if rr.Code != http.StatusNotFound {
		t.Errorf("after leaving: got %d, want 404", rr.Code)
	}
}
