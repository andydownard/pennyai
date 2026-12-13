package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// sendGridURL and sendGridHTTPClient are variables so tests can point the send
// path at a local server. The client has a timeout so a stalled SendGrid never
// blocks the caller (the brand digest loop) forever. It sends through the same
// transport as http.DefaultClient (see defaultClientTransport), so the send
// path behaves exactly as before apart from the timeout.
var (
	sendGridURL        = "https://api.sendgrid.com/v3/mail/send"
	sendGridHTTPClient = &http.Client{Timeout: 15 * time.Second, Transport: defaultClientTransport{}}
)

// defaultClientTransport sends each request through http.DefaultClient's
// Transport, read at call time, or http.DefaultTransport when that is nil.
// That is the transport http.DefaultClient.Do used, so anything that observes
// or replaces either one still sees every SendGrid request.
type defaultClientTransport struct{}

func (defaultClientTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t := http.DefaultClient.Transport; t != nil {
		return t.RoundTrip(r)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// sendTransactionalEmail sends an HTML email via SendGrid. subject and htmlBody
// are caller-provided; the from address is always noreply@groflo.io.
func (s *Server) sendTransactionalEmail(to, subject, htmlBody string) error {
	return s.sendTransactionalEmailWithHeaders(to, subject, "", htmlBody, nil)
}

// sendTransactionalEmailWithHeaders is sendTransactionalEmail with an
// optional plain-text part (sent first when not empty) and optional extra
// headers (personalizations[0].headers). With "" and nil the payload is the
// one sendTransactionalEmail has always sent.
func (s *Server) sendTransactionalEmailWithHeaders(to, subject, textBody, htmlBody string, headers map[string]string) error {
	return s.sendGridMail(to, subject, textBody, htmlBody, headers, false)
}

// sendPrivateLinkEmail sends an email whose link is a key (it works without
// signing in), with SendGrid's click tracking off, so the link is never
// rewritten through, or logged by, a tracking redirect.
func (s *Server) sendPrivateLinkEmail(to, subject, textBody, htmlBody string) error {
	return s.sendGridMail(to, subject, textBody, htmlBody, nil, true)
}

func (s *Server) sendGridMail(to, subject, textBody, htmlBody string, headers map[string]string, noClickTracking bool) error {
	personalization := map[string]interface{}{
		"to":      []map[string]string{{"email": to}},
		"subject": subject,
	}
	if len(headers) > 0 {
		personalization["headers"] = headers
	}
	content := []map[string]string{}
	if textBody != "" {
		content = append(content, map[string]string{"type": "text/plain", "value": textBody})
	}
	content = append(content, map[string]string{"type": "text/html", "value": htmlBody})
	payload := map[string]interface{}{
		"personalizations": []map[string]interface{}{personalization},
		"from": map[string]string{
			"email": "noreply@groflo.io",
			"name":  "Groflo",
		},
		"content": content,
	}
	if noClickTracking {
		payload["tracking_settings"] = map[string]interface{}{
			"click_tracking": map[string]bool{"enable": false, "enable_text": false},
		}
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest("POST", sendGridURL, strings.NewReader(string(body)))
	if err != nil {
		return fmt.Errorf("creating SendGrid request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+s.config.SendGridAPIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := sendGridHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("SendGrid request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("SendGrid %d: %s", resp.StatusCode, string(respBody))
	}
	return nil
}

// handleRetiredAuth answers every retired sign-in endpoint with 410 Gone.
func handleRetiredAuth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusGone, map[string]string{
		"error": "This sign-in method has been retired. Use Continue with Rally.",
	})
}

// handleRetiredTexting answers every retired texting endpoint with 410 Gone.
func handleRetiredTexting(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusGone, map[string]string{
		"error": "Texting is no longer part of Groflo.",
	})
}

// handleTestLogin handles POST /auth/test-login. TEST MODE ONLY: it mints a
// session with no credentials, for end-to-end tests. The route is registered
// only when TestMode is on, and the handler refuses again on its own so a
// future registration mistake cannot expose it.
//
// Request (optional): {"name":"Pat"}. Every call mints a new user; any other
// field, including a phone number, is ignored.
func (s *Server) handleTestLogin(w http.ResponseWriter, r *http.Request) {
	if !s.config.TestMode {
		writeNotFound(w, "Not found")
		return
	}
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeBadRequest(w, "Invalid request body")
		return
	}
	name := strings.TrimSpace(req.Name)

	user, err := createPhonelessTestUser(s.db, name)
	if err != nil {
		dbError(w, err, "Failed to sign in")
		return
	}

	token, err := s.sessions.CreateSession(user.ID, "", "test")
	if err != nil {
		dbError(w, err, "Failed to create session")
		return
	}
	setSessionCookie(w, s.config, token)
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "user_id": user.ID})
}

// createPhonelessTestUser mints a user with no phone and a solo household.
func createPhonelessTestUser(db *PGDB, name string) (User, error) {
	tx, err := db.Begin()
	if err != nil {
		return User{}, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback()
	id := uuid.New().String()
	if _, err := tx.Exec("INSERT INTO users (id, phone, name, penny_deals) VALUES (?, NULL, ?, 1)", id, name); err != nil {
		return User{}, fmt.Errorf("creating test user: %w", err)
	}
	hID, err := createSoloHouseholdTx(tx, id)
	if err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, fmt.Errorf("committing: %w", err)
	}
	return User{ID: id, Name: name, HouseholdID: hID}, nil
}

// handleAPIConfig handles GET /api/config (public, no auth)
func (s *Server) handleAPIConfig(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"clerk_enabled": clerkIsEnabled(),
	})
}

// handleLogout handles POST /auth/logout. An optional JSON body
// {"endpoint": "..."} names this browser's household nudges subscription.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	if cookie, err := r.Cookie("session"); err == nil {
		// The phone that signs out gets no household nudges; the person's other
		// devices keep theirs. A missing or unreadable body names no device.
		// If the device cannot be removed, keep the session and fail, so
		// sign-out can be tried again.
		var req struct {
			Endpoint string `json:"endpoint"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		if session, ok := s.sessions.GetSession(cookie.Value); ok {
			if err := s.forgetNudgeDevice(session.UserID, req.Endpoint); err != nil {
				dbError(w, err, "Couldn't sign out. Try again.")
				return
			}
		}
		s.sessions.DeleteSession(cookie.Value)
	}

	clearSessionCookie(w, s.config)

	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// handleMe handles GET /auth/me
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	cookie, err := r.Cookie("session")
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "Not logged in",
		})
		return
	}

	session, ok := s.sessions.GetSession(cookie.Value)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "Session expired",
		})
		return
	}

	resp := map[string]interface{}{
		"logged_in":            true,
		"user_id":              session.UserID,
		"auth_method":          session.AuthMethod,
		"is_admin":             s.isAdmin(session),
		"can_submit_feedback":  s.isAdmin(session),
	}

	// Include login_count and name for onboarding flow
	var loginCount int
	var userName string
	var householdID sql.NullInt64
	if err := s.db.QueryRow(
		"SELECT COALESCE(login_count, 0), COALESCE(name, ''), household_id FROM users WHERE id = ?",
		session.UserID,
	).Scan(&loginCount, &userName, &householdID); err != nil {
		// Never answer with a made-up household: the client drops its offline
		// check-off queue when the household changes.
		dbError(w, err, "We couldn't load your account. Please try again.")
		return
	}
	resp["login_count"] = loginCount
	// The client keeps its offline check-off queue per account and household
	// and drops it when either changes. null when the account has none.
	if householdID.Valid {
		resp["household_id"] = householdID.Int64
	} else {
		resp["household_id"] = nil
	}
	if userName != "" {
		resp["name"] = userName
	}

	// Include auth_methods array
	authMethods := []string{}
	rows, err := s.db.Query("SELECT DISTINCT provider FROM auth_methods WHERE user_id = ? ORDER BY provider", session.UserID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var provider string
			if rows.Scan(&provider) == nil {
				authMethods = append(authMethods, provider)
			}
		}
	}
	resp["auth_methods"] = authMethods

	writeJSON(w, http.StatusOK, resp)
}

// listItemColumns is the shared SELECT column list for list_items queries.
// The row's version comes next: Postgres gives a row a new xmin on every
// UPDATE, so a client can send back the version it saw and the server can
// refuse a write once the row has changed (release review #7). Then the
// check version (list_items.version, bumped on every change to checked; the
// offline check-off queue sends it back, Build req 7) and the brand of the
// paid swap accepted for this item ("Sponsored · Brand").
const listItemColumns = "li.id, li.name, li.brand, li.department, li.quantity, li.size, li.notes, li.source, li.checked, li.urgent, li.created_at, COALESCE(u.name,''), li.claimed_by, COALESCE(cu.name,''), li.swap_savings_cents, li.emoji, ckb.id, ckb.name, li.xmin::text, li.version, " +
	"COALESCE((SELECT bd.offer_brand FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id WHERE se.item_id = li.id AND se.action = 'accepted' ORDER BY se.id DESC LIMIT 1), '')"

// listItemJoins is the shared FROM/JOIN clause for list_items queries.
const listItemJoins = "list_items li JOIN users u ON u.id = li.user_id LEFT JOIN users cu ON cu.id = li.claimed_by" +
	// The checker is shown only while they are the owner or in the owner's
	// household, so a name never follows an item into another household.
	" LEFT JOIN users ckb ON ckb.id = li.checked_by AND (ckb.id = li.user_id OR ckb.household_id = u.household_id)"
