package main

import (
	"strings"
	"testing"
)

// BRN-5: escapeHTML used to append byte(c) for every rune it did not replace,
// so U+013C became '<', U+013E became '>' and U+0122 became '"'. A brand
// company name built from those runes injected raw markup into the weekly
// digest email, and every other non-ASCII character was corrupted.

func TestEscapeHTML_HighRunesDoNotBecomeMarkup(t *testing.T) {
	in := string([]rune{0x013C, 'b', 0x013E, 0x0122})
	got := escapeHTML(in)
	if strings.ContainsAny(got, `<>"`) {
		t.Fatalf("escapeHTML(%q) = %q; high runes became markup characters", in, got)
	}
}

func TestEscapeHTML_PreservesNonASCII(t *testing.T) {
	in := "Nestlé Häagen-Dazs"
	if got := escapeHTML(in); got != in {
		t.Fatalf("escapeHTML(%q) = %q; want the input unchanged", in, got)
	}
}

func TestEscapeHTML_EscapesASCII(t *testing.T) {
	got := escapeHTML(`<a href="x">&'`)
	if strings.ContainsAny(got, `<>"'`) {
		t.Fatalf("escapeHTML left a raw markup character: %q", got)
	}
	if strings.Count(got, "&") != strings.Count(got, ";") {
		t.Fatalf("escapeHTML left a bare '&': %q", got)
	}
	if !strings.Contains(got, "&amp;") || !strings.Contains(got, "&lt;") || !strings.Contains(got, "&gt;") {
		t.Fatalf("escapeHTML missing an expected entity: %q", got)
	}
}

func TestBuildBrandDigestHTML_CompanyNameCannotInjectTag(t *testing.T) {
	data := brandDigestData{
		CompanyName:  string([]rune{0x013C}) + "img src=x onerror=alert(1)" + string([]rune{0x013E}),
		WeekLabel:    "Mar 1 – Mar 8, 2026",
		DashboardURL: "https://brands.groflo.io",
	}
	out := buildBrandDigestHTML(data)
	if strings.Contains(out, "<img") {
		t.Fatal("company name injected an <img> tag into the digest HTML")
	}
}
