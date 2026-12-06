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

// Panel B, Item 1: an inbound email still over the cap after cleaning is
// processed up to the cap and gets one reply. Every test here points SendGrid
// at the local stub (sendGridStub) and counts the requests.

// overCapList is a grocery list of n runes, one item per line.
func overCapList(n int) string {
	return strings.Repeat("item\n", n/5)
}

// longReplyFields is an authenticated email from addr with full raw headers
// (Message-ID msgID unless empty) plus extra header lines.
func longReplyFields(addr, text, msgID, extra string) map[string]string {
	f := authedEmailFor(addr, text, "")
	h := "From: " + addr + "\nTo: penny@groflo.rallytasks.com\nSubject: groceries\n"
	if msgID != "" {
		h += "Message-ID: " + msgID + "\n"
	}
	f["headers"] = h + extra
	return f
}

// replyServer is a test server with a SendGrid key, Bob as the user, a
// counting Milk parser and a SendGrid stub answering 202.
func replyServer(t *testing.T) (*Server, string, *int32, func() []sendGridCall) {
	t.Helper()
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	userID := gateUser(t, server)
	var parses int32
	server.parseItems = countingMilkParser(&parses)
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	snapshot := func() []sendGridCall {
		inboundReplies.Wait()
		mu.Lock()
		defer mu.Unlock()
		return append([]sendGridCall(nil), (*calls)...)
	}
	return server, userID, &parses, snapshot
}

func wantSends(t *testing.T, snapshot func() []sendGridCall, want int) []sendGridCall {
	t.Helper()
	got := snapshot()
	if len(got) != want {
		t.Fatalf("SendGrid requests = %d, want %d", len(got), want)
	}
	return got
}

func TestLongEmail_SendsOneReplyWithTheExactText(t *testing.T) {
	server, userID, _, snapshot := replyServer(t)

	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9000), "<long1@mail.example>", ""))
	calls := wantSends(t, snapshot, 1)

	if q := milkQuantity(t, server, userID); q != 1 {
		t.Errorf("milk quantity = %d, want 1 (items still added)", q)
	}
	var p struct {
		Personalizations []struct {
			To      []map[string]string `json:"to"`
			Cc      []map[string]string `json:"cc"`
			Bcc     []map[string]string `json:"bcc"`
			Subject string              `json:"subject"`
			Headers map[string]string   `json:"headers"`
		} `json:"personalizations"`
		From    map[string]string   `json:"from"`
		ReplyTo map[string]string   `json:"reply_to"`
		Content []map[string]string `json:"content"`
	}
	if err := json.Unmarshal(calls[0].body, &p); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if calls[0].auth != "Bearer SG.test-key" {
		t.Errorf("auth = %q", calls[0].auth)
	}
	if len(p.Personalizations) != 1 {
		t.Fatalf("personalizations = %d, want 1", len(p.Personalizations))
	}
	pz := p.Personalizations[0]
	if len(pz.To) != 1 || pz.To[0]["email"] != "bob@example.com" || len(pz.Cc) != 0 || len(pz.Bcc) != 0 {
		t.Errorf("recipients: to=%v cc=%v bcc=%v, want only bob@example.com", pz.To, pz.Cc, pz.Bcc)
	}
	if pz.Subject != "Penny read only part of your email" {
		t.Errorf("subject = %q", pz.Subject)
	}
	if p.From["email"] != "noreply@groflo.io" || p.From["name"] != "Groflo" {
		t.Errorf("from = %v", p.From)
	}
	if pz.Headers["Auto-Submitted"] != "auto-replied" {
		t.Errorf("Auto-Submitted = %q, want auto-replied", pz.Headers["Auto-Submitted"])
	}
	if pz.Headers["In-Reply-To"] != "<long1@mail.example>" || pz.Headers["References"] != "<long1@mail.example>" {
		t.Errorf("threading headers = %v", pz.Headers)
	}
	wantText := "Hi,\n\nYour email was too long for me to read all of it. I read the first part and added what I found to your list.\n\nTo add the rest, send it to me in a shorter email.\n\nOpen your list: https://groflo.rallytasks.com\n\nPenny"
	var text, html string
	for _, c := range p.Content {
		switch c["type"] {
		case "text/plain":
			text = c["value"]
		case "text/html":
			html = c["value"]
		}
	}
	if text != wantText {
		t.Errorf("text body:\n got %q\nwant %q", text, wantText)
	}
	for _, para := range []string{
		"<p>Hi,</p>",
		"<p>Your email was too long for me to read all of it. I read the first part and added what I found to your list.</p>",
		"<p>To add the rest, send it to me in a shorter email.</p>",
		`<p>Open your list: <a href="https://groflo.rallytasks.com">https://groflo.rallytasks.com</a></p>`,
		"<p>Penny</p>",
	} {
		if !strings.Contains(html, para) {
			t.Errorf("html body lacks %q: %s", para, html)
		}
	}

	var replied, lastReply *string
	server.db.QueryRow("SELECT CAST(replied_at AS TEXT) FROM inbound_emails WHERE user_id = ?", userID).Scan(&replied)
	server.db.QueryRow("SELECT CAST(last_email_reply_at AS TEXT) FROM users WHERE id = ?", userID).Scan(&lastReply)
	if replied == nil || lastReply == nil {
		t.Errorf("replied_at=%v last_email_reply_at=%v, want both set", replied, lastReply)
	}
}

// B1 and B2 through the handler: the parser gets the cut text.
func TestLongEmail_ParserGetsTheFirstPartCutAtALine(t *testing.T) {
	for _, c := range []struct {
		name, text string
		check      func(string) error
	}{
		{"B1 lines", overCapList(9000), func(s string) error {
			if utf8.RuneCountInString(s) > maxParseTextChars || !strings.HasSuffix(s, "item\n") {
				return fmt.Errorf("runes=%d, ends %q", utf8.RuneCountInString(s), s[len(s)-6:])
			}
			return nil
		}},
		{"B2 one long word", strings.Repeat("é", 9000), func(s string) error {
			if utf8.RuneCountInString(s) != maxParseTextChars {
				return fmt.Errorf("runes=%d, want %d", utf8.RuneCountInString(s), maxParseTextChars)
			}
			return nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			server, _, _, snapshot := replyServer(t)
			var got []string
			var mu sync.Mutex
			server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
				mu.Lock()
				got = append(got, text)
				mu.Unlock()
				return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
			}
			mustPost200(t, server, longReplyFields("bob@example.com", c.text, "<b@mail.example>", ""))
			wantSends(t, snapshot, 1)
			if len(got) != 1 {
				t.Fatalf("parser calls = %d, want 1", len(got))
			}
			if err := c.check(got[0]); err != nil {
				t.Error(err)
			}
		})
	}
}

// B3: exactly 8,000 runes is processed whole with no reply.
func TestLongEmail_AtCapNoReply(t *testing.T) {
	server, userID, parses, snapshot := replyServer(t)
	mustPost200(t, server, longReplyFields("bob@example.com", strings.Repeat("é", maxParseTextChars), "<b3@mail.example>", ""))
	wantSends(t, snapshot, 0)
	if atomic.LoadInt32(parses) != 1 || milkQuantity(t, server, userID) != 1 {
		t.Errorf("parses=%d milk=%d, want 1 and 1", atomic.LoadInt32(parses), milkQuantity(t, server, userID))
	}
}

// A8 through the handler: quoted history takes it over the raw cap, the
// cleaned text is under it, so the whole list is parsed and no reply goes out.
func TestLongEmail_A8_QuotedHistoryOverRawCapNoReply(t *testing.T) {
	server, _, _, snapshot := replyServer(t)
	list := strings.TrimSpace(strings.Repeat("chicken thighs\n", 7900/15+1))[:7900]
	raw := list + "\n" + history("> quoted line from an older message", 4000)
	var got string
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		got = text
		return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
	}
	mustPost200(t, server, longReplyFields("bob@example.com", raw, "<a8@mail.example>", ""))
	wantSends(t, snapshot, 0)
	if got != strings.TrimSpace(list) {
		t.Errorf("parser got %d runes, want the whole %d-rune list", utf8.RuneCountInString(got), utf8.RuneCountInString(list))
	}
}

func TestLongEmail_ShortEmailNoReply(t *testing.T) {
	server, userID, _, snapshot := replyServer(t)
	mustPost200(t, server, longReplyFields("bob@example.com", longEmailText("s"), "<short@mail.example>", ""))
	wantSends(t, snapshot, 0)
	if milkQuantity(t, server, userID) != 1 {
		t.Error("short email added nothing")
	}
}

// D1: the same message delivered twice sends one reply.
func TestLongEmail_SameMessageTwice_OneReply(t *testing.T) {
	server, userID, parses, snapshot := replyServer(t)
	f := longReplyFields("bob@example.com", overCapList(9000), "<twice@mail.example>", "")
	mustPost200(t, server, f)
	mustPost200(t, server, f)
	wantSends(t, snapshot, 1)
	if atomic.LoadInt32(parses) != 1 || milkQuantity(t, server, userID) != 1 {
		t.Errorf("parses=%d milk=%d, want 1 and 1", atomic.LoadInt32(parses), milkQuantity(t, server, userID))
	}
}

// D1: the same message delivered twice at once sends one reply.
func TestLongEmail_ConcurrentRedelivery_OneReply(t *testing.T) {
	server, userID, _, snapshot := replyServer(t)
	f := longReplyFields("bob@example.com", overCapList(9000), "<concurrent@mail.example>", "")
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			postInboundEmail(t, server, f)
		}()
	}
	wg.Wait()
	wantSends(t, snapshot, 1)
	if milkQuantity(t, server, userID) != 1 {
		t.Errorf("milk = %d, want 1", milkQuantity(t, server, userID))
	}
}

// D1: the reply is claimed per message even when two handlers reach the
// reply step for the same claim (the conditional UPDATE, not the INSERT,
// decides).
func TestLongEmail_ClaimReplyIsConditional(t *testing.T) {
	server, userID, _, _ := replyServer(t)
	if _, err := server.db.Exec("INSERT INTO inbound_emails (user_id, message_key) VALUES (?, ?)", userID, "<k@mail.example>"); err != nil {
		t.Fatal(err)
	}
	var wins int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if server.claimInboundReply(userID, "<k@mail.example>") {
				atomic.AddInt32(&wins, 1)
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("claims won = %d, want 1", wins)
	}
}

// D1: a parse failure releases the claim; the redelivery that succeeds
// sends the only reply.
func TestLongEmail_ParseFailureThenRedelivery_OneReply(t *testing.T) {
	server, userID, _, snapshot := replyServer(t)
	var n int32
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		if atomic.AddInt32(&n, 1) == 1 {
			return nil, fmt.Errorf("provider unavailable")
		}
		return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
	}
	f := longReplyFields("bob@example.com", overCapList(9000), "<retry@mail.example>", "")
	mustPost200(t, server, f)
	wantSends(t, snapshot, 0)
	mustPost200(t, server, f)
	mustPost200(t, server, f)
	wantSends(t, snapshot, 1)
	if milkQuantity(t, server, userID) != 1 {
		t.Errorf("milk = %d, want 1", milkQuantity(t, server, userID))
	}
}

// D2: two long emails in a row send one reply in 24 hours; the second still
// adds its items.
func TestLongEmail_TwoLongEmails_OneReplyPer24h(t *testing.T) {
	server, userID, _, snapshot := replyServer(t)
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9000), "<first@mail.example>", ""))
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9005), "<second@mail.example>", ""))
	wantSends(t, snapshot, 1)
	if q := milkQuantity(t, server, userID); q != 2 {
		t.Errorf("milk quantity = %d, want 2 (second email's items still added)", q)
	}
	// The withheld message is not marked replied (D1 rolled back with D2).
	var replied int
	server.db.QueryRow("SELECT COUNT(*) FROM inbound_emails WHERE user_id = ? AND replied_at IS NOT NULL", userID).Scan(&replied)
	if replied != 1 {
		t.Errorf("messages marked replied = %d, want 1", replied)
	}
}

// D2, positive: after 24 hours another long email gets a reply.
func TestLongEmail_ReplyAgainAfter24h(t *testing.T) {
	server, userID, _, snapshot := replyServer(t)
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9000), "<day1@mail.example>", ""))
	wantSends(t, snapshot, 1)
	if _, err := server.db.Exec("UPDATE users SET last_email_reply_at = NOW() - INTERVAL '25 hours' WHERE id = ?", userID); err != nil {
		t.Fatal(err)
	}
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9005), "<day2@mail.example>", ""))
	wantSends(t, snapshot, 2)
}

// D2 is per user: Alice's reply does not use Bob's.
func TestLongEmail_ReplyLimitIsPerUser(t *testing.T) {
	server, _, _, snapshot := replyServer(t)
	_, aliceID := loginUser(t, server, "5550007004")
	if _, err := server.db.Exec("UPDATE users SET email = ? WHERE id = ?", "alice@example.com", aliceID); err != nil {
		t.Fatal(err)
	}
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9000), "<pb@mail.example>", ""))
	mustPost200(t, server, longReplyFields("alice@example.com", overCapList(9000), "<pa@mail.example>", ""))
	calls := wantSends(t, snapshot, 2)
	seen := map[string]bool{}
	for _, c := range calls {
		for _, a := range []string{"bob@example.com", "alice@example.com"} {
			if bytes.Contains(c.body, []byte(a)) {
				seen[a] = true
			}
		}
	}
	if len(seen) != 2 {
		t.Errorf("replies went to %v, want one each to Bob and Alice", seen)
	}
}

// D4: each auto-reply, bounce and list header sends none; items are still added.
func TestLongEmail_AutoReplyAndBulkHeaders_NoReply(t *testing.T) {
	cases := []struct {
		name, extra, from, envelope string
		noHeaders                   bool
		rawHeaders                  string
	}{
		{name: "Auto-Submitted auto-replied", extra: "Auto-Submitted: auto-replied\n"},
		{name: "Auto-Submitted auto-generated", extra: "Auto-Submitted: auto-generated\n"},
		{name: "Precedence bulk", extra: "Precedence: bulk\n"},
		{name: "Precedence junk", extra: "Precedence: junk\n"},
		{name: "Precedence list", extra: "Precedence: list\n"},
		{name: "Precedence auto_reply", extra: "Precedence: auto_reply\n"},
		{name: "X-Auto-Response-Suppress All", extra: "X-Auto-Response-Suppress: All\n"},
		{name: "X-Auto-Response-Suppress AutoReply", extra: "X-Auto-Response-Suppress: AutoReply\n"},
		{name: "X-Auto-Response-Suppress OOF", extra: "X-Auto-Response-Suppress: OOF\n"},
		{name: "List-Id", extra: "List-Id: <groceries.lists.example>\n"},
		{name: "List-Unsubscribe", extra: "List-Unsubscribe: <mailto:u@lists.example>\n"},
		{name: "Return-Path <>", extra: "Return-Path: <>\n"},
		{name: "envelope from empty", envelope: `{"to":["penny@groflo.rallytasks.com"],"from":""}`},
		{name: "headers missing", noHeaders: true},
		{name: "headers do not parse", rawHeaders: "not a header block at all\n"},
		{name: "mailer-daemon", from: "mailer-daemon@example.com"},
		{name: "postmaster", from: "postmaster@example.com"},
		{name: "noreply", from: "noreply@example.com"},
		{name: "no-reply", from: "no-reply@example.com"},
		{name: "do-not-reply", from: "do-not-reply@example.com"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server, userID, _, snapshot := replyServer(t)
			addr := "bob@example.com"
			if c.from != "" {
				addr = c.from
				if _, err := server.db.Exec("UPDATE users SET email = ? WHERE id = ?", addr, userID); err != nil {
					t.Fatal(err)
				}
			}
			f := longReplyFields(addr, overCapList(9000), "<auto@mail.example>", c.extra)
			if c.envelope != "" {
				f["envelope"] = c.envelope
			}
			if c.noHeaders {
				delete(f, "headers")
			}
			if c.rawHeaders != "" {
				f["headers"] = c.rawHeaders
			}
			mustPost200(t, server, f)
			wantSends(t, snapshot, 0)
			if q := milkQuantity(t, server, userID); q != 1 {
				t.Errorf("milk quantity = %d, want 1 (items still added)", q)
			}
		})
	}
}

// D3: unauthenticated, unknown, ambiguous senders and a bad secret get
// nothing.
func TestLongEmail_RejectedSenders_NoReply(t *testing.T) {
	long := overCapList(9000)
	t.Run("unauthenticated", func(t *testing.T) {
		server, _, _, snapshot := replyServer(t)
		f := longReplyFields("bob@example.com", long, "<u@mail.example>", "")
		f["SPF"], f["dkim"] = "fail", "none"
		mustPost200(t, server, f)
		wantSends(t, snapshot, 0)
	})
	t.Run("unknown address", func(t *testing.T) {
		server, _, _, snapshot := replyServer(t)
		mustPost200(t, server, longReplyFields("stranger@example.com", long, "<s@mail.example>", ""))
		wantSends(t, snapshot, 0)
	})
	t.Run("address held by two users", func(t *testing.T) {
		server, _, _, snapshot := replyServer(t)
		_, secondID := loginUser(t, server, "5550007005")
		server.db.Exec("UPDATE users SET email = ? WHERE id = ?", "bob@example.com", secondID)
		mustPost200(t, server, longReplyFields("bob@example.com", long, "<two@mail.example>", ""))
		wantSends(t, snapshot, 0)
	})
	t.Run("invalid webhook secret", func(t *testing.T) {
		server, _, _, snapshot := replyServer(t)
		rr := postInboundEmailQuery(t, server, "secret=wrong", longReplyFields("bob@example.com", long, "<sec@mail.example>", ""))
		if rr.Code != http.StatusForbidden {
			t.Errorf("status = %d, want 403", rr.Code)
		}
		wantSends(t, snapshot, 0)
	})
}

// D5: nothing from the email reaches SendGrid.
func TestLongEmail_ReplyHoldsNoUserText(t *testing.T) {
	server, _, _, snapshot := replyServer(t)
	text := "ZZBODYMARKER\n" + overCapList(9000)
	f := longReplyFields("bob@example.com", text, "<marker@mail.example>", "")
	f["subject"] = "ZZMARKER"
	mustPost200(t, server, f)
	calls := wantSends(t, snapshot, 1)
	for _, m := range []string{"ZZMARKER", "ZZBODYMARKER", "item"} {
		if bytes.Contains(calls[0].body, []byte(m)) {
			t.Errorf("SendGrid payload holds %q from the email", m)
		}
	}
}

// D6: no SendGrid key sends none and still adds the items.
func TestLongEmail_NoSendGridKey_NoReplyItemsAdded(t *testing.T) {
	server, userID, _, snapshot := replyServer(t)
	server.config.SendGridAPIKey = ""
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9000), "<nokey@mail.example>", ""))
	wantSends(t, snapshot, 0)
	if q := milkQuantity(t, server, userID); q != 1 {
		t.Errorf("milk quantity = %d, want 1", q)
	}
	var marked int
	server.db.QueryRow("SELECT COUNT(*) FROM users WHERE id = ? AND last_email_reply_at IS NOT NULL", userID).Scan(&marked)
	if marked != 0 {
		t.Errorf("last_email_reply_at set with no key; a later reply would be blocked")
	}
}

// A message with no Message-ID (sha256 key) gets a reply with no threading
// headers.
func TestLongEmail_NoMessageID_NoThreadingHeaders(t *testing.T) {
	server, _, _, snapshot := replyServer(t)
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9000), "", ""))
	calls := wantSends(t, snapshot, 1)
	if bytes.Contains(calls[0].body, []byte("In-Reply-To")) || bytes.Contains(calls[0].body, []byte("References")) || bytes.Contains(calls[0].body, []byte("sha256:")) {
		t.Errorf("payload has threading headers for a hashed key: %s", calls[0].body)
	}
	if !bytes.Contains(calls[0].body, []byte(`"Auto-Submitted":"auto-replied"`)) {
		t.Errorf("payload lacks Auto-Submitted")
	}
}

// A Message-ID that could inject headers is not echoed.
func TestLongEmail_OddMessageID_NotEchoed(t *testing.T) {
	server, _, _, snapshot := replyServer(t)
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9000), "<a b@mail.example> ZZINJECT", ""))
	calls := wantSends(t, snapshot, 1)
	if bytes.Contains(calls[0].body, []byte("ZZINJECT")) || bytes.Contains(calls[0].body, []byte("In-Reply-To")) {
		t.Errorf("payload echoes an invalid Message-ID: %s", calls[0].body)
	}
}

// D1: a failed send is not retried, even on redelivery.
func TestLongEmail_FailedSendNotRetried(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	gateUser(t, server)
	var parses int32
	server.parseItems = countingMilkParser(&parses)
	calls, mu := sendGridStub(t, http.StatusInternalServerError, 0)
	f := longReplyFields("bob@example.com", overCapList(9000), "<fail@mail.example>", "")
	out := captureLog(func() {
		mustPost200(t, server, f)
		inboundReplies.Wait()
		mustPost200(t, server, f)
		inboundReplies.Wait()
	})
	mu.Lock()
	n := len(*calls)
	mu.Unlock()
	if n != 1 {
		t.Errorf("SendGrid requests = %d, want 1", n)
	}
	if !strings.Contains(out, "[email] reply failed for user") {
		t.Errorf("no failure log line: %s", out)
	}
	if strings.Contains(out, "bob@example.com") {
		t.Errorf("log holds the address: %s", out)
	}
}

// D7: a slow SendGrid does not hold up the webhook answer.
func TestLongEmail_SlowSendGridDoesNotDelayResponse(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	gateUser(t, server)
	var parses int32
	server.parseItems = countingMilkParser(&parses)
	calls, mu := sendGridStub(t, http.StatusAccepted, 1500*time.Millisecond)
	start := time.Now()
	mustPost200(t, server, longReplyFields("bob@example.com", overCapList(9000), "<slow@mail.example>", ""))
	if d := time.Since(start); d > time.Second {
		t.Errorf("webhook took %v, want the reply off the request path", d)
	}
	inboundReplies.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 {
		t.Errorf("SendGrid requests = %d, want 1", len(*calls))
	}
}

// D8: logs name the user id and the outcome, never the address, subject or text.
func TestLongEmail_LogsNoAddressSubjectOrText(t *testing.T) {
	server, _, _, snapshot := replyServer(t)
	f := longReplyFields("bob@example.com", "ZZLOGBODY\n"+overCapList(9000), "<log@mail.example>", "")
	f["subject"] = "ZZLOGSUBJECT"
	auto := longReplyFields("bob@example.com", "ZZLOGBODY\n"+overCapList(9001), "<log2@mail.example>", "Precedence: bulk\n")
	auto["subject"] = "ZZLOGSUBJECT"
	out := captureLog(func() {
		mustPost200(t, server, f)
		snapshot()
		mustPost200(t, server, auto)
		snapshot()
	})
	for _, s := range []string{"bob@example.com", "ZZLOGSUBJECT", "ZZLOGBODY"} {
		if strings.Contains(out, s) {
			t.Errorf("log holds %q: %s", s, out)
		}
	}
	for _, want := range []string{"[email] reply sent for user", "[email] reply withheld for user"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}
}

// Item 1 (a) step 1: an HTML-only email now adds its items.
func TestEmailWebhook_HTMLOnlyAddsItems(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var got string
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		got = text
		return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
	}
	f := authedEmailFor("bob@example.com", "", "<html@mail.example>")
	f["html"] = "<p>milk</p><p>eggs</p><style>p{}</style>"
	mustPost200(t, server, f)
	if got != "milk\neggs" {
		t.Errorf("parser got %q, want %q", got, "milk\neggs")
	}
	if milkQuantity(t, server, userID) != 1 {
		t.Error("HTML-only email added nothing")
	}
}

// The redelivery key uses the raw text: two emails whose raw text differs
// only in quoted history are two messages even though they clean the same.
func TestEmailWebhook_RedeliveryKeyUsesRawText(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var parses int32
	server.parseItems = countingMilkParser(&parses)
	mustPost200(t, server, authedEmailFor("bob@example.com", longEmailText("k")+"\n> old one", ""))
	mustPost200(t, server, authedEmailFor("bob@example.com", longEmailText("k")+"\n> old two", ""))
	if atomic.LoadInt32(&parses) != 2 || milkQuantity(t, server, userID) != 2 {
		t.Errorf("parses=%d milk=%d, want 2 and 2", atomic.LoadInt32(&parses), milkQuantity(t, server, userID))
	}
	want := inboundMessageKey("", "bob@example.com", "groceries", longEmailText("k")+"\n> old one", time.Now())
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM inbound_emails WHERE user_id = ? AND message_key = ?", userID, want).Scan(&n)
	if n != 1 {
		t.Errorf("no claim under the raw-text key")
	}
}

// W3 follow-up: an oversized attachment is logged as a count, never by name.
func TestEmailWebhook_OversizedAttachmentLogsCountNotFilename(t *testing.T) {
	server := newTestServer(t)
	gateUser(t, server)
	server.parseItems = parserReturnsMilk
	var buf bytes.Buffer
	w := buildMultipartEmail(t, &buf, "bob@example.com", "milk", map[string][]byte{
		"ZZSECRETNAME.jpg": makeJPEG(maxImageBytes + 1),
	})
	req := httptest.NewRequest("POST", emailWebhookPath, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	out := captureLog(func() {
		server.handleEmailWebhook(httptest.NewRecorder(), req)
	})
	if strings.Contains(out, "ZZSECRETNAME") {
		t.Errorf("log holds the attachment filename: %s", out)
	}
	if !strings.Contains(out, "skipped 1 oversized attachment") {
		t.Errorf("log lacks the skipped count: %s", out)
	}
}

// Schema: the two new columns exist and the migration is safe to re-run.
func TestInitDB_LongEmailReplyColumns(t *testing.T) {
	server := newTestServer(t)
	for _, c := range [][2]string{{"inbound_emails", "replied_at"}, {"users", "last_email_reply_at"}} {
		var n int
		server.db.QueryRow("SELECT COUNT(*) FROM information_schema.columns WHERE table_name = ? AND column_name = ?", c[0], c[1]).Scan(&n)
		if n != 1 {
			t.Errorf("%s.%s missing", c[0], c[1])
		}
	}
	addInboundReplyColumns(server.db)
	addInboundReplyColumns(server.db)
}

// The existing callers' payload is unchanged: one text/html part, no headers.
func TestSendTransactionalEmail_PayloadShapeUnchanged(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	if err := server.sendTransactionalEmail("brand@example.com", "Weekly digest", "<p>hi</p>"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := `{"content":[{"type":"text/html","value":"<p>hi</p>"}],"from":{"email":"noreply@groflo.io","name":"Groflo"},"personalizations":[{"subject":"Weekly digest","to":[{"email":"brand@example.com"}]}]}`
	if len(*calls) != 1 {
		t.Fatalf("requests = %d, want 1", len(*calls))
	}
	var got, exp interface{}
	if err := json.Unmarshal((*calls)[0].body, &got); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal([]byte(want), &exp)
	if !reflect.DeepEqual(got, exp) {
		t.Errorf("payload changed:\n got %s\nwant %s", (*calls)[0].body, want)
	}
}

// Review hardening (Y5): two different HTML-only emails with no Message-ID,
// same subject, same day, are two messages (keyed on the HTML body).
func TestEmailWebhook_HTMLOnlyNoMessageID_DistinctBodiesBothProcessed(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var parses int32
	server.parseItems = countingMilkParser(&parses)
	for _, body := range []string{"<p>milk</p><p>eggs</p>", "<p>milk</p><p>bread</p>"} {
		f := authedEmailFor("bob@example.com", "", "")
		f["html"] = body
		mustPost200(t, server, f)
	}
	if atomic.LoadInt32(&parses) != 2 || milkQuantity(t, server, userID) != 2 {
		t.Errorf("parses=%d milk=%d, want 2 and 2", atomic.LoadInt32(&parses), milkQuantity(t, server, userID))
	}
	// The same HTML-only email redelivered is still one message.
	f := authedEmailFor("bob@example.com", "", "")
	f["html"] = "<p>milk</p><p>eggs</p>"
	mustPost200(t, server, f)
	if atomic.LoadInt32(&parses) != 2 {
		t.Errorf("redelivery parsed again: parses=%d, want 2", atomic.LoadInt32(&parses))
	}
}

// With text present the key is unchanged: the raw text, not the HTML.
func TestEmailWebhook_TextPresent_KeyIgnoresHTML(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	server.parseItems = parserReturnsMilk
	f := authedEmailFor("bob@example.com", longEmailText("t"), "")
	f["html"] = "<p>different html</p>"
	mustPost200(t, server, f)
	want := inboundMessageKey("", "bob@example.com", "groceries", longEmailText("t"), time.Now())
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM inbound_emails WHERE user_id = ? AND message_key = ?", userID, want).Scan(&n)
	if n != 1 {
		t.Errorf("claim not under the raw-text key")
	}
}
