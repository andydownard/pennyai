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

// dbError logs an error and writes a JSON 500 response. Replaces 15+ identical blocks.
func dbError(w http.ResponseWriter, err error, msg string) {
	log.Printf("%s: %v", msg, err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": msg})
}

// decodeJSON reads a JSON request body into v. Returns false (and writes 400) on failure.
func decodeJSON(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1*1024*1024) // 1 MB limit for JSON endpoints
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

// checkRateLimit checks a sync.Map-based sliding window rate limiter.
// Values are stored as []time.Time. Returns true if the request should be blocked.
// rateLimitMu makes checkRateLimit's read-count-then-record atomic. Without it,
// concurrent requests all read the same count and all slip under the limit.
// One process-wide lock is fine: the critical section is a few slice ops.
var rateLimitMu sync.Mutex

func checkRateLimit(store *sync.Map, key string, window time.Duration, maxCount int) bool {
	rateLimitMu.Lock()
	defer rateLimitMu.Unlock()
	now := time.Now()
	if raw, ok := store.Load(key); ok {
		times := raw.([]time.Time)
		recent := make([]time.Time, 0, len(times))
		for _, t := range times {
			if now.Sub(t) < window {
				recent = append(recent, t)
			}
		}
		if len(recent) >= maxCount {
			store.Store(key, recent)
			return true
		}
		store.Store(key, append(recent, now))
	} else {
		store.Store(key, []time.Time{now})
	}
	return false
}

// checkRateLimitBucket checks a rateBucket-based rate limiter with mutex.
// Returns true if the request should be blocked.
func checkRateLimitBucket(store *sync.Map, key any, window time.Duration, maxCount int) bool {
	now := time.Now()
	val, _ := store.LoadOrStore(key, &rateBucket{})
	bucket := val.(*rateBucket)
	bucket.mu.Lock()
	defer bucket.mu.Unlock()
	recent := make([]time.Time, 0, len(bucket.times))
	for _, t := range bucket.times {
		if now.Sub(t) < window {
			recent = append(recent, t)
		}
	}
	if len(recent) >= maxCount {
		bucket.times = recent
		return true
	}
	bucket.times = append(recent, now)
	return false
}

// pruneTimeLimiter removes stale entries from a sync.Map-based []time.Time rate limiter.
func pruneTimeLimiter(store *sync.Map, maxAge time.Duration) {
	rateLimitMu.Lock()
	defer rateLimitMu.Unlock()
	cutoff := time.Now().Add(-maxAge)
	store.Range(func(key, val any) bool {
		times := val.([]time.Time)
		recent := 0
		for _, t := range times {
			if t.After(cutoff) {
				recent++
			}
		}
		if recent == 0 {
			store.Delete(key)
		}
		return true
	})
}

// pruneBucketLimiter removes stale entries from a sync.Map-based *rateBucket rate limiter.
func pruneBucketLimiter(store *sync.Map, maxAge time.Duration) {
	cutoff := time.Now().Add(-maxAge)
	store.Range(func(key, val any) bool {
		rb := val.(*rateBucket)
		rb.mu.Lock()
		recent := 0
		for _, t := range rb.times {
			if t.After(cutoff) {
				recent++
			}
		}
		rb.mu.Unlock()
		if recent == 0 {
			store.Delete(key)
		}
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
