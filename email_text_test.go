package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Panel B, Item 1 (a): cleanInboundText keeps the message and drops reply
// history, forwarded header lines, quoted lines and signatures. One case per
// rule, A1-A8 as the panel lists them.

// a200 is a 200-character grocery list, one item per line.
func a200() string {
	var b strings.Builder
	for i := 0; b.Len() < 200; i++ {
		b.WriteString("milk and eggs and bread\n")
	}
	return strings.TrimSpace(b.String()[:200])
}

// history repeats line until it is about n characters long.
func history(line string, n int) string {
	return strings.Repeat(line+"\n", n/(len(line)+1)+1)
}

func TestCleanInboundText_PanelCases(t *testing.T) {
	list := a200()
	long := history("> Earlier message text that is not the list at all", 20000)
	plainHist := history("Earlier message text that is not the list at all", 20000)
	recipe := "Forwarded recipe:\n2 cups flour\n1 cup sugar\n3 eggs"

	cases := []struct {
		name, text, html, subject, want string
	}{
		{
			name:    "A1 On ... wrote: on one line",
			text:    list + "\n\nOn Tue, Dec 2, 2026 at 9:14 AM Pat <p@x.com> wrote:\n" + long,
			subject: "Re: list",
			want:    list,
		},
		{
			name:    "A1 history without quote marks",
			text:    list + "\n\nOn Tue, Dec 2, 2026 at 9:14 AM Pat <p@x.com> wrote:\n" + plainHist,
			subject: "Re: list",
			want:    list,
		},
		{
			name:    "A2 wrote: wrapped to the next line",
			text:    list + "\n\nOn Tue, Dec 2, 2026 at 9:14 AM Pat <p@x.com>\nwrote:\n" + plainHist,
			subject: "Re: list",
			want:    list,
		},
		{
			name:    "A2 wrote: two lines down",
			text:    list + "\n\nOn Tue, Dec 2, 2026 at 9:14 AM\nPat Smith <p@x.com>\nwrote:\n" + plainHist,
			subject: "Re: list",
			want:    list,
		},
		{
			name:    "A3 Outlook reply cut at From:",
			text:    list + "\n\nFrom: Pat <p@x.com>\nSent: Tuesday, December 2, 2026 9:14 AM\nTo: Bob\nSubject: list\n\n" + plainHist,
			subject: "Re: list",
			want:    list,
		},
		{
			name:    "A3 Outlook forward keeps content, drops header lines",
			text:    "see below\n\nFrom: Pat <p@x.com>\nSent: Tuesday, December 2, 2026 9:14 AM\nTo: Bob\nSubject: list\n\n" + recipe,
			subject: "FW: list",
			want:    "see below\n\n" + recipe,
		},
		{
			name:    "A3 forward subject is case-insensitive",
			text:    "From: Pat <p@x.com>\nDate: Tue, Dec 2, 2026\nSubject: list\n\n" + recipe,
			subject: "fwd: list",
			want:    recipe,
		},
		{
			name:    "Original Message line cuts",
			text:    list + "\n\n-----Original Message-----\n" + plainHist,
			subject: "Re: list",
			want:    list,
		},
		{
			name:    "Original Message any dash count, any case",
			text:    list + "\n-- original message --\n" + plainHist,
			subject: "Re: list",
			want:    list,
		},
		{
			name:    "A4 Gmail forward keeps the recipe",
			text:    "---------- Forwarded message ---------\nFrom: Pat <p@x.com>\nDate: Tue, Dec 2, 2026 at 9:14 AM\nSubject: recipe\nTo: <bob@example.com>\n\n" + recipe,
			subject: "Fwd: recipe",
			want:    recipe,
		},
		{
			name:    "A4 Gmail forward with a plain subject still keeps the recipe",
			text:    "---------- Forwarded message ---------\nFrom: Pat <p@x.com>\nDate: Tue, Dec 2, 2026 at 9:14 AM\nSubject: recipe\nTo: <bob@example.com>\n\n" + recipe,
			subject: "dinner",
			want:    recipe,
		},
		{
			name:    "A4 Apple Mail forward",
			text:    "Begin forwarded message:\n\nFrom: Pat <p@x.com>\nSubject: recipe\nDate: December 2, 2026\nTo: Bob\n\n" + recipe,
			subject: "Fwd: recipe",
			want:    recipe,
		},
		{
			name:    "A5 quoted lines dropped, 2 > 1 kept",
			text:    "milk\n> old line\n  > indented old line\n2 > 1 eggs\nbread",
			subject: "list",
			want:    "milk\n2 > 1 eggs\nbread",
		},
		{
			name:    "A6 signature cut, iPhone line dropped, --- milk kept",
			text:    "--- milk\neggs\nSent from my iPhone\n-- \nPat Smith\n555 Main St",
			subject: "list",
			want:    "--- milk\neggs",
		},
		{
			name:    "A6 other device lines",
			text:    "milk\nsent from my ipad\nSent from my Android\nGet Outlook for iOS",
			subject: "list",
			want:    "milk",
		},
		{
			name:    "A7 HTML-only email",
			html:    "<p>milk</p><p>eggs</p><style>p{}</style>",
			subject: "list",
			want:    "milk\neggs",
		},
		{
			name:    "A7 HTML drops script and head, decodes entities, breaks on br/li/div/tr/h",
			html:    "<html><head><title>T</title></head><body><script>x()</script><h1>List</h1>milk<br>eggs<br/>bread &amp; butter<br><ul><li>tea</li></ul><div>jam</div><table><tr><td>rice</td></tr></table></body></html>",
			subject: "list",
			want:    "List\nmilk\neggs\nbread & butter\ntea\njam\nrice",
		},
		{
			name:    "A7 text wins over HTML",
			text:    "milk",
			html:    "<p>eggs</p>",
			subject: "list",
			want:    "milk",
		},
		{
			name:    "normalize: CRLF, CR, NBSP, zero-width, trailing spaces, blank runs",
			text:    "milk  \r\n\r\n\r\n\r\neggs\u00a0and\u200bham\rbread\ufeff\u200c\u200d",
			subject: "list",
			want:    "milk\n\neggs andham\nbread",
		},
		{
			name:    "plain list is unchanged",
			text:    "milk\neggs\nOn sale: chips",
			subject: "list",
			want:    "milk\neggs\nOn sale: chips",
		},
		{
			name:    "From: alone is not reply history",
			text:    "From: the farm stand\nmilk\neggs\nbread\ncheese\nham",
			subject: "list",
			want:    "From: the farm stand\nmilk\neggs\nbread\ncheese\nham",
		},
		{
			name: "empty", want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := cleanInboundText(c.text, c.html, c.subject)
			if got != c.want {
				t.Errorf("cleanInboundText:\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// A8: 7,900 characters of list plus 4,000 of quoted history clean to the
// 7,900, which fits under the cap.
func TestCleanInboundText_A8_QuotedHistoryBringsItUnderTheCap(t *testing.T) {
	list := strings.TrimSpace(strings.Repeat("chicken thighs\n", 7900/15+1))[:7900]
	raw := list + "\n" + strings.TrimSpace(history("> quoted line from an older message", 4000))
	if utf8.RuneCountInString(raw) <= maxParseTextChars {
		t.Fatalf("setup: raw text should be over the cap, got %d", utf8.RuneCountInString(raw))
	}
	got := cleanInboundText(raw, "", "Re: list")
	if got != strings.TrimSpace(list) {
		t.Fatalf("cleaned text: got %d runes, want the %d-rune list", utf8.RuneCountInString(got), utf8.RuneCountInString(list))
	}
	if _, cut := cutInboundText(got); cut {
		t.Errorf("cleaned A8 text was cut")
	}
}

// Panel B, Item 1 (b): the first 8,000 runes, cut at a line boundary.
func TestCutInboundText_PanelCases(t *testing.T) {
	t.Run("B1 lines: at most 8000 runes, ends at a line end", func(t *testing.T) {
		in := strings.Repeat("item\n", 9000/5)
		got, cut := cutInboundText(in)
		if !cut {
			t.Fatal("cut = false, want true")
		}
		if n := utf8.RuneCountInString(got); n > maxParseTextChars || n < maxParseTextChars-5 {
			t.Errorf("runes = %d, want just under %d", n, maxParseTextChars)
		}
		if !strings.HasSuffix(got, "item\n") {
			t.Errorf("text does not end at a line end: %q", got[len(got)-10:])
		}
	})
	t.Run("B2 no newline, no space: exactly 8000 runes", func(t *testing.T) {
		in := strings.Repeat("é", 9000)
		got, cut := cutInboundText(in)
		if !cut || utf8.RuneCountInString(got) != maxParseTextChars {
			t.Errorf("cut=%v runes=%d, want true and %d", cut, utf8.RuneCountInString(got), maxParseTextChars)
		}
	})
	t.Run("B3 exactly 8000 runes: whole, not cut", func(t *testing.T) {
		in := strings.Repeat("é", maxParseTextChars)
		got, cut := cutInboundText(in)
		if cut || got != in {
			t.Errorf("cut=%v, want false and the text unchanged", cut)
		}
	})
	t.Run("no newline after rune 4000: cut after the last space", func(t *testing.T) {
		in := "a\n" + strings.Repeat("word ", 9000/5)
		got, cut := cutInboundText(in)
		if !cut || !strings.HasSuffix(got, "word ") || utf8.RuneCountInString(got) > maxParseTextChars {
			t.Errorf("cut=%v runes=%d suffix=%q", cut, utf8.RuneCountInString(got), got[len(got)-6:])
		}
	})
	t.Run("newline before rune 4000 only: space wins", func(t *testing.T) {
		in := strings.Repeat("x", 100) + "\n" + strings.Repeat("y", 7000) + " " + strings.Repeat("z", 3000)
		got, _ := cutInboundText(in)
		if want := 100 + 1 + 7000 + 1; utf8.RuneCountInString(got) != want {
			t.Errorf("runes = %d, want %d (after the space)", utf8.RuneCountInString(got), want)
		}
	})
	t.Run("newline at rune 5000 wins over a later space", func(t *testing.T) {
		in := strings.Repeat("x", 4999) + "\n" + strings.Repeat("y", 2000) + " " + strings.Repeat("z", 3000)
		got, _ := cutInboundText(in)
		if utf8.RuneCountInString(got) != 5000 || !strings.HasSuffix(got, "\n") {
			t.Errorf("runes = %d, want 5000 ending in a newline", utf8.RuneCountInString(got))
		}
	})
}

// Panel B, Item 1 (d) D4: the reply is withheld for auto-replies, bounces,
// list mail and anything whose headers do not parse.
func TestInboundReplyWithheldReason(t *testing.T) {
	base := "From: bob@example.com\nTo: penny@groflo.rallytasks.com\nSubject: groceries\nMessage-ID: <m1@mail.example>\n"
	env := `{"to":["penny@groflo.rallytasks.com"],"from":"bob@example.com"}`
	cases := []struct {
		name, headers, envelope, from string
		withheld                      bool
	}{
		{"ordinary mail", base, env, "bob@example.com", false},
		{"Auto-Submitted: no", base + "Auto-Submitted: no\n", env, "bob@example.com", false},
		{"Auto-Submitted: auto-replied", base + "Auto-Submitted: auto-replied\n", env, "bob@example.com", true},
		{"Auto-Submitted: auto-generated", base + "Auto-Submitted: auto-generated\n", env, "bob@example.com", true},
		{"Precedence: bulk", base + "Precedence: bulk\n", env, "bob@example.com", true},
		{"Precedence: junk", base + "Precedence: junk\n", env, "bob@example.com", true},
		{"Precedence: list", base + "Precedence: list\n", env, "bob@example.com", true},
		{"Precedence: auto_reply", base + "Precedence: Auto_Reply\n", env, "bob@example.com", true},
		{"Precedence: first-class", base + "Precedence: first-class\n", env, "bob@example.com", false},
		{"X-Auto-Response-Suppress: All", base + "X-Auto-Response-Suppress: All\n", env, "bob@example.com", true},
		{"X-Auto-Response-Suppress: AutoReply", base + "X-Auto-Response-Suppress: DR, AutoReply\n", env, "bob@example.com", true},
		{"X-Auto-Response-Suppress: OOF", base + "X-Auto-Response-Suppress: OOF\n", env, "bob@example.com", true},
		{"X-Auto-Response-Suppress: DR only", base + "X-Auto-Response-Suppress: DR\n", env, "bob@example.com", false},
		{"List-Id", base + "List-Id: <groceries.lists.example>\n", env, "bob@example.com", true},
		{"List-Unsubscribe", base + "List-Unsubscribe: <mailto:u@lists.example>\n", env, "bob@example.com", true},
		{"Return-Path <>", base + "Return-Path: <>\n", env, "bob@example.com", true},
		{"Return-Path set", base + "Return-Path: <bob@example.com>\n", env, "bob@example.com", false},
		{"headers missing", "", env, "bob@example.com", true},
		{"headers do not parse", "this is not a header block\n", env, "bob@example.com", true},
		{"envelope from empty", base, `{"to":["penny@groflo.rallytasks.com"],"from":""}`, "bob@example.com", true},
		{"envelope missing", base, "", "bob@example.com", true},
		{"mailer-daemon", base, env, "MAILER-DAEMON@example.com", true},
		{"postmaster", base, env, "postmaster@example.com", true},
		{"noreply", base, env, "noreply@example.com", true},
		{"no-reply", base, env, "no-reply@example.com", true},
		{"do-not-reply", base, env, "do-not-reply@example.com", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reason := inboundReplyWithheldReason(c.headers, c.envelope, c.from)
			if (reason != "") != c.withheld {
				t.Errorf("reason = %q, withheld want %v", reason, c.withheld)
			}
		})
	}
}

// Review hardening (Y5): htmlToText drops each non-content element by its
// own tag name, drops an unclosed script or style to the end, strips
// comments (Outlook conditional comments too) and inline display:none
// elements such as preheaders.
func TestHTMLToText_Hardening(t *testing.T) {
	cases := []struct{ name, html, want string }{
		{"mismatched close tag does not leak", "<p>milk</p><script>a</style>b</script><p>eggs</p>", "milk\neggs"},
		{"style holding a script close", "<style>x</script>y</style><p>milk</p>", "milk"},
		{"unclosed script drops to the end", "<p>milk</p><script>var junk = 1; <p>junk</p>", "milk"},
		{"unclosed style drops to the end", "<p>milk</p><style>p { color: red } junk", "milk"},
		{"noscript, template, title, textarea dropped", "<title>junk</title><noscript>junk</noscript><template>junk</template><textarea>junk</textarea><p>milk</p>", "milk"},
		{"head dropped", "<html><head><meta charset=utf-8><title>junk</title></head><body><p>milk</p></body></html>", "milk"},
		{"comment stripped", "<p>milk</p><!-- junk <p>junk</p> --><p>eggs</p>", "milk\neggs"},
		{"Outlook conditional comment stripped", "<!--[if mso]><p>junk</p><![endif]--><p>milk</p>", "milk"},
		{"display:none preheader dropped", `<div style="display:none;max-height:0">junk preheader</div><p>milk</p>`, "milk"},
		{"display: none with spaces and single quotes", `<span style='font-size:0; display : none'>junk</span><p>milk</p>`, "milk"},
		{"display:block kept", `<div style="display:block">milk</div>`, "milk"},
		{"case-insensitive tags", "<SCRIPT>junk</SCRIPT><P>milk</P>", "milk"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := cleanInboundText("", c.html, "list"); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
