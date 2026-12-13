package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Legal-page truth tests (lane L22-copy-truth, OPS-3).
//
// The Terms of Service promised an in-app wallet and a Stripe cash-out, and
// the Privacy Policy said Stripe pays shoppers. Neither exists: a rebate is
// paid when an admin marks it issued (handleAdminPayouts), and Stripe only
// takes deposits from brands. These pages are the owner's legal text, so the
// tests below also pin every block the lane did not mean to change, and no
// payout method or cadence is named until the owner picks one.
//
// Both handlers are read-only HTML: no database, session or server is needed.

// legalTruthPage is one of the two served legal pages.
type legalTruthPage struct {
	name    string
	path    string
	h1      string
	handler http.HandlerFunc
	golden  []string
}

func legalTruthPages() []legalTruthPage {
	return []legalTruthPage{
		{"privacy", "/privacy", "Privacy Policy", handlePrivacyPolicy, legalTruthGoldenPrivacy},
		{"terms", "/terms", "Terms of Service", handleTerms, legalTruthGoldenTerms},
	}
}

func legalTruthGet(t *testing.T, p legalTruthPage) (code int, contentType, body string) {
	t.Helper()
	rr := httptest.NewRecorder()
	p.handler(rr, httptest.NewRequest(http.MethodGet, p.path, nil))
	return rr.Code, rr.Header().Get("Content-Type"), rr.Body.String()
}

func legalTruthBodyOf(t *testing.T, name string) string {
	t.Helper()
	for _, p := range legalTruthPages() {
		if p.name == name {
			_, _, body := legalTruthGet(t, p)
			return body
		}
	}
	t.Fatalf("no legal page named %q", name)
	return ""
}

// legalTruthBlockRE finds every h1, h2, p and li block, tags included.
var legalTruthBlockRE = regexp.MustCompile(`(?s)<(h1|h2|p|li)(?:\s[^>]*)?>.*?</(h1|h2|p|li)>`)

// legalTruthEffectiveRE finds the "Effective:" date in the form "Month D, YYYY".
var legalTruthEffectiveRE = regexp.MustCompile(`Effective: ([A-Z][a-z]+ \d{1,2}, \d{4})`)

func legalTruthBlocks(body string) []string {
	var out []string
	for _, m := range legalTruthBlockRE.FindAllStringSubmatch(body, -1) {
		if m[1] == m[2] {
			out = append(out, m[0])
		}
	}
	return out
}

// legalTruthSection returns the HTML of numbered section n, from its <h2> up
// to the next <h2> (or the end of the page).
func legalTruthSection(t *testing.T, body string, n int) string {
	t.Helper()
	open := fmt.Sprintf("<h2>%d. ", n)
	start := strings.Index(body, open)
	if start < 0 {
		t.Fatalf("section %d not found", n)
	}
	rest := body[start+len("<h2>"):]
	if end := strings.Index(rest, "<h2>"); end >= 0 {
		return body[start : start+len("<h2>")+end]
	}
	return body[start:]
}

// legalTruthGolden* list every h1, h2, p and li block of each page, in order.
// The Effective date is written as DATE: TestLegalPages_EffectiveDate owns it.
// Two blocks differ from the text served before the lane and nothing else
// does: the Stripe bullet in Privacy section 4 and the second paragraph of
// Terms section 5. When the owner edits legal text on purpose, update this list
// in the same commit, and the marketing mirror (marketing/src/pages).
var legalTruthGoldenPrivacy = []string{
	`<h1>Privacy Policy</h1>`,
	`<p class="updated">Effective: DATE</p>`,
	`<p>Groflo, Inc. ("Groflo," "we," "us," or "our") makes a shared shopping list app, with Penny, our AI assistant. This policy tells you what we collect, how we use it, and what you control. We wrote it in plain English and we mean it.</p>`,
	`<h2>1. Account and the Rally ecosystem</h2>`,
	`<p>Your Groflo account is part of the <strong>Rally ecosystem</strong>, a shared identity layer that lets one Rally login work across Groflo and other Rally apps. <strong>Your account is shared. Your shopping list is not.</strong> Other Rally apps cannot read your list, your dietary preferences, your household, or your messages with Penny.</p>`,
	`<p>When you create a Groflo account we record your email and display name as provided by Rally sign-in.</p>`,
	`<h2>2. Texting</h2>`,
	`<p>Groflo does not send or receive text messages and does not collect phone numbers.</p>`,
	`<h2>3. Information we collect</h2>`,
	`<li><strong>Email and name</strong> — used to identify your account and to address you in the app.</li>`,
	`<li><strong>Shopping list data</strong> — items you add by app or email, your edits, and your check-offs.</li>`,
	`<li><strong>Household relationships</strong> — who you share lists with.</li>`,
	`<li><strong>Brand preferences and dietary attributes</strong> — saved when you correct Penny or set them in Settings.</li>`,
	`<li><strong>Receipts you upload</strong> — to verify swap rebates. We extract the line items and store the parsed data; the original image is deleted within 30 days.</li>`,
	`<li><strong>Usage data</strong> — page views, feature usage, and error reports, used to keep Penny working.</li>`,
	`<h2>4. Service providers</h2>`,
	`<p>We share the minimum data needed with the providers who run the service. Each provider sees only the slice of data they need.</p>`,
	`<li><strong>Anthropic</strong> — runs the AI that turns your messages into list items. Your messages are sent for processing. Anthropic does not train its models on your data.</li>`,
	`<li><strong>Stripe</strong> — processes payments from brand partners. Stripe is also the payments backbone for the Rally ecosystem.</li>`,
	`<li><strong>Railway</strong> — hosts the Groflo backend.</li>`,
	`<li><strong>Clerk</strong> — runs Rally sign-in.</li>`,
	`<li><strong>SendGrid</strong> — sends transactional emails (for example, invitations and receipts), and receives the emails you forward to Penny so she can add their items to your list.</li>`,
	`<li><strong>Google and OpenAI</strong> — backup services that read your messages and receipt photos only when Anthropic is unavailable, to turn them into list items. Google also suggests addresses as you type one.</li>`,
	`<li><strong>Photos</strong> — a photo you add (of a list, a recipe or a receipt) goes to Anthropic, or to Google or OpenAI as backup, to read the items in it. Receipt photos are also checked for signs of editing before a rebate is paid; a receipt that fails the check earns no rebate.</li>`,
	`<li><strong>PostHog</strong> — product analytics: the names of events such as adding items, sharing a list, or accepting or declining a swap, with counts and how something was shared, tied to your Groflo account ID. PostHog also records the page address and browser type with each event. It never receives money amounts, brand names or deals, and it does not record page views or clicks on its own. Used to improve the app.</li>`,
	`<li><strong>Sentry</strong> — error reports from the app, so we can fix crashes.</li>`,
	`<p>We do not use Google Analytics or advertising trackers.</p>`,
	`<h2>5. How we use your data</h2>`,
	`<li>To verify your identity and keep your account secure.</li>`,
	`<li>To organize your list, learn your brand preferences, and respect your dietary attributes.</li>`,
	`<li>To pay you brand swap rebates you have earned.</li>`,
	`<li>To improve Penny — but only with anonymized, aggregated data, never your individual list.</li>`,
	`<h2>6. Brand partners and rebates</h2>`,
	`<p>Groflo is free for shoppers because brands pay to suggest products on your list. Suggestions are always labeled. Brand partners <strong>never</strong> see your name, your email, your address, or your individual list. They see aggregated, anonymized statistics about how often their products are chosen across the whole Groflo population.</p>`,
	`<h2>7. Data retention</h2>`,
	`<p>We keep your account data while your account is active. You can delete individual list items at any time in the app.</p>`,
	`<p>You can delete your account in the app: open Settings and tap Delete my account. You are signed out everywhere and taken out of your household right away, and rebates not yet paid to you are canceled. Within 30 days we delete your personal data. We keep only what brand billing and the law require, with your name and email removed: the records of swaps, rebates and payouts and, for each receipt that proved a purchase, its store, date and matching lines and a fingerprint of its photo, so it cannot be used twice. Deleting your Groflo account does not delete your Rally sign-in, which other Rally apps use.</p>`,
	`<h2>8. Security</h2>`,
	`<p>We protect your data with encrypted connections (TLS), HttpOnly session cookies, and industry-standard server hardening. We do not store payment card numbers; Stripe does.</p>`,
	`<h2>9. Your rights</h2>`,
	`<p>You have the right to access, correct, export, or delete your personal data at any time. To get a copy of your data, open Settings and tap Download my data. We prepare a file with your profile and settings, your list and its history, saved lists, shopping trips, swaps, rebates, payouts, redeemed points, receipt details, what Penny has learned about you and the feedback you sent. The download link works for 24 hours. To delete your account, open Settings and tap Delete my account. California residents have additional rights under the CCPA, including the right not to be discriminated against for exercising those rights. We do not sell or share personal information as those terms are defined under the CCPA. To exercise any other right, or if you cannot sign in, email <a href="mailto:privacy@groflo.io">privacy@groflo.io</a>.</p>`,
	`<h2>10. Children</h2>`,
	`<p>Groflo is not for children under 13 and we do not knowingly collect data from children under 13.</p>`,
	`<h2>11. Changes</h2>`,
	`<p>When we make material changes to this policy we will notify you by email or by an in-app notice before the changes take effect. The "Effective" date at the top of this page always reflects the current version.</p>`,
	`<h2>12. Contact</h2>`,
	`<p>Questions or requests: <a href="mailto:privacy@groflo.io">privacy@groflo.io</a>.</p>`,
}

var legalTruthGoldenTerms = []string{
	`<h1>Terms of Service</h1>`,
	`<p class="updated">Effective: DATE</p>`,
	`<p>These terms cover your use of <strong>Groflo</strong>, the shared shopping list service operated by Groflo, Inc., and your conversations with <strong>Penny</strong>, our AI assistant. Read them. By using Groflo you accept them.</p>`,
	`<h2>1. The service</h2>`,
	`<p>Groflo lets you and your household share a single shopping list. You can add items by typing in the app or by emailing Penny. Penny uses AI to organize your list, learn your brand preferences, and surface savings.</p>`,
	`<h2>2. Your account and the Rally ecosystem</h2>`,
	`<p>Your Groflo account is part of the Rally ecosystem. One Rally login works across Groflo and other Rally apps. Your shopping list, household, dietary preferences, and messages with Penny are private to Groflo and are not shared with other Rally apps.</p>`,
	`<p>You are responsible for keeping your account credentials secure. Tell us right away if you think someone else has access to your account.</p>`,
	`<h2>3. No texting</h2>`,
	`<p>Groflo does not send or receive text messages. For help, email <a href="mailto:support@groflo.io">support@groflo.io</a>.</p>`,
	`<h2>4. Your content</h2>`,
	`<p>You own your shopping list, your household, and the messages you send Penny. You give Groflo a limited license to store and display that content as needed to run the service. We will never sell your individual content.</p>`,
	`<h2>5. Brand suggestions and swap rebates</h2>`,
	`<p>Groflo is free because brands pay to suggest products on your list. Brand suggestions are always labeled. You are never required to accept a suggestion.</p>`,
	`<p>When you accept a swap that includes a rebate, the rebate appears in Earnings. We pay rebates after we verify the purchase. Rebate amounts and availability may change at any time.</p>`,
	`<h2>6. Acceptable use</h2>`,
	`<p>Use Groflo to manage your household's shopping. Do not use it to harass other users, to send unsolicited commercial messages, to scrape brand data, or to break the law. We may suspend accounts that abuse the service.</p>`,
	`<h2>7. Eligibility</h2>`,
	`<p>You must be at least 13 years old to use Groflo.</p>`,
	`<h2>8. Termination</h2>`,
	`<p>You can delete your account at any time in the app: open Settings and tap Delete my account. If you cannot sign in, email <a href="mailto:privacy@groflo.io">privacy@groflo.io</a>. We may suspend or terminate your account if you violate these terms or if we are required to by law. After termination, your data is deleted as described in the Privacy Policy.</p>`,
	`<h2>9. Disclaimers</h2>`,
	`<p>Groflo and Penny are provided "as is" and "as available." We do not guarantee that the service will be uninterrupted, error-free, or that brand suggestions will be accurate or available. Penny is an AI assistant and may make mistakes. Always check labels for allergens.</p>`,
	`<h2>10. Limitation of liability</h2>`,
	`<p>To the fullest extent permitted by law, Groflo, Inc., its officers, employees, and partners are not liable for any indirect, incidental, special, consequential, or punitive damages, or any loss of profits or revenues, arising from your use of the service. Our total liability for any claim is limited to one hundred US dollars ($100).</p>`,
	`<h2>11. Governing law and disputes</h2>`,
	`<p>These terms are governed by the laws of the State of Delaware, without regard to conflict-of-laws rules. Disputes will be resolved in the state or federal courts located in Delaware, except where you have a non-waivable right to bring claims in your local jurisdiction.</p>`,
	`<h2>12. Changes</h2>`,
	`<p>We may update these terms. When we do, we will post the updated terms here and update the Effective date. If the changes are material, we will notify you in the app or by email before they take effect. Continued use of Groflo after the changes take effect means you accept them.</p>`,
	`<h2>13. Contact</h2>`,
	`<p>Questions about these terms: <a href="mailto:legal@groflo.io">legal@groflo.io</a>. Support: <a href="mailto:support@groflo.io">support@groflo.io</a>.</p>`,
}

// TestTerms_NoWalletOrCashOut: Terms section 5 promised an in-app wallet and a
// cash-out through Stripe. Neither exists. The paragraph says only what is true.
func TestTerms_NoWalletOrCashOut(t *testing.T) {
	body := legalTruthBodyOf(t, "terms")

	for _, gone := range []string{"in-app wallet", "cash out", "Cash-outs", "wallet balance", "through Stripe", "identity verification"} {
		if strings.Contains(body, gone) {
			t.Errorf("terms still promise a payout that does not exist; found %q", gone)
		}
	}
	for _, want := range []string{
		"appears in Earnings",
		"We pay rebates after we verify the purchase.",
		"Rebate amounts and availability may change at any time.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("terms section 5 must say %q", want)
		}
	}
	if section := legalTruthSection(t, body, 5); strings.Contains(section, "Stripe") {
		t.Errorf("terms section 5 must not name Stripe: no payout method is promised\n%s", section)
	}

	const want = "<p>When you accept a swap that includes a rebate, the rebate appears in Earnings. We pay rebates after we verify the purchase. Rebate amounts and availability may change at any time.</p>"
	if !strings.Contains(body, want) {
		t.Errorf("terms section 5, second paragraph, is not the approved text\nwant: %s", want)
	}
}

// TestTerms_EarningsNamesTheScreen: the word "Earnings" in Terms section 5 is the
// name the app gives that screen (the page title in frontend/src/App.tsx), so a
// reader can find the rebate where the Terms say it appears.
func TestTerms_EarningsNamesTheScreen(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("frontend", "src", "App.tsx"))
	if err != nil {
		t.Fatalf("read App.tsx: %v", err)
	}
	m := regexp.MustCompile(`earnings:\s*'([^']+) — Groflo'`).FindSubmatch(src)
	if m == nil {
		t.Fatal("App.tsx no longer titles the earnings screen '<name> — Groflo'; update the Terms and this test together")
	}
	screen := string(m[1])
	section := legalTruthSection(t, legalTruthBodyOf(t, "terms"), 5)
	if !strings.Contains(section, "appears in "+screen+".") {
		t.Errorf("terms section 5 must send the reader to %q, the app's screen name\n%s", screen, section)
	}
}

// TestPrivacy_StripeNotDescribedAsPayingShoppers: Stripe takes payments from
// brand partners. It does not pay shoppers.
func TestPrivacy_StripeNotDescribedAsPayingShoppers(t *testing.T) {
	body := legalTruthBodyOf(t, "privacy")

	if strings.Contains(body, "payouts to you") {
		t.Error("privacy still says Stripe pays shoppers (\"payouts to you\")")
	}
	if !strings.Contains(body, "payments from brand partners") {
		t.Error("privacy must say Stripe processes \"payments from brand partners\"")
	}
	const bullet = "<li><strong>Stripe</strong> — processes payments from brand partners. Stripe is also the payments backbone for the Rally ecosystem.</li>"
	if !strings.Contains(body, bullet) {
		t.Errorf("privacy section 4 Stripe bullet is not the approved text\nwant: %s", bullet)
	}

	// Nothing else moved: these two sentences stay exactly as published.
	for _, kept := range []string{
		"We do not store payment card numbers; Stripe does.",
		"To pay you brand swap rebates you have earned.",
	} {
		if !strings.Contains(body, kept) {
			t.Errorf("privacy must keep %q", kept)
		}
	}
}

// TestLegalPages_DescribeInAppExportAndDeletion: export and deletion are in the
// app now (build requirement 6). Both pages name the controls by the labels
// the app shows and the page they are on, and neither sends people to email
// to delete their account; email stays only for anyone who cannot sign in.
func TestLegalPages_DescribeInAppExportAndDeletion(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("frontend", "src", "components", "YourDataSection.tsx"))
	if err != nil {
		t.Fatalf("read YourDataSection.tsx: %v", err)
	}
	for _, label := range []string{"Download my data", "Delete my account"} {
		if !strings.Contains(string(src), label) {
			t.Fatalf("the app no longer labels a control %q; update the legal pages and this test together", label)
		}
	}
	app, err := os.ReadFile(filepath.Join("frontend", "src", "App.tsx"))
	if err != nil {
		t.Fatalf("read App.tsx: %v", err)
	}
	if !strings.Contains(string(app), "renderPageHeader('Settings', 'settings')") {
		t.Fatal("the page with Your data is no longer titled Settings; update the legal pages and this test together")
	}
	// Help answers the same way the policy does.
	help, err := os.ReadFile(filepath.Join("frontend", "src", "components", "HelpScreen.tsx"))
	if err != nil {
		t.Fatalf("read HelpScreen.tsx: %v", err)
	}
	for _, want := range []string{"Open Settings and tap Delete my account", "Open Settings and tap Download my data", "privacy@groflo.io"} {
		if !strings.Contains(string(help), want) {
			t.Errorf("Help must say %q", want)
		}
	}
	for _, stale := range []string{"support@groflo.io", "48 hours", "All your data will be permanently deleted"} {
		if strings.Contains(string(help), stale) {
			t.Errorf("Help still says %q about deleting an account", stale)
		}
	}

	privacy := legalTruthBodyOf(t, "privacy")
	retention := legalTruthSection(t, privacy, 7)
	for _, want := range []string{"open Settings and tap Delete my account", "Within 30 days", "rebates not yet paid to you are canceled",
		"with your name and email removed", "each receipt that proved a purchase", "a fingerprint of its photo"} {
		if !strings.Contains(retention, want) {
			t.Errorf("privacy section 7 must say %q", want)
		}
	}
	if strings.Contains(retention, "mailto:") || strings.Contains(retention, "by emailing") {
		t.Error("privacy section 7 still sends people to email to delete their account")
	}
	rights := legalTruthSection(t, privacy, 9)
	for _, want := range []string{"open Settings and tap Download my data", "open Settings and tap Delete my account", "The download link works for 24 hours.", "if you cannot sign in",
		"shopping trips", "the feedback you sent"} {
		if !strings.Contains(rights, want) {
			t.Errorf("privacy section 9 must say %q", want)
		}
	}
	termination := legalTruthSection(t, legalTruthBodyOf(t, "terms"), 8)
	if !strings.Contains(termination, "in the app: open Settings and tap Delete my account") || strings.Contains(termination, "by emailing") {
		t.Errorf("terms section 8 must point to Delete my account in the app\n%s", termination)
	}
	// The numbers the policy states are the ones the server uses.
	if accountExportTTL != 24*time.Hour || accountPurgeDelay != 30*24*time.Hour {
		t.Errorf("the policy says 24 hours and 30 days; the server uses %v and %v", accountExportTTL, accountPurgeDelay)
	}
}

// TestLegalPages_NoRetiredOrBannedPromises: no revenue share, no texting, and no
// payout method or cadence is named until the owner picks one.
func TestLegalPages_NoRetiredOrBannedPromises(t *testing.T) {
	groups := []struct {
		name  string
		terms []string
	}{
		{"retired", []string{"Venmo", "30%", "share of", "Twilio", "text STOP"}},
		{"payout-method-and-cadence", []string{"wallet", "cash", "monthly"}},
	}
	for _, p := range legalTruthPages() {
		lower := strings.ToLower(legalTruthBodyOf(t, p.name))
		for _, g := range groups {
			for _, term := range g.terms {
				t.Run(p.name+"/"+g.name+"/"+term, func(t *testing.T) {
					if strings.Contains(lower, strings.ToLower(term)) {
						t.Errorf("%s page must not contain %q", p.name, term)
					}
				})
			}
		}
	}
}

// TestLegalPages_StillServe200HTML: GET /privacy and GET /terms keep their
// status, content type and heading (backward compatibility).
func TestLegalPages_StillServe200HTML(t *testing.T) {
	for _, p := range legalTruthPages() {
		t.Run(p.name, func(t *testing.T) {
			code, ct, body := legalTruthGet(t, p)
			if code != http.StatusOK {
				t.Errorf("status = %d, want 200", code)
			}
			if !strings.HasPrefix(ct, "text/html") {
				t.Errorf("content type = %q, want text/html", ct)
			}
			if n := strings.Count(body, "<h1>"); n != 1 {
				t.Errorf("%d h1 elements, want exactly 1", n)
			}
			if !strings.Contains(body, "<h1>"+p.h1+"</h1>") {
				t.Errorf("page lost its %q heading", p.h1)
			}
		})
	}
}

// TestLegalPages_BodyIsStableAcrossRequests: the pages are fixed text. The
// Effective date is the date the text changed, never the date of the request.
func TestLegalPages_BodyIsStableAcrossRequests(t *testing.T) {
	for _, p := range legalTruthPages() {
		_, _, first := legalTruthGet(t, p)
		_, _, second := legalTruthGet(t, p)
		if first != second {
			t.Errorf("%s page differs between two identical requests", p.name)
		}
	}
}

// TestLegalPages_EffectiveDate: both pages carry the same "Effective:" date, in
// the form "Month D, YYYY", and it moved past the date of the previous text.
// The date must be the day the change reaches main; the owner sets it at merge.
func TestLegalPages_EffectiveDate(t *testing.T) {
	var dates []string
	for _, p := range legalTruthPages() {
		_, _, body := legalTruthGet(t, p)
		m := regexp.MustCompile(`<p class="updated">` + legalTruthEffectiveRE.String() + `</p>`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("%s page has no <p class=\"updated\">Effective: Month D, YYYY</p> line", p.name)
		}
		dates = append(dates, m[1])
	}
	if dates[0] != dates[1] {
		t.Errorf("privacy is effective %q but terms %q: both pages must show the same date", dates[0], dates[1])
	}
	if dates[0] == "October 7, 2026" {
		t.Error("the Effective date was not bumped from October 7, 2026 although the legal text changed")
	}
	parsed, err := time.Parse("January 2, 2006", dates[0])
	if err != nil {
		t.Fatalf("Effective date %q is not in the form 'Month D, YYYY': %v", dates[0], err)
	}
	if !parsed.After(time.Date(2026, time.October, 7, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("Effective date %q is not after October 7, 2026", dates[0])
	}
}

// TestLegalPages_UntouchedTextIsByteIdentical: apart from the Effective date and
// the two approved rewrites, every h1, h2, p and li block is exactly the text
// that was published before the lane.
func TestLegalPages_UntouchedTextIsByteIdentical(t *testing.T) {
	for _, p := range legalTruthPages() {
		t.Run(p.name, func(t *testing.T) {
			_, _, body := legalTruthGet(t, p)
			got := legalTruthBlocks(body)
			for i := range got {
				got[i] = legalTruthEffectiveRE.ReplaceAllString(got[i], "Effective: DATE")
			}
			if len(got) != len(p.golden) {
				t.Fatalf("%d blocks, want %d: text was added or removed", len(got), len(p.golden))
			}
			for i := range p.golden {
				if got[i] != p.golden[i] {
					t.Errorf("block %d changed\n got: %s\nwant: %s", i, got[i], p.golden[i])
				}
			}
		})
	}
}

// TestLegalPages_OneConstantFeedsTheEffectiveDate: the Effective date is written
// once, as a constant, and both handlers splice it in, so the two pages cannot
// drift apart. No handler holds a date of its own. The check reads the source as
// text so this file still compiles against the code that predates the constant.
func TestLegalPages_OneConstantFeedsTheEffectiveDate(t *testing.T) {
	raw, err := os.ReadFile("handlers_admin.go")
	if err != nil {
		t.Fatalf("read handlers_admin.go: %v", err)
	}
	src := string(raw)

	defs := regexp.MustCompile(`(?m)^const legalEffectiveDate = "[A-Z][a-z]+ \d{1,2}, \d{4}"$`).FindAllString(src, -1)
	if len(defs) != 1 {
		t.Errorf("handlers_admin.go defines the Effective date %d times, want exactly one const legalEffectiveDate", len(defs))
	}
	if n := strings.Count(src, "`+legalEffectiveDate+`"); n != 2 {
		t.Errorf("legalEffectiveDate is spliced into %d pages, want 2 (privacy and terms)", n)
	}
	if lit := regexp.MustCompile(`Effective: [A-Z][a-z]+ \d{1,2}, \d{4}`).FindString(src); lit != "" {
		t.Errorf("a page holds its own literal date %q; both must use legalEffectiveDate", lit)
	}
}
