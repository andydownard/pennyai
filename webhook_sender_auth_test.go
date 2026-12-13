package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// postInboundEmail posts a urlencoded form to /api/email?secret=<test secret>.
func postInboundEmail(t *testing.T, server *Server, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return postInboundEmailQuery(t, server, "secret="+url.QueryEscape(testEmailWebhookSecret), fields)
}

func itemsFor(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ?", userID).Scan(&n); err != nil {
		t.Fatalf("count list_items: %v", err)
	}
	return n
}

func TestEmailWebhookSender_QuotedDisplayNameCannotImpersonate(t *testing.T) {
	server := newTestServer(t)
	bobID := gateUser(t, server)
	server.parseItems = parserMustNotRun(t)

	// Mallory's real mailbox is gmail.com, and her mail passes for gmail.com.
	// The display name quotes Bob's address.
	rr := postInboundEmail(t, server, map[string]string{
		"from":     `"Bob <bob@example.com>" <mallory@gmail.com>`,
		"text":     "milk",
		"SPF":      "pass",
		"dkim":     "{@gmail.com : pass}",
		"envelope": `{"to":["penny@groflo.rallytasks.com"],"from":"mallory@gmail.com"}`,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	if n := itemsFor(t, server, bobID); n != 0 {
		t.Errorf("items on Bob's list: got %d want 0", n)
	}
	if n := countItems(t, server); n != 0 {
		t.Errorf("list_items: got %d want 0", n)
	}
}

func TestEmailWebhookSender_NoSPFOrDKIM_Ignored(t *testing.T) {
	server := newTestServer(t)
	gateUser(t, server)
	server.parseItems = parserMustNotRun(t)

	rr := postInboundEmail(t, server, map[string]string{"from": "bob@example.com", "text": "milk"})
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	if n := countItems(t, server); n != 0 {
		t.Errorf("list_items: got %d want 0", n)
	}
}

func TestEmailWebhookSender_SPFPassButEnvelopeDomainDiffers_Ignored(t *testing.T) {
	server := newTestServer(t)
	gateUser(t, server)
	server.parseItems = parserMustNotRun(t)

	rr := postInboundEmail(t, server, map[string]string{
		"from":     "bob@example.com",
		"text":     "milk",
		"SPF":      "pass",
		"dkim":     "{@attacker.net : pass}",
		"envelope": `{"to":["penny@groflo.rallytasks.com"],"from":"x@attacker.net"}`,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	if n := countItems(t, server); n != 0 {
		t.Errorf("list_items: got %d want 0", n)
	}
}

func TestEmailWebhookSender_AlignedDKIMPass_Adds(t *testing.T) {
	server := newTestServer(t)
	bobID := gateUser(t, server)
	server.parseItems = parserReturnsMilk

	rr := postInboundEmail(t, server, map[string]string{
		"from":     "Bob <bob@example.com>",
		"text":     "milk",
		"SPF":      "fail",
		"dkim":     "{@example.com : pass}",
		"envelope": `{"to":["penny@groflo.rallytasks.com"],"from":"bounce@mailer.other.net"}`,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	if n := itemsFor(t, server, bobID); n != 1 {
		t.Errorf("items on Bob's list: got %d want 1", n)
	}
}

func TestEmailWebhookSender_SPFPassAlignedEnvelope_Adds(t *testing.T) {
	server := newTestServer(t)
	bobID := gateUser(t, server)
	server.parseItems = parserReturnsMilk

	rr := postInboundEmail(t, server, map[string]string{
		"from":     "bob@example.com",
		"text":     "milk",
		"SPF":      "pass",
		"dkim":     "none",
		"envelope": `{"to":["penny@groflo.rallytasks.com"],"from":"bob@example.com"}`,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	if n := itemsFor(t, server, bobID); n != 1 {
		t.Errorf("items on Bob's list: got %d want 1", n)
	}
}

func TestEmailWebhookSender_TwoUsersSameEmail_Ignored(t *testing.T) {
	server := newTestServer(t)
	firstID := gateUser(t, server)
	_, secondID := loginUser(t, server, "5550007002")
	if _, err := server.db.Exec("UPDATE users SET email = ? WHERE id = ?", "BOB@example.com", secondID); err != nil {
		t.Fatalf("set email: %v", err)
	}
	server.parseItems = parserMustNotRun(t)

	rr := postInboundEmail(t, server, bobAuthedFields("milk"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	if n := itemsFor(t, server, firstID); n != 0 {
		t.Errorf("items for first user: got %d want 0", n)
	}
	if n := itemsFor(t, server, secondID); n != 0 {
		t.Errorf("items for second user: got %d want 0", n)
	}
}

// Another household's member cannot write to Bob's list by mailing from
// their own authenticated address: items land only on the sender's list.
func TestEmailWebhookSender_OtherUserWritesOnlyOwnList(t *testing.T) {
	server := newTestServer(t)
	bobID := gateUser(t, server)
	_, aliceID := loginUser(t, server, "5550007003")
	if _, err := server.db.Exec("UPDATE users SET email = ? WHERE id = ?", "alice@other.org", aliceID); err != nil {
		t.Fatalf("set email: %v", err)
	}
	server.parseItems = parserReturnsMilk

	rr := doEmailRequest(server.handleEmailWebhook, "alice@other.org", "milk")
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	if n := itemsFor(t, server, aliceID); n != 1 {
		t.Errorf("items for Alice: got %d want 1", n)
	}
	if n := itemsFor(t, server, bobID); n != 0 {
		t.Errorf("items for Bob: got %d want 0", n)
	}
}

// Replaying the same authenticated email adds to the existing row's quantity
// (email dupes always add, see TestEmailDupe_AlwaysIncreasesQuantity); it
// never creates a second row.
func TestEmailWebhookSender_ReplayDoesNotDuplicateRows(t *testing.T) {
	server := newTestServer(t)
	bobID := gateUser(t, server)
	server.parseItems = parserReturnsMilk

	for i := 0; i < 2; i++ {
		if rr := postInboundEmail(t, server, bobAuthedFields("milk")); rr.Code != http.StatusOK {
			t.Fatalf("post %d: status %d", i, rr.Code)
		}
	}
	if n := itemsFor(t, server, bobID); n != 1 {
		t.Errorf("rows for Bob: got %d want 1", n)
	}
}

// Rejected requests sent twice write nothing either time.
func TestEmailWebhookSender_UnauthenticatedTwiceWritesNothing(t *testing.T) {
	server := newTestServer(t)
	gateUser(t, server)
	server.parseItems = parserMustNotRun(t)

	for i := 0; i < 2; i++ {
		postInboundEmail(t, server, map[string]string{"from": "bob@example.com", "text": "milk", "SPF": "softfail"})
	}
	if n := countItems(t, server); n != 0 {
		t.Errorf("list_items: got %d want 0", n)
	}
}

func TestInboundSenderAuthenticated_Table(t *testing.T) {
	env := func(from string) string {
		return `{"to":["penny@groflo.rallytasks.com"],"from":"` + from + `"}`
	}
	cases := []struct {
		name                      string
		from, spf, dkim, envelope string
		want                      bool
	}{
		{"all fields missing", "bob@example.com", "", "", "", false},
		{"empty from", "", "pass", "{@example.com : pass}", env("bob@example.com"), false},
		{"aligned dkim pass", "bob@example.com", "", "{@example.com : pass}", "", true},
		{"dkim pass with spaces trimmed", "bob@example.com", "", "  { @example.com :  pass } ", "", true},
		{"dkim fail", "bob@example.com", "", "{@example.com : fail}", "", false},
		{"dkim none", "bob@example.com", "", "none", "", false},
		{"dkim pass for another domain", "bob@example.com", "", "{@gmail.com : pass}", "", false},
		{"dkim pass among several entries", "bob@example.com", "", "{@mailer.net : pass, @example.com : pass}", "", true},
		{"dkim aligned entry fails, other passes", "bob@example.com", "", "{@example.com : fail, @mailer.net : pass}", "", false},
		{"dkim parent domain of from subdomain", "bob@mail.example.com", "", "{@example.com : pass}", "", true},
		{"dkim subdomain of from domain does not align", "bob@example.com", "", "{@mail.example.com : pass}", "", false},
		{"dkim lookalike suffix does not align", "bob@example.com", "", "{@badexample.com : pass}", "", false},
		{"dkim bare tld does not align", "bob@example.com", "", "{@com : pass}", "", false},
		{"dkim mixed case domain", "bob@example.com", "", "{@Example.COM : PASS}", "", true},
		{"spf pass with aligned envelope", "bob@example.com", "pass", "", env("bob@example.com"), true},
		{"spf PASS uppercase", "bob@example.com", " PASS ", "", env("bob@example.com"), true},
		{"spf pass envelope mixed case domain", "bob@example.com", "pass", "", env("Bounce@EXAMPLE.com"), true},
		{"spf pass envelope other domain", "bob@example.com", "pass", "", env("x@attacker.net"), false},
		{"spf pass envelope subdomain", "bob@example.com", "pass", "", env("x@mail.example.com"), false},
		{"spf softfail aligned envelope", "bob@example.com", "softfail", "", env("bob@example.com"), false},
		{"spf neutral", "bob@example.com", "neutral", "", env("bob@example.com"), false},
		{"spf pass no envelope", "bob@example.com", "pass", "", "", false},
		{"spf pass malformed envelope json", "bob@example.com", "pass", "", `{"from":`, false},
		{"spf pass envelope without from", "bob@example.com", "pass", "", `{"to":["penny@groflo.rallytasks.com"]}`, false},
		{"spf pass envelope from not an address", "bob@example.com", "pass", "", env("nobody"), false},
		{"from without domain", "bob", "pass", "{@example.com : pass}", env("bob"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := inboundSenderAuthenticated(c.from, c.spf, c.dkim, c.envelope); got != c.want {
				t.Errorf("inboundSenderAuthenticated(%q, %q, %q, %q) = %v want %v", c.from, c.spf, c.dkim, c.envelope, got, c.want)
			}
		})
	}
}

func TestExtractEmail_StrictParsing(t *testing.T) {
	cases := []struct{ in, want string }{
		{`"Bob <bob@example.com>" <mallory@gmail.com>`, "mallory@gmail.com"},
		{"Bob <bob@example.com>", "bob@example.com"},
		{"  BOB@Example.COM ", "bob@example.com"},
		{"<bob@example.com>", "bob@example.com"},
		{"garbage", ""},
		{"", ""},
		{"Bob <bob@example.com", ""},
		{"bob@example.com, eve@example.com", ""},
	}
	for _, c := range cases {
		if got := extractEmail(c.in); got != c.want {
			t.Errorf("extractEmail(%q) = %q want %q", c.in, got, c.want)
		}
	}
}

// A display name ParseAddress cannot read (an RFC 2047 charset it does not
// know, or an unquoted comma) must not drop the mail: the address in the
// final <...> is still taken, while lists and stray brackets still fail.
func TestExtractEmail_UnparseableDisplayNameFallsBackToAngleAddr(t *testing.T) {
	cases := []struct{ in, want string }{
		{"=?windows-1252?q?M=FCller_Hans?= <hans@example.com>", "hans@example.com"},
		{"=?iso-2022-jp?B?GyRCJUYlOSVIGyhC?= <Taro@Example.jp>", "taro@example.jp"},
		{"Müller, Hans <h@x.com>", "h@x.com"},
		{"Müller, Hans <not an address>", ""},
		{"Bob <bob@example.com>, Eve <eve@example.com>", ""},
		{"Müller, Hans <h@x.com> trailing", ""},
		{"Müller, Hans <<h@x.com>", ""},
		// Only a display-name failure is recovered: malformed headers stay "".
		{`"Bob <bob@example.com>`, ""},
		{`"Bob, Jr <bob@example.com>`, ""},
		{"Bob (comment <bob@example.com>", ""},
		{"Bob; <bob@example.com>", ""},
		{`Bob\ <bob@example.com>`, ""},
		{"Bob: <bob@example.com>", ""},
		{"Bob\x00 <bob@example.com>", ""},
		{"Bob <bob@example.com>>", ""},
		{"Bob <bob@@example.com>", ""},
		{", <bob@example.com>", "bob@example.com"},
	}
	for _, c := range cases {
		if got := extractEmail(c.in); got != c.want {
			t.Errorf("extractEmail(%q) = %q want %q", c.in, got, c.want)
		}
	}
}
