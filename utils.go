package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// stripURLFromError drops the request URL from a transport error. A *url.Error
// prints its full URL, which can carry an API key in the query string, so an
// error bound for a log or a caller keeps only the underlying cause.
func stripURLFromError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func setSessionCookie(w http.ResponseWriter, cfg Config, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "session",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   60 * 60 * 24 * 30, // 30 days
	})
}

// clearSessionCookie tells the browser to drop the session cookie.
func clearSessionCookie(w http.ResponseWriter, cfg Config) {
	http.SetCookie(w, &http.Cookie{
		Name:     "session",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

// getClientIP extracts the client IP from the request, for rate-limit keys.
//
// The trusted hop is the one the nearest proxy wrote. On Railway (detected by
// RAILWAY_ENVIRONMENT_NAME) that is the rightmost X-Forwarded-For entry, which
// Railway's proxy appends; anything left of it is client-written and would let
// an attacker pick a fresh key per request. Off Railway it is the peer
// (RemoteAddr). When the trusted hop is a Cloudflare edge (production sits
// behind Cloudflare), every client using that edge would share one key, so
// the client is taken from CF-Connecting-IP, which Cloudflare overwrites, or
// else from the hop just left of the Cloudflare hops. CF-Connecting-IP is
// ignored unless the request really came through a Cloudflare address.
func getClientIP(r *http.Request) string {
	peer := r.RemoteAddr
	if idx := strings.LastIndex(peer, ":"); idx > 0 && !strings.Contains(peer[idx:], "]") {
		peer = peer[:idx]
	}
	peer = strings.TrimSpace(peer)

	var hops []string
	if os.Getenv("RAILWAY_ENVIRONMENT_NAME") != "" {
		// Every field counts: a proxy may add its own X-Forwarded-For line
		// instead of extending the client's.
		for _, h := range strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",") {
			if ip := strings.TrimSpace(h); ip != "" {
				hops = append(hops, ip)
			}
		}
	}
	trusted := peer
	if len(hops) > 0 {
		trusted = hops[len(hops)-1]
	}
	if isCloudflareIP(trusted) {
		return clientBehindCloudflare(r.Header.Get("CF-Connecting-IP"), hops, trusted)
	}
	return trusted
}

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		log.Printf("[warn] failed to encode JSON response: %v", err)
	}
}

func writeBadRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
}

func writeConflict(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusConflict, map[string]string{"error": msg})
}

// pluralS returns "s" when count != 1, for simple English pluralization.
func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func writeNotFound(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": msg})
}

// requireMethod checks that the request uses the expected HTTP method.
// Returns true if the method matches; otherwise writes 405 and returns false.
func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return false
	}
	return true
}

// logCodePrefixes are the paths whose next segment is a capability code (a
// household invite, a share link, a referral code): whoever holds it can use
// it, so it never goes to the log.
var logCodePrefixes = []string{"/join/", "/shared/", "/api/shared/", "/r/"}

// logPath is a request path as a log line may show it: the segment after
// /join/, /shared/, /api/shared/ or /r/ becomes <code>; the rest of the path
// stays.
func logPath(p string) string {
	for _, prefix := range logCodePrefixes {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok || rest == "" {
			continue
		}
		tail := ""
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			tail = rest[i:]
		}
		return prefix + "<code>" + tail
	}
	return p
}

// dbError logs an error and writes a JSON 500 response. Replaces 15+ identical blocks.
func dbError(w http.ResponseWriter, err error, msg string) {
	log.Printf("%s: %v", msg, err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": msg})
}

// decodeJSON reads a JSON request body (at most 1 MB) into v. On failure it
// writes 415 for a Content-Type other than application/json (the only kind a
// cross-site form cannot send without a CORS preflight) or 400 for a bad or
// too large body, and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	return decodeJSONLimit(w, r, v, 1*1024*1024) // 1 MB limit for JSON endpoints
}

// decodeJSONLimit is decodeJSON with a body limit of maxBytes, for the one
// endpoint whose bodies carry photos (POST /api/list/parse).
func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v interface{}, maxBytes int64) bool {
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		msg := "Invalid request body"
		if err.Error() == "http: request body too large" {
			msg = "Request too large"
		}
		writeBadRequest(w, msg)
		return false
	}
	return true
}

// Every in-memory rate limit is one sliding-window limiter: a sync.Map of
// key -> *rateBucket. checkRateLimitBucket checks and records a hit,
// pruneBucketLimiter drops idle keys, and the limits with an extra rule (the
// brand login backoff, receipt slots) build on lockedBucket.

// rateBucket holds one key's recent hits.
type rateBucket struct {
	mu    sync.Mutex
	times []time.Time
	// pruned marks a bucket pruneBucketLimiter removed from its map; a hit
	// recorded in it would be lost, so lockedBucket never returns one.
	pruned bool
}

// lockedBucket returns key's bucket in store, locked; the caller unlocks it.
// A bucket pruned while the caller waited for its lock is skipped for a fresh
// one, so a hit is never recorded in a bucket no longer in the map.
func lockedBucket(store *sync.Map, key any) *rateBucket {
	for {
		val, _ := store.LoadOrStore(key, &rateBucket{})
		b := val.(*rateBucket)
		b.mu.Lock()
		if !b.pruned {
			return b
		}
		b.mu.Unlock()
	}
}

// count returns how many hits are younger than window. The caller holds b.mu.
func (b *rateBucket) count(now time.Time, window time.Duration) int {
	n := 0
	for _, t := range b.times {
		if now.Sub(t) < window {
			n++
		}
	}
	return n
}

// trim drops the hits older than window and returns how many are left. The
// caller holds b.mu.
func (b *rateBucket) trim(now time.Time, window time.Duration) int {
	kept := b.times[:0]
	for _, t := range b.times {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	b.times = kept
	return len(kept)
}

// checkRateLimitBucket records a hit for key in store unless maxCount hits
// already fall within window, and reports whether the request is blocked.
// The check and the record happen under the bucket's lock, so concurrent
// requests cannot all slip under the limit.
func checkRateLimitBucket(store *sync.Map, key any, window time.Duration, maxCount int) bool {
	b := lockedBucket(store, key)
	defer b.mu.Unlock()
	now := time.Now()
	if b.trim(now, window) >= maxCount {
		return true
	}
	b.times = append(b.times, now)
	return false
}

// pruneBucketLimiter removes the buckets in store with no hit younger than
// maxAge, marking each pruned under its lock first (see lockedBucket).
func pruneBucketLimiter(store *sync.Map, maxAge time.Duration) {
	now := time.Now()
	store.Range(func(key, val any) bool {
		b := val.(*rateBucket)
		b.mu.Lock()
		if b.count(now, maxAge) == 0 {
			b.pruned = true
			store.CompareAndDelete(key, b)
		}
		b.mu.Unlock()
		return true
	})
}

// serveWithOGTags serves index.html with dynamic Open Graph meta tags injected
// for referral (/r/:code) and invite (/join/:code) links. This gives rich
// previews when links are shared in iMessage, WhatsApp, Slack, etc.
func serveWithOGTags(w http.ResponseWriter, r *http.Request) {
	data, err := os.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	page := string(data)

	var ogTitle, ogDescription string
	// Three link kinds, three promises: a referral is not an invite, and a shared list is a
	// copy of a list whose join, if any, is offered only on the page itself.
	switch {
	case strings.HasPrefix(r.URL.Path, "/r/"):
		ogTitle = "Try Groflo with me"
		ogDescription = "I use Penny to keep my grocery list and save on groceries. Start your own list on Groflo."
	case strings.HasPrefix(r.URL.Path, "/shared/"):
		ogTitle = "A shared grocery list on Groflo"
		ogDescription = "Someone shared their grocery list with you. Open it to see what's on it."
	default:
		ogTitle = "You're invited to a Groflo household!"
		ogDescription = "Someone wants to share their grocery list with you. Join their household on Groflo and let Penny help you both save."
	}

	// Replace the default preview tags with dynamic ones (HTML-escaped to prevent injection).
	page = setMetaContent(page, `property="og:title"`, ogTitle)
	page = setMetaContent(page, `name="twitter:title"`, ogTitle)
	page = setMetaContent(page, `property="og:description"`, ogDescription)
	page = setMetaContent(page, `name="twitter:description"`, ogDescription)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(page))
}

// setMetaContent sets the content of the first <meta> tag carrying attr (for
// example property="og:title"), whatever its current content.
func setMetaContent(page, attr, content string) string {
	re := regexp.MustCompile(`<meta ` + regexp.QuoteMeta(attr) + ` content="[^"]*"`)
	loc := re.FindStringIndex(page)
	if loc == nil {
		return page
	}
	return page[:loc[0]] + `<meta ` + attr + ` content="` + html.EscapeString(content) + `"` + page[loc[1]:]
}

// requireSavedListAccess checks that listID exists and belongs to a member of
// the caller's household. Returns false (and writes an error response) on failure.
func (s *Server) requireSavedListAccess(w http.ResponseWriter, userID string, listID int) bool {
	var ownerID string
	err := s.db.QueryRow("SELECT user_id FROM saved_lists WHERE id = ?", listID).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		writeNotFound(w, "Saved list not found")
		return false
	}
	if err != nil {
		dbError(w, err, "Failed to read saved list")
		return false
	}
	householdIDs, _ := getHouseholdUserIDs(s.db, userID)
	for _, uid := range householdIDs {
		if uid == ownerID {
			return true
		}
	}
	writeNotFound(w, "Saved list not found")
	return false
}


// jsonArrayText makes s safe for a JSONB array column (why_bullets,
// key_benefits). PostgreSQL rejects an empty or non-JSON string where a legacy
// text column took it. A JSON array passes through, blank becomes "[]", and any
// other text is kept as a one-element array so nothing a brand typed is lost.
func jsonArrayText(s string) string {
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(s), &arr); err == nil && arr != nil {
		return s
	}
	if strings.TrimSpace(s) == "" {
		return "[]"
	}
	wrapped, _ := json.Marshal([]string{s})
	return string(wrapped)
}

// nullIfEmpty returns nil for an empty string so the column receives SQL NULL.
// Use it instead of NULLIF(?, '') for timestamp/JSONB columns: on PostgreSQL
// NULLIF(?, '') is typed text and cannot be assigned to those columns.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
