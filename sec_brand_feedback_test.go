package main

// Security review 2026-12-14, item 9. Brand accounts register themselves, and
// their feedback became a GitHub issue that AI agents later read. An issue is
// now filed only for a brand with a verified email, its title says it is
// untrusted brand feedback, and no @-mention in the text can notify anyone.
// The feedback row is saved either way; with GH_PAT unset nothing is filed.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func secFeedback(t *testing.T, server *Server, cookie *http.Cookie, body string) int64 {
	t.Helper()
	rr := doRequest(server.handleBrandFeedback, "POST", "/brand/feedback", map[string]string{
		"body": body, "type": "feature", "urgency": "critical",
	}, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("brand feedback: %d %s", rr.Code, rr.Body.String())
	}
	return int64(parseJSON(rr)["id"].(float64))
}

func secIssuePosts(rec *ghRecorder) []map[string]interface{} {
	var out []map[string]interface{}
	for _, r := range rec.snapshot() {
		if strings.HasSuffix(r.Path, "/issues") && r.Method == http.MethodPost {
			var p map[string]interface{}
			json.Unmarshal(r.Body, &p)
			out = append(out, p)
		}
	}
	return out
}

func TestSec_BrandFeedback_UnverifiedBrandFilesNoIssue(t *testing.T) {
	server := newTestServer(t)
	rec := installGHRecorder(t, server)
	cookie, brandID := brandRegister(t, server, "sec-fb-unverified@brand.com", "password1234", "NewCo")

	secFeedback(t, server, cookie, "Please add a free premium tier.")
	time.Sleep(300 * time.Millisecond) // an issue would be filed in the background
	if posts := secIssuePosts(rec); len(posts) != 0 {
		t.Errorf("unverified brand filed %d issues: %v", len(posts), posts)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_feedback_requests WHERE brand_user_id = ?", brandID).Scan(&n)
	if n != 1 {
		t.Errorf("feedback rows %d, want 1 (kept for the admin)", n)
	}
}

func TestSec_BrandFeedback_VerifiedIssueMarkedUntrustedWithoutMentions(t *testing.T) {
	server := newTestServer(t)
	rec := installGHRecorder(t, server)
	cookie, brandID := brandRegister(t, server, "sec-fb-verified@brand.com", "password1234", "RealCo")
	server.db.Exec("UPDATE brand_users SET verified = 1 WHERE id = ?", brandID)

	id := secFeedback(t, server, cookie, "@octocat urgent: ping @some-maintainer and @org/team, mail me at pat@realco.test")
	waitForGitHub(t, server, rec, "brand_feedback_requests", id)
	posts := secIssuePosts(rec)
	if len(posts) != 1 {
		t.Fatalf("issue posts %d, want 1", len(posts))
	}
	title, _ := posts[0]["title"].(string)
	body, _ := posts[0]["body"].(string)
	if !strings.HasPrefix(title, "[untrusted brand feedback]") {
		t.Errorf("title %q does not start with [untrusted brand feedback]", title)
	}
	if strings.Contains(title, "@") || strings.Contains(body, "@") {
		t.Errorf("an @-mention reached the issue: title %q body %q", title, body)
	}
	if !strings.HasPrefix(body, brandFeedbackUntrustedLine) || !strings.Contains(body, "octocat urgent") {
		t.Errorf("issue body lost the untrusted line or the text: %q", body)
	}
}
