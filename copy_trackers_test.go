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
		{"/r/ABC", "Join me on Groflo!"},
		{"/join/XYZ", "You&#39;re invited to a Groflo household!"},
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
		if m := copyForbiddenRE.FindString(body); m != "" {
			t.Errorf("%s: page says %q", tc.path, m)
		}
		if strings.Contains(body, "app.groflo.io") || strings.Contains(body, "googletagmanager") {
			t.Errorf("%s: dead host or Google Analytics in page", tc.path)
		}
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
	if !strings.Contains(sec, "We do not use Google Analytics") {
		t.Error("privacy section 4 should say Google Analytics is not used")
	}
}
