package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// LST-9: when the parsers fail, Penny writes nothing she cannot stand behind, and
// POST /api/list/parse refuses text too long to be a message.
//
// Panel verdict 2026-12-02 (GO WITH CONDITIONS). The wording and the cap below are
// the panel's, not the first draft's: the strings are pinned exactly, the cap is
// 8000 characters (not bytes), and the failure reply says the list is unchanged.

const (
	l28RetryMessage   = "I couldn't do that just now. Your list is unchanged. Please try again in a minute."
	l28TooLongMessage = "That message is too long. Send it in smaller parts."
	l28MealMessage    = "I'd love to help with that! Try telling me the specific ingredients you need — like 'chicken, rice, broccoli, soy sauce'. I'll add them to your list right away!"
	l28CapChars       = 8000
)

// l28ParserDown makes both parsers fail and counts their calls.
func l28ParserDown(server *Server) (itemCalls, commandCalls *int32) {
	itemCalls, commandCalls = new(int32), new(int32)
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		atomic.AddInt32(itemCalls, 1)
		return nil, fmt.Errorf("provider unavailable")
	}
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		atomic.AddInt32(commandCalls, 1)
		return nil, fmt.Errorf("provider unavailable")
	}
	return itemCalls, commandCalls
}

// l28Post sends POST /api/list/parse with body. A nil cookie sends no session;
// asyncHeader "" leaves X-Async off.
func l28Post(server *Server, cookie *http.Cookie, body map[string]interface{}, asyncHeader string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/list/parse", bytes.NewReader(b))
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

func l28Text(text string) map[string]interface{} {
	return map[string]interface{}{"text": text}
}

// l28ListState is every list_items row, whole table, as one comparable line each.
// Each test has its own database, so this is the state of every household in it.
func l28ListState(t *testing.T, server *Server) []string {
	t.Helper()
	rows, err := server.db.Query("SELECT id, user_id, name, COALESCE(brand,''), quantity, checked, needs_enrichment FROM list_items ORDER BY id")
	if err != nil {
		t.Fatalf("reading list_items: %v", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id, qty, checked, enrich int
		var userID, name, brand string
		if err := rows.Scan(&id, &userID, &name, &brand, &qty, &checked, &enrich); err != nil {
			t.Fatalf("scanning list_items: %v", err)
		}
		out = append(out, fmt.Sprintf("%d|%s|%s|%s|%d|%d|%d", id, userID, name, brand, qty, checked, enrich))
	}
	return out
}

type l28Row struct {
	Name       string
	Enrichment int
}

// l28RowsOf is the caller's own rows, oldest first.
func l28RowsOf(t *testing.T, server *Server, userID string) []l28Row {
	t.Helper()
	rows, err := server.db.Query("SELECT name, needs_enrichment FROM list_items WHERE user_id = ? ORDER BY id", userID)
	if err != nil {
		t.Fatalf("reading list_items: %v", err)
	}
	defer rows.Close()
	out := []l28Row{}
	for rows.Next() {
		var r l28Row
		if err := rows.Scan(&r.Name, &r.Enrichment); err != nil {
			t.Fatalf("scanning list_items: %v", err)
		}
		out = append(out, r)
	}
	return out
}

// l28Reply decodes a command reply generically, so null and [] stay distinct.
func l28Reply(t *testing.T, body []byte) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decoding reply %s: %v", body, err)
	}
	return m
}

// l28AssertRetryReply checks the non-mutating shape of the failure reply: action
// "search", empty items and skipped (arrays, not null) and the panel's sentence.
func l28AssertRetryReply(t *testing.T, reply map[string]interface{}) {
	t.Helper()
	if reply["action"] != "search" {
		t.Errorf("action = %v, want search", reply["action"])
	}
	for _, key := range []string{"items", "skipped"} {
		arr, ok := reply[key].([]interface{})
		if !ok {
			t.Errorf("%s = %#v, want an empty array", key, reply[key])
		} else if len(arr) != 0 {
			t.Errorf("%s = %v, want empty", key, arr)
		}
	}
	if reply["message"] != l28RetryMessage {
		t.Errorf("message = %q, want %q", reply["message"], l28RetryMessage)
	}
	if added, _ := reply["added"].(float64); added != 0 {
		t.Errorf("added = %v, want 0", reply["added"])
	}
}

// l28AI stands in for the model provider. A fallback add starts a background
// re-enrichment that calls the model with the item's name; this keeps that call on
// the loopback, holds it until released, and so keeps needs_enrichment at 1 while
// a test reads it.
type l28AI struct {
	hit     chan struct{}
	release func()
}

func l28StubAI(t *testing.T, server *Server) *l28AI {
	t.Helper()
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	hit := make(chan struct{}, 16)
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hit <- struct{}{}:
		default:
		}
		<-gate
		w.WriteHeader(http.StatusInternalServerError)
	}))
	old := anthropicBaseURL
	anthropicBaseURL = srv.URL
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(func() {
		release()
		// Let the background retry make its last write before the database goes.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var n int
			if err := server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE needs_enrichment = 1").Scan(&n); err != nil || n == 0 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		srv.Close()
		anthropicBaseURL = old
	})
	return &l28AI{hit: hit, release: release}
}

// awaitHit waits until the background retry is inside its model call.
func (a *l28AI) awaitHit(t *testing.T) {
	t.Helper()
	select {
	case <-a.hit:
	case <-time.After(5 * time.Second):
		t.Fatal("the background re-enrichment never reached the model")
	}
}

// =============================================================================
// A failed parse does not write the sentence
// =============================================================================

// Negative: the command sentence is not a list item. Penny says nothing changed.
// A housemate's rows are exactly as they were: no new row, no rename.
// Fails on the base: one row named 'remove the bread' and "Added remove the bread to your list!".
func TestParse_ParserError_CommandTextNotAdded(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800101")
	_, memberID := loginUser(t, server, "5552800102")
	l28JoinHousehold(t, server, userID, memberID)
	createListItem(t, server.db, memberID, "bread", "Bakery & Deli")
	createListItem(t, server.db, memberID, "Milk", "Dairy & Eggs")
	createListItem(t, server.db, userID, "Eggs", "Dairy & Eggs")
	before := l28ListState(t, server)
	itemCalls, commandCalls := l28ParserDown(server)

	rr := l28Post(server, cookie, l28Text("remove the bread"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rr.Code, rr.Body.String())
	}
	l28AssertRetryReply(t, l28Reply(t, rr.Body.Bytes()))
	if after := l28ListState(t, server); !reflect.DeepEqual(before, after) {
		t.Errorf("the household list changed after a failed command:\nbefore %q\nafter  %q", before, after)
	}
	if got := atomic.LoadInt32(commandCalls); got != 1 {
		t.Errorf("command parser ran %d times, want 1", got)
	}
	if got := atomic.LoadInt32(itemCalls); got != 0 {
		t.Errorf("item parser ran %d times for a command, want 0", got)
	}
}

// Non-mutation with the named item on the list: it is still there, and the reply
// has the same shape. Fails on the base: a second row, 'remove the bread'.
func TestParse_ParserError_RemoveCommandKeepsTheItem(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800103")
	createListItem(t, server.db, userID, "bread", "Bakery & Deli")
	l28ParserDown(server)

	rr := l28Post(server, cookie, l28Text("remove the bread"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	l28AssertRetryReply(t, l28Reply(t, rr.Body.Bytes()))
	rows := l28RowsOf(t, server, userID)
	if len(rows) != 1 || rows[0].Name != "bread" {
		t.Errorf("rows = %+v, want exactly the original 'bread'", rows)
	}
}

// A multi-item message is not saved as one row. Fails on the base: one row.
func TestParse_ParserError_MultiItemTextNotAddedAsOneRow(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800104")
	l28ParserDown(server)

	rr := l28Post(server, cookie, l28Text("milk, eggs, bread and 2 lbs chicken"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	l28AssertRetryReply(t, l28Reply(t, rr.Body.Bytes()))
	if rows := l28RowsOf(t, server, userID); len(rows) != 0 {
		t.Errorf("rows = %+v, want none", rows)
	}
}

// Positive: one short plain item still survives an outage, flagged for a later retry.
func TestParse_ParserError_SingleShortItemStillAdded(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800105")
	l28ParserDown(server)
	ai := l28StubAI(t, server)

	rr := l28Post(server, cookie, l28Text("sunscreen"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	reply := l28Reply(t, rr.Body.Bytes())
	if reply["action"] != "add" {
		t.Errorf("action = %v, want add", reply["action"])
	}
	if reply["message"] != "Added sunscreen to your list!" {
		t.Errorf("message = %q, want %q", reply["message"], "Added sunscreen to your list!")
	}
	// The flag cannot clear before the retry's model call returns, and the stub holds it.
	rows := l28RowsOf(t, server, userID)
	if len(rows) != 1 || rows[0].Name != "sunscreen" || rows[0].Enrichment != 1 {
		t.Fatalf("rows = %+v, want one 'sunscreen' with needs_enrichment = 1", rows)
	}
	ai.awaitHit(t) // and the retry for it was started
}

// The name that is stored, and the one Penny names, are the cleaned text. Fails
// on the base: the row is named '<b>sunscreen</b>'.
func TestParse_ParserError_TaggedNameIsCleaned(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800106")
	l28ParserDown(server)
	l28StubAI(t, server)

	rr := l28Post(server, cookie, l28Text("<b>sunscreen</b>"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	reply := l28Reply(t, rr.Body.Bytes())
	msg, _ := reply["message"].(string)
	if msg != "Added sunscreen to your list!" || strings.ContainsAny(msg, "<>") {
		t.Errorf("message = %q, want %q with no tag in it", msg, "Added sunscreen to your list!")
	}
	rows := l28RowsOf(t, server, userID)
	if len(rows) != 1 || rows[0].Name != "sunscreen" {
		t.Errorf("rows = %+v, want one row named sunscreen", rows)
	}
}

// Nothing is left after the tags go, so nothing is written. Fails on the base: a row named '<b></b>'.
func TestParse_ParserError_NameEmptyAfterStrippingWritesNothing(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800107")
	l28ParserDown(server)

	rr := l28Post(server, cookie, l28Text("<b></b>"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	l28AssertRetryReply(t, l28Reply(t, rr.Body.Bytes()))
	if rows := l28RowsOf(t, server, userID); len(rows) != 0 {
		t.Errorf("rows = %+v, want none", rows)
	}
}

// Tags cannot hide a command from the gate: the name that would be stored is the
// text with its tags stripped, and that must still read as a plain item.
func TestParse_ParserError_TagsDoNotHideACommand(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800113")
	createListItem(t, server.db, userID, "bread", "Bakery & Deli")
	before := l28ListState(t, server)
	l28ParserDown(server)

	rr := l28Post(server, cookie, l28Text("<b>remove</b> the bread"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	l28AssertRetryReply(t, l28Reply(t, rr.Body.Bytes()))
	if after := l28ListState(t, server); !reflect.DeepEqual(before, after) {
		t.Errorf("the list changed:\nbefore %q\nafter  %q", before, after)
	}
}

// Boundary of the single-item gate: 60 bytes is added, 61 is not, a newline is not.
// The last two fail on the base.
func TestParse_ParserError_FallbackGateBoundary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		added bool
	}{
		{"sixty bytes", strings.Repeat("a", 60), true},
		{"sixty one bytes", strings.Repeat("a", 61), false},
		{"newline", "milk\neggs", false},
		{"comma", "milk,eggs", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newTestServer(t)
			cookie, userID := loginUser(t, server, "5552800108")
			l28ParserDown(server)
			l28StubAI(t, server)

			rr := l28Post(server, cookie, l28Text(tc.text), "")

			if rr.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201", rr.Code)
			}
			rows := l28RowsOf(t, server, userID)
			if tc.added && len(rows) != 1 {
				t.Errorf("rows = %+v, want the item added", rows)
			}
			if !tc.added {
				if len(rows) != 0 {
					t.Errorf("rows = %+v, want none", rows)
				}
				l28AssertRetryReply(t, l28Reply(t, rr.Body.Bytes()))
			}
		})
	}
}

// Idempotency: the same plain item twice, both parsers down, is one row, and the
// repeat is a normal reply.
func TestParse_ParserError_SingleItemTwice_OneRow(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800109")
	l28ParserDown(server)
	l28StubAI(t, server)

	first := l28Post(server, cookie, l28Text("sunscreen"), "")
	second := l28Post(server, cookie, l28Text("sunscreen"), "")

	for i, rr := range []*httptest.ResponseRecorder{first, second} {
		if rr.Code != http.StatusCreated {
			t.Errorf("request %d: status = %d, want 201 (body %s)", i+1, rr.Code, rr.Body.String())
		}
		if _, hasErr := l28Reply(t, rr.Body.Bytes())["error"]; hasErr {
			t.Errorf("request %d answered with an error: %s", i+1, rr.Body.String())
		}
	}
	rows := l28RowsOf(t, server, userID)
	if len(rows) != 1 || rows[0].Name != "sunscreen" {
		t.Errorf("rows = %+v, want exactly one 'sunscreen'", rows)
	}
}

// Known limit, pinned so it is not mistaken for a fix: a space-separated list has
// no comma or newline and is under 60 bytes, so the server gate cannot tell it from
// one item and writes it as one row. No server rule can, without the parser.
func TestParse_ParserError_SpaceSeparatedListIsStillOneRow(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800110")
	l28ParserDown(server)
	l28StubAI(t, server)

	rr := l28Post(server, cookie, l28Text("milk eggs bread"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	rows := l28RowsOf(t, server, userID)
	if len(rows) != 1 || rows[0].Name != "milk eggs bread" {
		t.Errorf("rows = %+v, want the one row 'milk eggs bread' (the known limit)", rows)
	}
}

// Guard (passes on the base): a meal request keeps its own reply and writes nothing.
func TestParse_ParserError_MealPhraseKeepsItsMessage(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800111")
	l28ParserDown(server)

	rr := l28Post(server, cookie, l28Text("dinner for 4"), "")

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	reply := l28Reply(t, rr.Body.Bytes())
	if reply["action"] != "search" || reply["message"] != l28MealMessage {
		t.Errorf("reply = action %v, message %q; want the unchanged meal reply", reply["action"], reply["message"])
	}
	if rows := l28RowsOf(t, server, userID); len(rows) != 0 {
		t.Errorf("rows = %+v, want none", rows)
	}
}

// Whole words in the gate: a grocery that merely contains a command or meal word
// is still one short plain item. 'jalapeno peppers' fails if the gate matches
// substrings; 'oatmeal' and 'cookies' fail on the base, which calls them meals.
func TestParse_ParserError_GroceryWithCommandSubstringStillAdded(t *testing.T) {
	for _, text := range []string{"jalapeno peppers", "oatmeal", "cookies", "Marketside salad"} {
		t.Run(text, func(t *testing.T) {
			server := newTestServer(t)
			cookie, userID := loginUser(t, server, "5552800112")
			l28ParserDown(server)
			ai := l28StubAI(t, server)

			rr := l28Post(server, cookie, l28Text(text), "")

			if rr.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201", rr.Code)
			}
			rows := l28RowsOf(t, server, userID)
			if len(rows) != 1 || rows[0].Name != text || rows[0].Enrichment != 1 {
				t.Fatalf("rows = %+v, want one %q with needs_enrichment = 1", rows, text)
			}
			ai.awaitHit(t)
		})
	}
}

// =============================================================================
// The same failure, answered over the stream
// =============================================================================

// l28Stream registers a live stream for userID, as GET /api/list/stream does.
func l28Stream(server *Server, userID string) *sseClient {
	c := &sseClient{householdID: getUserHouseholdID(server.db, userID), userID: userID, ch: make(chan []byte, 8)}
	server.sseClients.Store(c, struct{}{})
	return c
}

// l28AwaitCommandResult returns the first command-result frame's JSON.
func l28AwaitCommandResult(t *testing.T, c *sseClient) []byte {
	t.Helper()
	deadline := time.After(5 * time.Second)
	const prefix = "event: command-result\ndata: "
	for {
		select {
		case m := <-c.ch:
			if s := string(m); strings.HasPrefix(s, prefix) {
				return []byte(strings.TrimSuffix(strings.TrimPrefix(s, prefix), "\n\n"))
			}
		case <-deadline:
			t.Fatal("no command-result frame arrived on the stream")
		}
	}
}

// With a live stream the request is answered 202 and the real reply is pushed.
// The failure reply is the same one, and the list is untouched. Fails on the base:
// the pushed reply is "Added remove the bread to your list!" and a row exists.
func TestParse_ParserError_AsyncPathDoesNotWrite(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800121")
	createListItem(t, server.db, userID, "bread", "Bakery & Deli")
	before := l28ListState(t, server)
	l28ParserDown(server)
	stream := l28Stream(server, userID)

	rr := l28Post(server, cookie, l28Text("remove the bread"), "1")

	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", rr.Code, rr.Body.String())
	}
	l28AssertRetryReply(t, l28Reply(t, l28AwaitCommandResult(t, stream)))
	if after := l28ListState(t, server); !reflect.DeepEqual(before, after) {
		t.Errorf("the list changed after a failed command:\nbefore %q\nafter  %q", before, after)
	}
}

// =============================================================================
// Auth
// =============================================================================

func TestParse_Unauthenticated401(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552800131")
	itemCalls, commandCalls := l28ParserDown(server)

	rr := l28Post(server, nil, l28Text("sunscreen"), "")

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rr.Code)
	}
	if a, b := atomic.LoadInt32(itemCalls), atomic.LoadInt32(commandCalls); a != 0 || b != 0 {
		t.Errorf("parsers ran (%d, %d) for a request with no session", a, b)
	}
	if rows := l28RowsOf(t, server, userID); len(rows) != 0 {
		t.Errorf("rows = %+v, want none", rows)
	}
}

// =============================================================================
// The length cap: 8000 characters
// =============================================================================

func l28Chars(char string, n int) string { return strings.Repeat(char, n) }

func l28AssertTooLong(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", rr.Code, rr.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding 400 body %s: %v", rr.Body.String(), err)
	}
	if len(body) != 1 || body["error"] != l28TooLongMessage {
		t.Errorf("400 body = %v, want {\"error\": %q}", body, l28TooLongMessage)
	}
}

// One character over the cap is refused with the panel's sentence, before any
// parser runs. Fails on the base: both parsers are called.
func TestParse_TextTooLong400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800141")
	itemCalls, commandCalls := l28ParserDown(server)

	rr := l28Post(server, cookie, l28Text(l28Chars("a", l28CapChars+1)), "")

	l28AssertTooLong(t, rr)
	if a, b := atomic.LoadInt32(itemCalls), atomic.LoadInt32(commandCalls); a != 0 || b != 0 {
		t.Errorf("parsers ran (item %d, command %d) for over-long text, want neither", a, b)
	}
	if rows := l28RowsOf(t, server, userID); len(rows) != 0 {
		t.Errorf("rows = %+v, want none", rows)
	}
}

// The cap counts characters, not bytes: 8000 three-byte characters are 24000 bytes
// and are accepted; one more is refused. The second half fails on the base.
func TestParse_TextCapCountsCharactersNotBytes(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552800142")
	var calls int32
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		atomic.AddInt32(&calls, 1)
		return []ParsedItem{{Name: "Beef", Department: "Meat & Seafood", Quantity: 1}}, nil
	}
	atLimit := l28Chars("牛", l28CapChars)
	if utf8.RuneCountInString(atLimit) != l28CapChars || len(atLimit) != 3*l28CapChars {
		t.Fatalf("test text is %d characters and %d bytes", utf8.RuneCountInString(atLimit), len(atLimit))
	}

	rr := l28Post(server, cookie, l28Text(atLimit), "")
	if rr.Code == http.StatusBadRequest {
		t.Fatalf("%d characters (%d bytes) were refused: %s", l28CapChars, len(atLimit), rr.Body.String())
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("parser ran %d times for text at the limit, want 1", got)
	}

	over := l28Post(server, cookie, l28Text(atLimit+"牛"), "")
	l28AssertTooLong(t, over)
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("parser ran for text over the limit (calls = %d, want 1)", got)
	}
}

// The panel's two numbers: 3000 characters of pasted recipe is not refused; 8000
// ASCII characters are the most a message may hold.
func TestParse_TextAtLimitAccepted(t *testing.T) {
	recipe := strings.Repeat("2 cups flour, 1 tsp salt. ", 116)
	if n := utf8.RuneCountInString(recipe); n < 3000 {
		t.Fatalf("recipe text is only %d characters", n)
	}
	for name, text := range map[string]string{
		"3000 character recipe": recipe,
		"8000 characters":       l28Chars("a", l28CapChars),
	} {
		t.Run(name, func(t *testing.T) {
			server := newTestServer(t)
			cookie, _ := loginUser(t, server, "5552800143")
			var calls int32
			server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
				atomic.AddInt32(&calls, 1)
				return []ParsedItem{{Name: "Flour", Department: "Pantry & Dry Goods", Quantity: 1}}, nil
			}

			rr := l28Post(server, cookie, l28Text(text), "")

			if rr.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201 (body %.200s)", rr.Code, rr.Body.String())
			}
			if got := atomic.LoadInt32(&calls); got != 1 {
				t.Errorf("parser ran %d times, want 1", got)
			}
		})
	}
}

// The cap is trimmed text: spaces around a message at the limit do not count.
func TestParse_TextCapIgnoresSurroundingSpace(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552800144")
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		return []ParsedItem{{Name: "Milk", Quantity: 1}}, nil
	}

	rr := l28Post(server, cookie, l28Text("   "+l28Chars("a", l28CapChars)+"  \n"), "")

	if rr.Code == http.StatusBadRequest {
		t.Fatalf("text of %d characters with spaces around it was refused: %s", l28CapChars, rr.Body.String())
	}
}

// Auth comes first: over-long text without a session is 401, not 400.
func TestParse_TooLongText_NoSession401(t *testing.T) {
	server := newTestServer(t)
	loginUser(t, server, "5552800145")
	itemCalls, commandCalls := l28ParserDown(server)

	rr := l28Post(server, nil, l28Text(l28Chars("a", l28CapChars+1)), "")

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rr.Code)
	}
	if a, b := atomic.LoadInt32(itemCalls), atomic.LoadInt32(commandCalls); a != 0 || b != 0 {
		t.Errorf("parsers ran (%d, %d)", a, b)
	}
}

// The cap is checked before the image branch: over-long text sent with a photo is
// refused and the photo is never parsed. Fails on the base: the image parser runs.
func TestParse_TooLongTextWithImage_400(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552800146")
	itemCalls, commandCalls := l28ParserDown(server)

	rr := l28Post(server, cookie, map[string]interface{}{
		"text":   l28Chars("a", l28CapChars+1),
		"images": []string{"data:image/png;base64,AAAA"},
	}, "")

	l28AssertTooLong(t, rr)
	if a, b := atomic.LoadInt32(itemCalls), atomic.LoadInt32(commandCalls); a != 0 || b != 0 {
		t.Errorf("parsers ran (item %d, command %d), want neither", a, b)
	}
}

// The cap is checked before the swap branch too: text on a swap request is refused
// with the cap's sentence rather than reaching the swap handler.
func TestParse_TooLongTextWithSwap_400(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552800147")
	l28ParserDown(server)

	rr := l28Post(server, cookie, map[string]interface{}{
		"text":         l28Chars("a", l28CapChars+1),
		"swap_deal_id": 1,
		"swap_item_id": 1,
	}, "")

	l28AssertTooLong(t, rr)
}

// The cap is checked after the rate limit, so an over-long request still counts
// against the 30 an hour: sending oversize text is not a way round the limiter.
func TestParse_TooLongRequestsStillCountAgainstTheRateLimit(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552800148")
	l28ParserDown(server)
	long := l28Text(l28Chars("a", l28CapChars+1))

	for i := 0; i < 30; i++ {
		if rr := l28Post(server, cookie, long, ""); rr.Code != http.StatusBadRequest {
			t.Fatalf("request %d: status = %d, want 400", i+1, rr.Code)
		}
	}
	rr := l28Post(server, cookie, l28Text("milk"), "")

	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("31st request: status = %d, want 429", rr.Code)
	}
}

// The refusal logs how long the text was and never the text itself.
func TestParse_TooLongText_LogsLengthOnly(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552800149")
	l28ParserDown(server)
	text := "ZEBRAMARKER" + l28Chars("x", l28CapChars) // 8011 characters
	var rr *httptest.ResponseRecorder

	out := captureLog(func() { rr = l28Post(server, cookie, l28Text(text), "") })

	l28AssertTooLong(t, rr)
	if strings.Contains(out, "ZEBRAMARKER") || strings.Contains(out, "xxxxxxxx") {
		t.Errorf("the refusal logged the text: %.300s", out)
	}
	if !strings.Contains(out, fmt.Sprint(len(text))) {
		t.Errorf("the refusal did not log the length %d: %q", len(text), out)
	}
}

// The failed-parse branch logs the cause and never the user's sentence.
func TestParse_ParserError_LogsDoNotCarryTheText(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552800150")
	l28ParserDown(server)
	var rr *httptest.ResponseRecorder

	out := captureLog(func() { rr = l28Post(server, cookie, l28Text("remove the ZEBRAMARKER"), "") })

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	if strings.Contains(out, "falling back to raw add") {
		t.Errorf("log still says it fell back to a raw add although nothing was written: %q", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "command error") && strings.Contains(line, "ZEBRAMARKER") {
			t.Errorf("the command-error log line carries the user's text: %q", line)
		}
	}
}

// Negative: with both parsers down, an inflected command or meal request is not
// written as a list row. Fails on whole-word matching alone, which reads
// 'checked off eggs' and 'chicken recipes' as one plain item each.
func TestParse_ParserError_InflectedCommandOrMealWritesNothing(t *testing.T) {
	for i, text := range []string{"checked off eggs", "chicken recipes"} {
		t.Run(text, func(t *testing.T) {
			server := newTestServer(t)
			cookie, userID := loginUser(t, server, fmt.Sprintf("55528001%02d", 60+i))
			l28ParserDown(server)

			rr := l28Post(server, cookie, l28Text(text), "")

			if rr.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201 (body %s)", rr.Code, rr.Body.String())
			}
			if rows := l28RowsOf(t, server, userID); len(rows) != 0 {
				t.Errorf("rows = %+v, want none after a failed parse of %q", rows, text)
			}
		})
	}
}
