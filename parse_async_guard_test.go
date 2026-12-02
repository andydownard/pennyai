package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// LST-15: POST /api/list/parse answers 202 "processing" only when the user has a
// live stream to receive the result. With no stream the same request is answered
// synchronously (201 with the full ParseResponse), so a dropped EventSource can
// never swallow a reply. Requests carry X-Async: 1 the way useChatState.ts sends it.

// asyncGuardPost sends POST /api/list/parse (doRequest cannot set headers).
// asyncHeader "" leaves X-Async off; a nil cookie sends no session.
func asyncGuardPost(server *Server, cookie *http.Cookie, text, asyncHeader string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"text": text})
	req := httptest.NewRequest("POST", "/api/list/parse", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if asyncHeader != "" {
		req.Header.Set("X-Async", asyncHeader)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	server.handleList(rr, req)
	return rr
}

// asyncGuardCommands installs a parseCommand mock that removes the item named in
// "remove <name>" and counts its calls. parseItems fails, so the fast add path
// never answers and every request reaches the full command parser.
func asyncGuardCommands(server *Server) *int32 {
	calls := new(int32)
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		return nil, errors.New("fast path unavailable")
	}
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		atomic.AddInt32(calls, 1)
		target := strings.TrimSpace(strings.TrimPrefix(text, "remove "))
		return &ParsedCommand{Action: "remove", Items: []ParsedItem{{Name: target}}, Message: "Removed " + target + "."}, nil
	}
	return calls
}

func asyncGuardItemCount(t *testing.T, server *Server, userID, name string) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ? AND name = ?", userID, name).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", name, err)
	}
	return n
}

func asyncGuardFrameCount(frames []string, prefix string) int {
	n := 0
	for _, f := range frames {
		if strings.HasPrefix(f, prefix) {
			n++
		}
	}
	return n
}

// asyncGuardAwait drains c until it holds a command-result frame and the
// list-update frame the background command sends last, and returns every frame
// seen. It polls with a deadline; it never sleeps a fixed time.
func asyncGuardAwait(t *testing.T, c *sseClient) []string {
	t.Helper()
	var frames []string
	waitFor(t, "command-result and list-update frames", func() bool {
		frames = append(frames, drain(c)...)
		return asyncGuardFrameCount(frames, "event: command-result") >= 1 &&
			asyncGuardFrameCount(frames, "event: list-update") >= 1
	})
	return frames
}

func asyncGuardDecode(t *testing.T, body []byte) ParseResponse {
	t.Helper()
	var resp ParseResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	return resp
}

// No stream, X-Async: 1: the slow-path command runs inside the request and the
// reply is the response. Fails on the base: 202 "processing", reply never sent.
func TestParse_AsyncHeaderWithoutStream_AnswersSynchronously(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557001001")
	createListItem(t, server.db, userID, "Bread", "Bakery")
	calls := asyncGuardCommands(server)

	rr := asyncGuardPost(server, cookie, "remove Bread", "1")
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: with no live stream the answer must be in the response (body %s)", rr.Code, rr.Body.String())
	}
	resp := asyncGuardDecode(t, rr.Body.Bytes())
	if resp.Action != "remove" {
		t.Errorf("action = %q, want remove", resp.Action)
	}
	if len(resp.Removed) != 1 || resp.Removed[0].Name != "Bread" {
		t.Errorf("removed = %+v, want Bread", resp.Removed)
	}
	// The write happened before the handler returned: the reply and the change are one.
	if n := asyncGuardItemCount(t, server, userID, "Bread"); n != 0 {
		t.Errorf("Bread rows = %d after the response, want 0", n)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Errorf("parseCommand ran %d times, want exactly 1", got)
	}
}

// Positive: with a live stream the client gets 202 at once and the real answer
// arrives on the stream, exactly once. Passes before and after the fix.
func TestParse_AsyncHeaderWithStream_Returns202AndPushesResult(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557001002")
	hid := getUserHouseholdID(server.db, userID)
	createListItem(t, server.db, userID, "Bread", "Bakery")
	calls := asyncGuardCommands(server)
	stream := addSSEClient(server, hid, userID)

	rr := asyncGuardPost(server, cookie, "remove Bread", "1")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", rr.Code, rr.Body.String())
	}
	var ack map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &ack); err != nil {
		t.Fatalf("decoding 202 body: %v", err)
	}
	if ack["action"] != "processing" {
		t.Errorf("202 action = %v, want processing", ack["action"])
	}
	if _, ok := ack["items"].([]interface{}); !ok {
		t.Errorf("202 body keeps the ParseResponse shape: items = %v", ack["items"])
	}

	frames := asyncGuardAwait(t, stream)
	if n := asyncGuardFrameCount(frames, "event: command-result"); n != 1 {
		t.Fatalf("command-result frames = %d, want exactly 1 (frames %q)", n, frames)
	}
	for _, f := range frames {
		if !strings.HasPrefix(f, "event: command-result\ndata: ") {
			continue
		}
		data := strings.TrimSuffix(strings.TrimPrefix(f, "event: command-result\ndata: "), "\n\n")
		resp := asyncGuardDecode(t, []byte(data))
		if resp.Action != "remove" || len(resp.Removed) != 1 || resp.Removed[0].Name != "Bread" {
			t.Errorf("pushed result = %+v, want the remove of Bread", resp)
		}
	}
	if n := asyncGuardItemCount(t, server, userID, "Bread"); n != 0 {
		t.Errorf("Bread rows = %d after the result was pushed, want 0", n)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Errorf("parseCommand ran %d times, want exactly 1", got)
	}
}

// Cross-user: someone else's stream is no stream for this user. The request is
// answered synchronously and nothing reaches the other user's stream or list.
// Fails on the base: 202.
func TestParse_AsyncHeader_OtherUsersStreamDoesNotCount(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557001003")
	_, otherID := loginUser(t, server, "5557001004")
	otherStream := addSSEClient(server, getUserHouseholdID(server.db, otherID), otherID)
	createListItem(t, server.db, userID, "Bread", "Bakery")
	createListItem(t, server.db, otherID, "Bread", "Bakery")
	calls := asyncGuardCommands(server)

	rr := asyncGuardPost(server, cookie, "remove Bread", "1")
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: another user's stream must not count (body %s)", rr.Code, rr.Body.String())
	}
	resp := asyncGuardDecode(t, rr.Body.Bytes())
	if resp.Action != "remove" || len(resp.Removed) != 1 {
		t.Errorf("response = %+v, want the remove answered in the body", resp)
	}
	if n := asyncGuardItemCount(t, server, userID, "Bread"); n != 0 {
		t.Errorf("caller's Bread rows = %d, want 0", n)
	}
	if n := asyncGuardItemCount(t, server, otherID, "Bread"); n != 1 {
		t.Errorf("the other user's Bread rows = %d, want 1 (untouched)", n)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Errorf("parseCommand ran %d times, want exactly 1", got)
	}
	if n := asyncGuardFrameCount(drain(otherStream), "event: command-result"); n != 0 {
		t.Errorf("the other user's stream received %d command-result frames, want 0", n)
	}
}

// Two tabs: the request is async while any tab has a stream, and falls back to
// the synchronous answer once the last one closes. Fails on the base at the end.
func TestParse_AsyncHeader_FollowsTheLiveStreams(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557001005")
	hid := getUserHouseholdID(server.db, userID)
	createListItem(t, server.db, userID, "Bread", "Bakery")
	createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	createListItem(t, server.db, userID, "Eggs", "Dairy & Eggs")
	asyncGuardCommands(server)
	tabA := addSSEClient(server, hid, userID)
	tabB := addSSEClient(server, hid, userID)

	// Both tabs open: 202, and both tabs receive the result.
	rr := asyncGuardPost(server, cookie, "remove Bread", "1")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("both tabs open: status = %d, want 202", rr.Code)
	}
	asyncGuardAwait(t, tabA)
	asyncGuardAwait(t, tabB)

	// Tab A closes (what handleListStream's deferred Delete does): tab B still counts.
	server.sseClients.Delete(tabA)
	rr = asyncGuardPost(server, cookie, "remove Milk", "1")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("one tab still open: status = %d, want 202", rr.Code)
	}
	frames := asyncGuardAwait(t, tabB)
	if n := asyncGuardFrameCount(frames, "event: command-result"); n != 1 {
		t.Errorf("remaining tab got %d command-result frames, want 1", n)
	}
	if got := asyncGuardFrameCount(drain(tabA), "event: command-result"); got != 0 {
		t.Errorf("the closed tab was sent %d command-result frames, want 0", got)
	}

	// The last tab closes: the same header now gets the answer in the response.
	server.sseClients.Delete(tabB)
	rr = asyncGuardPost(server, cookie, "remove Eggs", "1")
	if rr.Code != http.StatusCreated {
		t.Fatalf("no tab open: status = %d, want 201 (body %s)", rr.Code, rr.Body.String())
	}
	resp := asyncGuardDecode(t, rr.Body.Bytes())
	if resp.Action != "remove" || len(resp.Removed) != 1 || resp.Removed[0].Name != "Eggs" {
		t.Errorf("response = %+v, want the remove of Eggs", resp)
	}
	if n := asyncGuardItemCount(t, server, userID, "Eggs"); n != 0 {
		t.Errorf("Eggs rows = %d after the response, want 0", n)
	}
}

// Guard: a stream alone does not make a request async. Only X-Async: 1 asks for it.
func TestParse_AsyncHeaderAbsent_WithStream_StaysSynchronous(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557001006")
	stream := addSSEClient(server, getUserHouseholdID(server.db, userID), userID)
	asyncGuardCommands(server)

	for _, header := range []string{"", "0", "true"} {
		createListItem(t, server.db, userID, "Bread", "Bakery")
		rr := asyncGuardPost(server, cookie, "remove Bread", header)
		if rr.Code != http.StatusCreated {
			t.Fatalf("X-Async %q: status = %d, want 201 (body %s)", header, rr.Code, rr.Body.String())
		}
		resp := asyncGuardDecode(t, rr.Body.Bytes())
		if resp.Action != "remove" {
			t.Errorf("X-Async %q: action = %q, want remove", header, resp.Action)
		}
	}
	if n := asyncGuardFrameCount(drain(stream), "event: command-result"); n != 0 {
		t.Errorf("synchronous requests pushed %d command-result frames, want 0", n)
	}
}

// Auth: the header never opens the endpoint. No session is 401, nothing runs.
func TestParse_AsyncHeader_NoSession_401(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5557001007")
	stream := addSSEClient(server, getUserHouseholdID(server.db, userID), userID)
	createListItem(t, server.db, userID, "Bread", "Bakery")
	calls := asyncGuardCommands(server)

	rr := asyncGuardPost(server, nil, "remove Bread", "1")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rr.Code)
	}
	if got := atomic.LoadInt32(calls); got != 0 {
		t.Errorf("parseCommand ran %d times for an unauthenticated request, want 0", got)
	}
	if n := asyncGuardItemCount(t, server, userID, "Bread"); n != 1 {
		t.Errorf("Bread rows = %d, want 1 (untouched)", n)
	}
	if got := drain(stream); len(got) != 0 {
		t.Errorf("an unauthenticated request pushed frames: %q", got)
	}
}

// Negative: the same command twice with no stream changes the list once. The
// second answer is a plain 201 that removes nothing and touches nothing else.
// Fails on the base: 202.
func TestParse_AsyncHeaderWithoutStream_RepeatedCommandDoesNotDuplicate(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557001008")
	createListItem(t, server.db, userID, "Bread", "Bakery")
	createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	calls := asyncGuardCommands(server)

	first := asyncGuardPost(server, cookie, "remove Bread", "1")
	second := asyncGuardPost(server, cookie, "remove Bread", "1")
	for i, rr := range []*httptest.ResponseRecorder{first, second} {
		if rr.Code != http.StatusCreated {
			t.Fatalf("request %d: status = %d, want 201 (body %s)", i+1, rr.Code, rr.Body.String())
		}
	}
	if n := len(asyncGuardDecode(t, first.Body.Bytes()).Removed); n != 1 {
		t.Errorf("first request removed %d items, want 1", n)
	}
	if n := len(asyncGuardDecode(t, second.Body.Bytes()).Removed); n != 0 {
		t.Errorf("repeat removed %d items, want 0", n)
	}
	if n := asyncGuardItemCount(t, server, userID, "Bread"); n != 0 {
		t.Errorf("Bread rows = %d, want 0", n)
	}
	if n := asyncGuardItemCount(t, server, userID, "Milk"); n != 1 {
		t.Errorf("Milk rows = %d, want 1 (untouched)", n)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Errorf("parseCommand ran %d times for two requests, want 2", got)
	}
}

// The real stream handler, not a stand-in: while the EventSource is open the
// command is async and the result arrives on it; after the connection drops the
// same request is answered in the response. Fails on the base at the last step.
func TestParse_AsyncHeader_RealStreamLifecycle(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557001009")
	createListItem(t, server.db, userID, "Bread", "Bakery")
	createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	asyncGuardCommands(server)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	streamReq := httptest.NewRequest("GET", "/api/list/stream", nil).WithContext(ctx)
	streamReq.AddCookie(cookie)
	w := newSyncWriter()
	done := make(chan struct{})
	go func() { server.handleListStream(w, streamReq); close(done) }()
	waitFor(t, "stream registration", func() bool { return countSSEClients(server) == 1 })

	rr := asyncGuardPost(server, cookie, "remove Bread", "1")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("stream open: status = %d, want 202 (body %s)", rr.Code, rr.Body.String())
	}
	waitFor(t, "result on the stream", func() bool {
		b := w.body()
		return strings.Contains(b, "event: command-result") && strings.Contains(b, "event: list-update")
	})

	// The network blips: the connection closes and the server unregisters it.
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stream handler did not return after the client disconnected")
	}
	if n := countSSEClients(server); n != 0 {
		t.Fatalf("%d clients still registered after the disconnect, want 0", n)
	}

	rr = asyncGuardPost(server, cookie, "remove Milk", "1")
	if rr.Code != http.StatusCreated {
		t.Fatalf("stream closed: status = %d, want 201 (body %s)", rr.Code, rr.Body.String())
	}
	resp := asyncGuardDecode(t, rr.Body.Bytes())
	if resp.Action != "remove" || len(resp.Removed) != 1 || resp.Removed[0].Name != "Milk" {
		t.Errorf("response = %+v, want the remove of Milk", resp)
	}
	if n := asyncGuardItemCount(t, server, userID, "Milk"); n != 0 {
		t.Errorf("Milk rows = %d after the response, want 0", n)
	}
}

// hasSSEClient matches on the user alone: any one of the user's streams counts, a
// housemate's or a stranger's never does, and a closed stream stops counting.
func TestParse_AsyncHeader_HasSSEClientMatchesTheUserOnly(t *testing.T) {
	s := &Server{}
	if s.hasSSEClient("u-a") {
		t.Fatal("no streams registered, hasSSEClient = true")
	}

	housemate := addSSEClient(s, 1, "u-b")
	if s.hasSSEClient("u-a") {
		t.Error("a housemate's stream counted for u-a")
	}
	if !s.hasSSEClient("u-b") {
		t.Error("u-b's own stream not found")
	}

	tab := addSSEClient(s, 1, "u-a")
	staleTab := addSSEClient(s, 0, "u-a") // household 0 on the connection: still u-a's tab
	if !s.hasSSEClient("u-a") {
		t.Error("u-a has two streams, hasSSEClient = false")
	}
	s.sseClients.Delete(tab)
	if !s.hasSSEClient("u-a") {
		t.Error("u-a still has one stream, hasSSEClient = false")
	}
	s.sseClients.Delete(staleTab)
	if s.hasSSEClient("u-a") {
		t.Error("u-a's streams are closed, hasSSEClient = true")
	}
	if !s.hasSSEClient("u-b") {
		t.Error("closing u-a's streams removed u-b's")
	}
	s.sseClients.Delete(housemate)
	if s.hasSSEClient("u-b") {
		t.Error("every stream closed, hasSSEClient = true")
	}
}

// Rate limit: the per-user parse limit (30 an hour) runs before X-Async is read,
// so the header cannot dodge it and the synchronous fallback is not unmetered.
// A user who has used the hour is refused with a stream (would be 202) and
// without one (would be 201), and nothing runs. Passes before and after the fix.
func TestParse_AsyncHeader_RateLimitStillApplies(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557001010")
	stream := addSSEClient(server, getUserHouseholdID(server.db, userID), userID)
	createListItem(t, server.db, userID, "Bread", "Bakery")
	calls := asyncGuardCommands(server)

	val, _ := server.parseLimiter.LoadOrStore(userID, &rateBucket{})
	bucket := val.(*rateBucket)
	bucket.mu.Lock()
	for i := 0; i < 30; i++ {
		bucket.times = append(bucket.times, time.Now().Add(-time.Duration(i)*time.Second))
	}
	bucket.mu.Unlock()

	for _, withStream := range []bool{true, false} {
		if !withStream {
			server.sseClients.Delete(stream)
		}
		rr := asyncGuardPost(server, cookie, "remove Bread", "1")
		if rr.Code != http.StatusTooManyRequests {
			t.Fatalf("stream open = %v: status = %d, want 429 (body %s)", withStream, rr.Code, rr.Body.String())
		}
	}
	if got := atomic.LoadInt32(calls); got != 0 {
		t.Errorf("parseCommand ran %d times for rate-limited requests, want 0", got)
	}
	if n := asyncGuardItemCount(t, server, userID, "Bread"); n != 1 {
		t.Errorf("Bread rows = %d, want 1 (untouched)", n)
	}
	if got := drain(stream); len(got) != 0 {
		t.Errorf("rate-limited requests pushed frames: %q", got)
	}
}
