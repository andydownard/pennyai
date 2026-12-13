package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Lane copy-a11y: FIX_LIST rows 40, 41 and 51.

var copyForbiddenRE = regexp.MustCompile(`\bAI\b|(?i:\bassistant\b)`)

// The server swaps the link-preview tags in the real frontend/index.html for
// invite and referral links. The copy it writes never says AI or assistant, and
// it no longer depends on the exact default title.
func TestServeWithOGTags_RealIndexHTML(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("frontend", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("static", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("static", "index.html"), src, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ path, title string }{
		{"/r/ABC", "Try Groflo with me"},
		{"/join/XYZ", "You&#39;re invited to a Groflo household!"},
		{"/shared/XYZ", "A shared grocery list on Groflo"},
	} {
		rr := httptest.NewRecorder()
		serveWithOGTags(rr, httptest.NewRequest(http.MethodGet, tc.path, nil))
		body := rr.Body.String()
		for _, tag := range []string{`<meta property="og:title" content="`, `<meta name="twitter:title" content="`} {
			if !strings.Contains(body, tag+tc.title+`"`) {
				t.Errorf("%s: %s not set to %q", tc.path, tag, tc.title)
			}
		}
		if strings.Count(body, `property="og:title"`) != 1 || strings.Count(body, `property="og:description"`) != 1 {
			t.Errorf("%s: og tags duplicated", tc.path)
		}
		// Only an invite link promises a household (a shared list's join is conditional).
		if tc.path != "/join/XYZ" && strings.Contains(body, "invited") {
			t.Errorf("%s: preview promises an invite", tc.path)
		}
		if m := copyForbiddenRE.FindString(body); m != "" {
			t.Errorf("%s: page says %q", tc.path, m)
		}
		if strings.Contains(body, "app.groflo.io") || strings.Contains(body, "googletagmanager") {
			t.Errorf("%s: dead host or Google Analytics in page", tc.path)
		}
	}
}

// Each link kind gets its own preview copy: a referral is not an invite, and a shared
// list is a copy of a list that may or may not offer a join.
func TestServeWithOGTags_DistinctCopy(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	page := `<meta property="og:title" content="x" /><meta property="og:description" content="x" />`
	if err := os.MkdirAll("static", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("static", "index.html"), []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, p := range []string{"/r/A", "/join/A", "/shared/A"} {
		rr := httptest.NewRecorder()
		serveWithOGTags(rr, httptest.NewRequest(http.MethodGet, p, nil))
		for prev, body := range seen {
			if body == rr.Body.String() {
				t.Errorf("%s and %s share preview copy", p, prev)
			}
		}
		seen[p] = rr.Body.String()
	}
	if strings.Contains(seen["/shared/A"], "household") {
		t.Error("shared-list preview must not promise a household")
	}
}

// Google Analytics is gone, so the CSP no longer allows it.
func TestCSP_NoGoogleAnalytics(t *testing.T) {
	for _, csp := range []string{cspAppBase, cspEmbedBase} {
		if strings.Contains(csp, "google-analytics") || strings.Contains(csp, "googletagmanager") {
			t.Errorf("CSP still allows Google Analytics: %s", csp)
		}
	}
	if !strings.Contains(cspAppBase, "https://us.i.posthog.com") || !strings.Contains(cspAppBase, "https://*.ingest.us.sentry.io") {
		t.Error("CSP must keep PostHog and Sentry")
	}
}

// The privacy policy names every processor the app sends data to.
func TestPrivacy_NamesAnalyticsAndProcessors(t *testing.T) {
	sec := legalTruthSection(t, legalTruthBodyOf(t, "privacy"), 4)
	for _, name := range []string{"PostHog", "Sentry", "Anthropic", "Google", "OpenAI", "Stripe", "Railway", "Clerk", "SendGrid"} {
		if !strings.Contains(sec, name) {
			t.Errorf("privacy section 4 does not name %s", name)
		}
	}
	for _, must := range []string{
		"a photo you add",              // list, recipe and receipt photos
		"checked for signs of editing", // receipt fraud checks
		"emails you forward to Penny",  // SendGrid inbound
		"never receives money amounts", // what PostHog does not get
	} {
		if !strings.Contains(sec, must) {
			t.Errorf("privacy section 4 does not say %q", must)
		}
	}
	if !strings.Contains(sec, "We do not use Google Analytics") {
		t.Error("privacy section 4 should say Google Analytics is not used")
	}
}
