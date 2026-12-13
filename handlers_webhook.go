package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// =============================================================================
// EMAIL INGESTION (SendGrid Inbound Parse)
// =============================================================================

// extractEmail parses the single mailbox in a From header (RFC 5322, so a
// quoted display name cannot stand in for the address) and lowercases it.
// Anything that does not parse as exactly one address yields "".
// If only the display name is unreadable (an RFC 2047 charset Go does not
// know, an unquoted comma), the address in the closing <...> is used. That
// recovery needs the <...> part to parse on its own and the name to be plain
// phrase text: no quotes, comments, escapes, group or route syntax, brackets,
// '@' or control characters, so a malformed header is still refused.
func extractEmail(from string) string {
	from = strings.TrimSpace(from)
	addr, err := mail.ParseAddress(from)
	if err == nil {
		return strings.ToLower(addr.Address)
	}
	lt := strings.LastIndex(from, "<")
	if lt < 0 || !strings.HasSuffix(from, ">") || !plainDisplayName(from[:lt]) {
		return ""
	}
	addr, err = mail.ParseAddress(from[lt:])
	if err != nil {
		return ""
	}
	return strings.ToLower(addr.Address)
}

// plainDisplayName reports whether name holds only phrase text a sender's
// mail client might fail to encode: no RFC 5322 specials other than ',' and
// '.', and no control characters.
func plainDisplayName(name string) bool {
	for _, r := range name {
		if unicode.IsControl(r) || strings.ContainsRune(`"()<>@\;:[]`, r) {
			return false
		}
	}
	return true
}

// emailDomain is the lowercased part after the last '@', or "" if none.
func emailDomain(addr string) string {
	i := strings.LastIndex(addr, "@")
	if i < 0 || i == len(addr)-1 {
		return ""
	}
	return strings.ToLower(addr[i+1:])
}

// inboundSenderAuthenticated reports whether SendGrid's checks vouch for the
// From address: a DKIM pass whose signing domain is the From domain or a
// parent of it, or an SPF pass for an envelope sender on the From domain.
// dkim is SendGrid's "{@domain : result, ...}" field; envelope is its JSON
// envelope. Missing or malformed input is unauthenticated.
func inboundSenderAuthenticated(fromAddr, spf, dkim, envelope string) bool {
	fromDomain := emailDomain(fromAddr)
	if fromDomain == "" {
		return false
	}

	entries := strings.NewReplacer("{", ",", "}", ",").Replace(dkim)
	for _, entry := range strings.Split(entries, ",") {
		domain, result, ok := strings.Cut(entry, ":")
		if !ok {
			continue
		}
		domain = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "@"))
		if !strings.EqualFold(strings.TrimSpace(result), "pass") || !strings.Contains(domain, ".") {
			continue
		}
		if fromDomain == domain || strings.HasSuffix(fromDomain, "."+domain) {
			return true
		}
	}

	if !strings.EqualFold(strings.TrimSpace(spf), "pass") {
		return false
	}
	var env struct {
		From string `json:"from"`
	}
	if err := json.Unmarshal([]byte(envelope), &env); err != nil {
		return false
	}
	envAddr, err := mail.ParseAddress(strings.TrimSpace(env.From))
	if err != nil {
		return false
	}
	return emailDomain(envAddr.Address) == fromDomain
}

// inboundMessageKey names an inbound email for redelivery dedup: the
// Message-ID from SendGrid's raw "headers" field when there is one, otherwise
// "sha256:" plus the hex SHA-256 of from, subject, text and now's UTC date (so
// the same email resent on another day still counts).
func inboundMessageKey(headers, from, subject, text string, now time.Time) string {
	if strings.TrimSpace(headers) != "" {
		raw := strings.TrimRight(headers, "\r\n") + "\r\n\r\n"
		if msg, err := mail.ReadMessage(strings.NewReader(raw)); err == nil {
			if id := strings.TrimSpace(msg.Header.Get("Message-Id")); id != "" {
				return id
			}
		}
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{from, subject, text, now.UTC().Format("2006-01-02")}, "\x00")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// handleEmailWebhook handles POST /api/email — SendGrid Inbound Parse webhook.
func (s *Server) handleEmailWebhook(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	// Validate webhook secret (configured in SendGrid Inbound Parse URL as
	// ?secret=...) on every request. With no secret configured, everything is
	// rejected, except in TEST_MODE (Playwright; refused on Railway at boot).
	if s.config.EmailWebhookSecret != "" || !s.config.TestMode {
		secret := r.URL.Query().Get("secret")
		if secret == "" || s.config.EmailWebhookSecret == "" ||
			subtle.ConstantTimeCompare([]byte(secret), []byte(s.config.EmailWebhookSecret)) != 1 {
			log.Printf("[email] invalid webhook secret — rejecting request")
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
			return
		}
	}

	// Always return 200 so SendGrid doesn't retry
	defer func() {
		if w.Header().Get("Content-Type") == "" {
			w.WriteHeader(http.StatusOK)
		}
	}()

	// Limit request body to 10 MB
	r.Body = http.MaxBytesReader(w, r.Body, 10*1024*1024)

	// Parse multipart form (SendGrid sends multipart)
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		// Fall back to regular form parse
		if err := r.ParseForm(); err != nil {
			log.Printf("[email] error parsing form: %v", err)
			writeJSON(w, http.StatusOK, map[string]bool{"success": true})
			return
		}
	}

	from := extractEmail(r.FormValue("from"))
	// rawText names the message for redelivery dedup; the parser gets the
	// cleaned text built below.
	rawText := strings.TrimSpace(r.FormValue("text"))

	// Logs name lengths and user ids, never the sender or the text.
	log.Printf("[email] incoming: %d characters", utf8.RuneCountInString(rawText))

	if from == "" {
		log.Printf("[email] no from address")
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// The From header is only a claim; SendGrid's SPF and DKIM results must
	// vouch for it before it names a user.
	if !inboundSenderAuthenticated(from, r.FormValue("SPF"), r.FormValue("dkim"), r.FormValue("envelope")) {
		log.Printf("[email] unauthenticated sender, ignoring")
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// Look up user by email. users.email is not unique, so an address held
	// by more than one user names nobody.
	userID, matches, err := s.inboundEmailUser(from)
	if err != nil || matches != 1 {
		if matches > 1 {
			log.Printf("[email] sender matches several users, ignoring")
		} else {
			log.Printf("[email] unknown sender, ignoring")
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// A real email is not dropped for length (owner decision 2026-12-05).
	// The cap (maxParseTextChars, as POST /api/list/parse) applies to the
	// cleaned message: the plain part (else the HTML part as text) without
	// reply history, forwarded header lines, quoted lines or a signature.
	// Still over the cap, the first part, cut at a line, is processed, and
	// the sender may get one reply saying so (prepareLongEmailReply).
	text, textCut := cutInboundText(cleanInboundText(r.FormValue("text"), r.FormValue("html"), r.FormValue("subject")))
	if textCut {
		log.Printf("[email] long email for user %s: processing the first %d characters", userID, utf8.RuneCountInString(text))
	}

	// Collect all image attachments (max 5 MB each)
	const maxImageSize = maxImageBytes
	var images []string
	oversized := 0
	if r.MultipartForm != nil && r.MultipartForm.File != nil {
		for _, headers := range r.MultipartForm.File {
			for _, h := range headers {
				if h.Size > maxImageSize {
					oversized++
					continue
				}
				f, err := h.Open()
				if err != nil {
					continue
				}
				data, err := io.ReadAll(f)
				f.Close()
				if err != nil || len(data) == 0 {
					continue
				}
				ct := h.Header.Get("Content-Type")
				if strings.HasPrefix(ct, "image/") {
					images = append(images, fmt.Sprintf("data:%s;base64,%s", ct, base64.StdEncoding.EncodeToString(data)))
					if len(images) >= 5 {
						break
					}
				}
			}
		}
	}

	// A count, never a filename: attachment names are user text.
	if oversized > 0 {
		log.Printf("[email] skipped %d oversized attachment(s) for user %s", oversized, userID)
	}

	if text == "" && len(images) == 0 {
		log.Printf("[email] empty email for user %s, ignoring", userID)
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// Each email triggers a model call: cap them per user. A blocked email is
	// not claimed, so it is dropped rather than queued.
	if checkRateLimitBucket(&s.parseLimiter, "email:"+userID, time.Hour, 20) {
		log.Printf("[email] rate limited user %s, ignoring", userID)
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// Claim the message once per user (unique key, not check-then-act), so a
	// SendGrid redelivery adds nothing. Fail closed: no claim, no processing.
	// Without a Message-ID the key hashes the raw text; an HTML-only email
	// hashes its HTML body instead, so two of them do not collide.
	keyText := rawText
	if keyText == "" {
		keyText = strings.TrimSpace(r.FormValue("html"))
	}
	messageKey := inboundMessageKey(r.FormValue("headers"), from, r.FormValue("subject"), keyText, time.Now())
	res, err := s.db.Exec("INSERT INTO inbound_emails (user_id, message_key) VALUES (?, ?) ON CONFLICT DO NOTHING", userID, messageKey)
	if err != nil {
		log.Printf("[email] error claiming message for user %s: %v", userID, err)
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		log.Printf("[email] duplicate delivery, ignoring")
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// Parse items with Claude — all images in one shot
	parsed, err := s.cachedParseItems(s.config.AnthropicAPIKey, text, images)
	if err != nil {
		log.Printf("[email] error parsing items for user %s: %v", userID, err)
		// Release the claim so a later redelivery can be processed.
		if _, derr := s.db.Exec("DELETE FROM inbound_emails WHERE user_id = ? AND message_key = ?", userID, messageKey); derr != nil {
			log.Printf("[email] error releasing claim for user %s: %v", userID, derr)
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// Add items to user's list
	added, _ := addParsedItems(s.db, userID, parsed, "email")

	log.Printf("[email] added %d items for user %s", len(added), userID)

	// Only a claimed, parsed message whose text was cut may get a reply, to
	// the authenticated From address alone. The guards (and the per-message
	// and per-user claims) run now; the send runs after the 200 is written.
	var sendReply func()
	if textCut {
		sendReply = s.prepareLongEmailReply(userID, from, messageKey, r.FormValue("headers"), r.FormValue("envelope"))
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
	if sendReply != nil {
		sendReply()
	}
}

// inboundEmailUser returns the id of the user whose email is addr and how
// many users matched (at most 2). The id is meaningful only when matches is 1.
func (s *Server) inboundEmailUser(addr string) (userID string, matches int, err error) {
	rows, err := s.db.Query("SELECT id FROM users WHERE LOWER(email) = LOWER(?) LIMIT 2", addr)
	if err != nil {
		return "", 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", 0, err
		}
		userID = id
		matches++
	}
	if err := rows.Err(); err != nil {
		return "", 0, err
	}
	return userID, matches, nil
}
