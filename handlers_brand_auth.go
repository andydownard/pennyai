package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// brandLoginIPLimiter rate-limits brand login attempts per IP.
var brandLoginIPLimiter sync.Map

// Brand registration and per-account login limits live in the server's own
// bucket store (s.parseLimiter, pruned hourly), under prefixed keys, so each
// test server starts clean.
const (
	brandRegisterWindow = time.Hour
	brandRegisterMax    = 5
	brandLoginWindow    = 15 * time.Minute
	brandLoginMaxFails  = 10
	maxEmailLen         = 254
)

// Account-wide login backoff (PR 166 review). Failures against one account,
// from any address, slow every next attempt on it: the first
// brandLoginFreeFails are free, then each attempt must come at least 1s, 2s,
// 4s ... up to brandLoginMaxDelay after the last failure. It is never a hard
// lock: once the wait has passed the correct password works, and a success
// clears it. Failures older than brandLoginWindow are forgotten.
const (
	brandLoginBackoffPrefix = "brand-login-backoff:"
	brandLoginFreeFails     = 3
	brandLoginMaxDelay      = 30 * time.Second
)

// brandLoginNow is the backoff's clock; tests replace it.
var brandLoginNow = time.Now

// brandLoginDelay is the wait owed after n recent failures.
func brandLoginDelay(n int) time.Duration {
	if n < brandLoginFreeFails {
		return 0
	}
	if shift := n - brandLoginFreeFails; shift < 5 {
		if d := time.Second << shift; d < brandLoginMaxDelay {
			return d
		}
	}
	return brandLoginMaxDelay
}

// brandLoginBackoffReserve decides, under the account's lock, whether an
// attempt may test a password now. If not it returns the wait left. If so it
// records the attempt as a failure up front (so a parallel burst cannot all
// pass one check); brandLoginBackoffClear forgets them all on success.
func brandLoginBackoffReserve(store *sync.Map, email string) time.Duration {
	b := lockedBucket(store, brandLoginBackoffPrefix+email)
	defer b.mu.Unlock()
	now := brandLoginNow()
	if n := b.trim(now, brandLoginWindow); n > 0 {
		if wait := b.times[n-1].Add(brandLoginDelay(n)).Sub(now); wait > 0 {
			return wait
		}
	}
	b.times = append(b.times, now)
	return 0
}

// brandLoginBackoffClear forgets the account's failures. It empties the
// bucket under its lock rather than deleting it: only pruneBucketLimiter
// removes a bucket, so a parallel attempt never records into a removed one.
func brandLoginBackoffClear(store *sync.Map, email string) {
	if val, ok := store.Load(brandLoginBackoffPrefix + email); ok {
		b := val.(*rateBucket)
		b.mu.Lock()
		b.times = nil
		b.mu.Unlock()
	}
}

// brandLogoMimes is the set of logo types the portal accepts and serves:
// raster images only, never SVG or anything a browser could run.
var brandLogoMimes = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/webp": true,
	"image/gif":  true,
}

// rateBucketUndo removes the newest timestamp from a bucket, giving back an
// attempt reserved by checkRateLimitBucket (used when a login succeeds).
func rateBucketUndo(store *sync.Map, key any) {
	val, ok := store.Load(key)
	if !ok {
		return
	}
	bucket := val.(*rateBucket)
	bucket.mu.Lock()
	defer bucket.mu.Unlock()
	if n := len(bucket.times); n > 0 {
		bucket.times = bucket.times[:n-1]
	}
}

// =============================================================================
// BRAND AUTH HELPERS
// =============================================================================

// BrandSession represents an authenticated brand portal session.
type BrandSession struct {
	BrandUserID string
	CreatedAt   time.Time
}

func (s *Server) createBrandSession(brandUserID string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	_, err := s.db.Exec(
		"INSERT INTO brand_sessions (token, brand_user_id, created_at, expires_at) VALUES (?, ?, ?, ?)",
		token, brandUserID, time.Now().UTC(), time.Now().UTC().Add(sessionDuration),
	)
	return token, err
}

func (s *Server) getBrandSession(token string) (BrandSession, bool) {
	var bs BrandSession
	err := s.db.QueryRow(
		"SELECT brand_user_id, created_at FROM brand_sessions WHERE token = ? AND expires_at > ?",
		token, time.Now().UTC(),
	).Scan(&bs.BrandUserID, &bs.CreatedAt)
	if err != nil {
		return BrandSession{}, false
	}
	return bs, true
}

// brandCookiePath scopes the brand session to /brand: the portal and every
// brand API route live there, and the consumer app on the same host never
// receives the brand cookie (its own cookie is named "session").
const brandCookiePath = "/brand"

func setBrandSessionCookie(w http.ResponseWriter, cfg Config, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "brand_session",
		Value:    token,
		Path:     brandCookiePath,
		HttpOnly: true,
		Secure:   cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   60 * 60 * 24 * 30,
	})
}

func (s *Server) requireBrandSession(w http.ResponseWriter, r *http.Request) (BrandSession, bool) {
	cookie, err := r.Cookie("brand_session")
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not logged in"})
		return BrandSession{}, false
	}
	bs, ok := s.getBrandSession(cookie.Value)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Session expired"})
		return BrandSession{}, false
	}
	// Name the brand this reply is for, so the portal drops it if another
	// brand has signed in on this browser since (PR 171 review).
	w.Header().Set("X-Groflo-Brand", bs.BrandUserID)
	return bs, true
}

// =============================================================================
// BRAND REGISTRATION
// =============================================================================

func (s *Server) handleBrandRegister(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if checkRateLimitBucket(&s.parseLimiter, "brand-register:"+getClientIP(r), brandRegisterWindow, brandRegisterMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many sign-ups. Try again later."})
		return
	}

	var req struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		CompanyName string `json:"company_name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	// Accept a plain address only: "Name <a@b>" parses, but its raw form
	// is not an address we can store or mail.
	if addr, err := mail.ParseAddress(req.Email); err != nil || addr.Address != req.Email || len(req.Email) > maxEmailLen {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid email address"})
		return
	}
	if len(req.Password) < 8 || len(req.Password) > 72 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Password must be 8-72 characters"})
		return
	}
	req.CompanyName = strings.TrimSpace(req.CompanyName)
	if req.CompanyName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Company name is required"})
		return
	}

	// Check if email already registered
	var exists int
	s.db.QueryRow("SELECT COUNT(*) FROM brand_users WHERE email = ?", req.Email).Scan(&exists)
	if exists > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "An account with this email already exists"})
		return
	}

	cost := bcrypt.DefaultCost
	if s.config.BcryptCost > 0 {
		cost = s.config.BcryptCost
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), cost)
	if err != nil {
		dbError(w, err, "Failed to create account")
		return
	}

	// Generate verify token
	vb := make([]byte, 16)
	rand.Read(vb)
	verifyToken := hex.EncodeToString(vb)

	// The "Founding Brand" badge goes to the first 10 brands (FIX_LIST 26).
	// The INSERT decides it in one statement while holding a transaction
	// lock, so concurrent sign-ups cannot both read 9 and both win.
	// last_digest_at starts now, so a new account is not due a weekly recap
	// for seven days. The account starts unverified: no recap goes out until
	// the address owner opens the verify link mailed below. The balance row
	// is created in the same transaction.
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to create account")
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('brand_founding_badge'))"); err != nil {
		dbError(w, err, "Failed to create account")
		return
	}
	var brandUserIDInt int64
	var badge string
	if err := tx.QueryRow(
		`INSERT INTO brand_users (email, password_hash, company_name, verified, verify_token, badge, last_digest_at)
		 VALUES (?, ?, ?, 0, ?, CASE WHEN (SELECT COUNT(*) FROM brand_users) < 10 THEN 'founding' ELSE '' END, CURRENT_TIMESTAMP)
		 RETURNING id, badge`,
		req.Email, string(hash), req.CompanyName, verifyToken,
	).Scan(&brandUserIDInt, &badge); err != nil {
		dbError(w, err, "Failed to create account")
		return
	}
	brandUserID := strconv.FormatInt(brandUserIDInt, 10)
	if _, err := tx.Exec("INSERT INTO brand_balance (brand_user_id, balance_cents) VALUES (?, 0) ON CONFLICT DO NOTHING", brandUserID); err != nil {
		dbError(w, err, "Failed to create account")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to create account")
		return
	}

	// Create session
	token, err := s.createBrandSession(brandUserID)
	if err != nil {
		dbError(w, err, "Failed to create session")
		return
	}

	setBrandSessionCookie(w, s.config, token)
	log.Printf("[brand-auth] brand user %s registered (%s, %s)", brandUserID, req.Email, req.CompanyName)

	// One verify email per account: this runs only after the INSERT that
	// the UNIQUE email column lets succeed once, so it cannot repeat. A
	// failure is logged and never fails the registration; the brand can use
	// Resend email from the portal.
	verifySent := false
	if s.config.SendGridAPIKey == "" {
		log.Printf("[brand-auth] verify email for brand user %s not sent: no SendGrid key", brandUserID)
	} else if err := s.sendBrandVerifyEmail(req.Email, verifyToken); err != nil {
		log.Printf("[brand-auth] verify email for brand user %s failed: %v", brandUserID, err)
	} else {
		verifySent = true
		s.db.Exec("UPDATE brand_users SET verify_sent_at = NOW() WHERE id = ?", brandUserID)
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":           true,
		"brand_user_id":     brandUserID,
		"badge":             badge,
		"verify_email_sent": verifySent,
	})
}

// =============================================================================
// BRAND EMAIL VERIFICATION
// =============================================================================

const (
	brandVerifyWindow = time.Hour
	brandVerifyMax    = 20
	// Resend email: at most this many tries per account per hour, and never
	// a second email within ten minutes of the last one.
	brandVerifyResendMax = 3
)

// sendBrandVerifyEmail mails the verify link. Until the link's button is
// pressed the account stays unverified and gets no weekly recap.
func (s *Server) sendBrandVerifyEmail(email, verifyToken string) error {
	link := s.config.AppBaseURL + "/brand/verify?token=" + url.QueryEscape(verifyToken)
	body := fmt.Sprintf(`<!DOCTYPE html>
<html><head><meta charset="utf-8"></head>
<body style="margin:0;padding:24px;background:#f5f5f5;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;">
<div style="max-width:520px;margin:0 auto;background:#fff;border-radius:12px;padding:28px;">
  <div style="font-size:20px;font-weight:700;color:#35644F;">Groflo for Brands</div>
  <p style="font-size:15px;color:#333;">Confirm this email address to finish setting up your brand account.</p>
  <p style="text-align:center;margin:24px 0;"><a href="%s" style="display:inline-block;background:#35644F;color:#fff;text-decoration:none;padding:12px 28px;border-radius:8px;font-weight:600;">Confirm email</a></p>
  <p style="font-size:12px;color:#888;">If you did not create a Groflo brand account, ignore this email. Nothing will be sent to this address unless it is confirmed.</p>
</div>
</body></html>`, html.EscapeString(link))
	return s.sendTransactionalEmail(email, "Confirm your Groflo brand account", body)
}

// handleBrandVerifyResend handles POST /brand/verify/resend for a signed-in,
// unverified brand. The claim on verify_sent_at is one conditional UPDATE, so
// parallel clicks send one email.
func (s *Server) handleBrandVerifyResend(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}
	var email, verifyToken string
	var verified int
	if err := s.db.QueryRow("SELECT email, verified, COALESCE(verify_token, '') FROM brand_users WHERE id = ?", bs.BrandUserID).Scan(&email, &verified, &verifyToken); err != nil {
		dbError(w, err, "Failed to load account")
		return
	}
	if verified == 1 {
		writeJSON(w, http.StatusOK, map[string]interface{}{"sent": false, "already_verified": true})
		return
	}
	if s.config.SendGridAPIKey == "" || verifyToken == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Email is not available right now. Try again later."})
		return
	}
	if checkRateLimitBucket(&s.parseLimiter, "brand-verify-resend:"+bs.BrandUserID, time.Hour, brandVerifyResendMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many emails sent. Try again in an hour."})
		return
	}
	res, err := s.db.Exec(`UPDATE brand_users SET verify_sent_at = NOW() WHERE id = ? AND verified = 0
		AND (verify_sent_at IS NULL OR verify_sent_at < NOW() - INTERVAL '10 minutes')`, bs.BrandUserID)
	if err != nil {
		dbError(w, err, "Failed to send email")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "We sent one a few minutes ago. Check your inbox and spam folder."})
		return
	}
	// Claimed before sending and never retried here: no email beats two. A
	// failed send clears the claim so the portal does not say an email went
	// out; the hourly cap still bounds retries.
	if err := s.sendBrandVerifyEmail(email, verifyToken); err != nil {
		log.Printf("[brand-auth] verify resend for brand user %s failed: %v", bs.BrandUserID, err)
		s.db.Exec("UPDATE brand_users SET verify_sent_at = NULL WHERE id = ?", bs.BrandUserID)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "The email did not go out. Try again in a few minutes."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"sent": true})
}

// handleBrandVerify handles /brand/verify?token=... from the verify email.
// GET only shows a "Confirm my email" button, so a mail scanner that opens
// the link confirms nothing; the button POSTs back to the same link and
// confirms. Pressing it twice is harmless.
func (s *Server) handleBrandVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if checkRateLimitBucket(&s.parseLimiter, "brand-verify:"+getClientIP(r), brandVerifyWindow, brandVerifyMax) {
		writeBrandPage(w, http.StatusTooManyRequests, "Too many tries", "Wait a while, then open the link again.")
		return
	}
	token := r.URL.Query().Get("token")
	if r.Method == http.MethodGet {
		var n int
		if len(token) == 32 {
			s.db.QueryRow("SELECT COUNT(*) FROM brand_users WHERE verify_token = ?", token).Scan(&n)
		}
		if n != 1 {
			writeBrandPage(w, http.StatusBadRequest, "This link does not work", "Open the newest link from your Groflo email.")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Confirm your email</title></head>
<body style="font-family:sans-serif;text-align:center;padding:60px 20px;"><h2 style="color:#35644F;">Confirm your email</h2><p>Press the button to confirm this address for your Groflo brand account.</p>
<form method="POST"><button type="submit" style="background:#35644F;color:#fff;border:none;padding:12px 32px;border-radius:8px;font-size:15px;cursor:pointer;">Confirm my email</button></form></body></html>`)
		return
	}
	matched := false
	if len(token) == 32 {
		res, err := s.db.Exec("UPDATE brand_users SET verified = 1 WHERE verify_token = ?", token)
		if err != nil {
			log.Printf("[brand-auth] verify failed: %v", err)
			writeBrandPage(w, http.StatusInternalServerError, "Something went wrong", "Open the link again in a minute.")
			return
		}
		n, _ := res.RowsAffected()
		matched = n == 1
	}
	if !matched {
		writeBrandPage(w, http.StatusBadRequest, "This link does not work", "Open the newest link from your Groflo email.")
		return
	}
	writeBrandPage(w, http.StatusOK, "Email confirmed", "Your Groflo brand account email is confirmed. You can close this page.")
}

// writeBrandPage writes a minimal HTML page for links opened from email.
func writeBrandPage(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title></head>
<body style="font-family:sans-serif;text-align:center;padding:60px 20px;"><h2 style="color:#35644F;">%s</h2><p>%s</p></body></html>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(message))
}

// =============================================================================
// BRAND LOGIN
// =============================================================================

func (s *Server) handleBrandLogin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	clientIP := getClientIP(r)
	if checkRateLimitBucket(&brandLoginIPLimiter, clientIP, 10*time.Minute, 10) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many login attempts"})
		return
	}

	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	if len(req.Email) > maxEmailLen {
		// No registered address is this long; refuse without making a key.
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid email or password"})
		return
	}

	// Per-account limit, counted per (account, client IP) so failures from
	// one address never refuse the correct password from another (no
	// stranger can lock a brand out). The attempt is reserved before the
	// password check so a burst of parallel guesses cannot all pass a count
	// taken first; a success gives it back.
	accountKey := "brand-login:" + req.Email + "|" + clientIP
	if checkRateLimitBucket(&s.parseLimiter, accountKey, brandLoginWindow, brandLoginMaxFails) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many login attempts"})
		return
	}
	// Account-wide backoff, from every address: slows distributed guessing
	// without ever locking the owner out for more than brandLoginMaxDelay.
	if wait := brandLoginBackoffReserve(&s.parseLimiter, req.Email); wait > 0 {
		rateBucketUndo(&s.parseLimiter, accountKey) // no password was tested
		w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many login attempts"})
		return
	}

	var brandUserID string
	var passwordHash string
	err := s.db.QueryRow(
		"SELECT id, password_hash FROM brand_users WHERE email = ?",
		req.Email,
	).Scan(&brandUserID, &passwordHash)

	if err != nil {
		bcrypt.CompareHashAndPassword([]byte("$2a$10$dummyhashfortimingattttttttttttttttttttttttttttttttttttt"), []byte(req.Password))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid email or password"})
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(req.Password)); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid email or password"})
		return
	}
	rateBucketUndo(&s.parseLimiter, accountKey) // successful logins do not count
	brandLoginBackoffClear(&s.parseLimiter, req.Email)

	token, err := s.createBrandSession(brandUserID)
	if err != nil {
		dbError(w, err, "Failed to create session")
		return
	}

	setBrandSessionCookie(w, s.config, token)
	log.Printf("[brand-auth] brand user %s logged in (%s)", brandUserID, req.Email)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":       true,
		"brand_user_id": brandUserID,
	})
}

// =============================================================================
// BRAND ME / LOGOUT
// =============================================================================

func (s *Server) handleBrandMe(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}

	var email, companyName, badge, logoData string
	var verified, verifySent int
	var createdAt string
	err := s.db.QueryRow(
		"SELECT email, company_name, verified, badge, created_at, COALESCE(logo_data,''), CASE WHEN verify_sent_at IS NULL THEN 0 ELSE 1 END FROM brand_users WHERE id = ?",
		bs.BrandUserID,
	).Scan(&email, &companyName, &verified, &badge, &createdAt, &logoData, &verifySent)
	if err != nil {
		dbError(w, err, "Failed to load profile")
		return
	}

	var balanceCents int
	s.db.QueryRow("SELECT balance_cents FROM brand_balance WHERE brand_user_id = ?", bs.BrandUserID).Scan(&balanceCents)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"brand_user_id":       bs.BrandUserID,
		"email":               email,
		"company_name":        companyName,
		"verified":            verified == 1,
		"verify_email_sent":   verifySent == 1, // a verify email has actually gone out
		"badge":               badge,
		"balance_cents":       balanceCents,
		"created_at":          createdAt,
		"has_logo":            logoData != "",
		"can_submit_feedback": true, // all brand users can submit feedback
	})
}

func (s *Server) handleBrandLogout(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	cookie, err := r.Cookie("brand_session")
	if err == nil {
		s.db.Exec("DELETE FROM brand_sessions WHERE token = ?", cookie.Value)
	}
	// Clear the /brand cookie and any older one set at "/".
	for _, p := range []string{brandCookiePath, "/"} {
		http.SetCookie(w, &http.Cookie{
			Name:     "brand_session",
			Value:    "",
			Path:     p,
			HttpOnly: true,
			Secure:   s.config.SecureCookies,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   -1,
		})
	}
	writeJSON(w, http.StatusOK, map[string]string{"success": "true"})
}

// handleBrandLogoUpload handles POST /brand/logo — upload a brand logo (base64 image).
func (s *Server) handleBrandLogoUpload(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}

	// 500KB decoded is about 683KB of base64; nothing larger is read.
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

	var req struct {
		Image string `json:"image"` // data:image/png;base64,... or raw base64
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Image == "" {
		writeBadRequest(w, "Missing image data")
		return
	}

	// Parse data URI or raw base64. The MIME named in the data URI is
	// ignored: the type comes from the bytes.
	data := req.Image
	if strings.HasPrefix(data, "data:") {
		// data:image/png;base64,iVBOR...
		parts := strings.SplitN(data, ",", 2)
		if len(parts) != 2 {
			writeBadRequest(w, "Invalid image data")
			return
		}
		data = parts[1]
	}

	// Validate it's actually base64 and not too large (max 500KB decoded)
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		writeBadRequest(w, "Invalid base64 image data")
		return
	}
	if len(decoded) > 500*1024 {
		writeBadRequest(w, "Image too large (max 500KB)")
		return
	}

	// Raster images only, sniffed from the bytes (never SVG).
	mime := http.DetectContentType(decoded)
	if !brandLogoMimes[mime] {
		writeBadRequest(w, "Logo must be a PNG, JPEG, WebP or GIF image")
		return
	}

	_, err = s.db.Exec("UPDATE brand_users SET logo_data = ?, logo_mime = ? WHERE id = ?", data, mime, bs.BrandUserID)
	if err != nil {
		dbError(w, err, "Failed to save logo")
		return
	}

	log.Printf("[brand] logo uploaded for brand_user %s (%d bytes, %s)", bs.BrandUserID, len(decoded), mime)
	writeJSON(w, http.StatusOK, map[string]string{"success": "true"})
}

// handleBrandLogoServe handles GET /brand/logo/ — serve a brand's logo image.
// Public endpoint (no auth required) so logos can be displayed in consumer-facing contexts.
func (s *Server) handleBrandLogoServe(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	// Extract brand_user_id from path: /brand/logo/123
	brandUserID := strings.TrimPrefix(r.URL.Path, "/brand/logo/")
	if brandUserID == "" {
		http.NotFound(w, r)
		return
	}

	var logoData, logoMime string
	err := s.db.QueryRow("SELECT COALESCE(logo_data,''), COALESCE(logo_mime,'') FROM brand_users WHERE id = ?", brandUserID).Scan(&logoData, &logoMime)
	if err != nil || logoData == "" {
		http.NotFound(w, r)
		return
	}

	decoded, err := base64.StdEncoding.DecodeString(logoData)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Serve raster images only. Rows stored before the upload sniffed its
	// bytes (an SVG, or other bytes under an image label) answer 404.
	served := http.DetectContentType(decoded)
	if !brandLogoMimes[logoMime] || !brandLogoMimes[served] {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", served)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "public, max-age=86400") // cache 24h
	w.Header().Set("Content-Length", strconv.Itoa(len(decoded)))
	w.Write(decoded)
}
