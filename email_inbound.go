package main

import (
	"encoding/json"
	"html"
	"log"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// =============================================================================
// INBOUND EMAIL TEXT AND THE LONG-EMAIL REPLY (Panel B, Item 1, 2026-12-05)
// =============================================================================
//
// A real email should not be dropped for length (owner decision, 2026-12-05).
// cleanInboundText strips what is not the message (reply history, forwarded
// header lines, quoted lines, signatures) before the cap is applied; text
// still over the cap is cut at a line (cutInboundText) and the sender gets
// one reply that says so.

// The reply. Constants with no interpolation: nothing from the inbound email
// ever reaches it.
const (
	inboundLongReplySubject = "Penny read only part of your email"
	inboundLongReplyText    = "Hi,\n\nYour email was too long for me to read all of it. I read the first part and added what I found to your list.\n\nTo add the rest, send it to me in a shorter email.\n\nOpen your list: https://groflo.rallytasks.com\n\nPenny"
	inboundLongReplyHTML    = `<p>Hi,</p><p>Your email was too long for me to read all of it. I read the first part and added what I found to your list.</p><p>To add the rest, send it to me in a shorter email.</p><p>Open your list: <a href="https://groflo.rallytasks.com">https://groflo.rallytasks.com</a></p><p>Penny</p>`
)

// inboundReplies tracks reply sends running off the request path, so tests
// can wait for them.
var inboundReplies sync.WaitGroup

var (
	reHTMLComment    = regexp.MustCompile(`(?s)<!--.*?-->`)
	reHTMLDropOpen   = regexp.MustCompile(`(?is)<(script|style|head|noscript|template|title|textarea)\b[^>]*>`)
	reHTMLHiddenOpen = regexp.MustCompile(`(?is)<(div|span|p|td|tr|table|center|font)\b[^>]*\bstyle\s*=\s*("[^"]*display\s*:\s*none[^"]*"|'[^']*display\s*:\s*none[^']*')[^>]*>`)
	reHTMLLineBreak  = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|li|tr|h[1-6])\s*>`)
	reHTMLTag        = regexp.MustCompile(`(?s)<[^>]*>`)
	reBlankRun       = regexp.MustCompile(`\n{3,}`)
	reOriginalMsg    = regexp.MustCompile(`(?i)^\s*-{2,}\s*original message\s*-{2,}\s*$`)
	reForwardMarker  = regexp.MustCompile(`(?i)^\s*(-{2,}\s*forwarded message\s*-{2,}|begin forwarded message:)\s*$`)
	reForwardSubject = regexp.MustCompile(`(?i)^\s*(fwd?):`)
	zeroWidth        = strings.NewReplacer("\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "")
	forwardHeaders   = []string{"from:", "date:", "sent:", "subject:", "to:", "cc:", "reply-to:"}
	deviceSignatures = []string{"sent from my iphone", "sent from my ipad", "sent from my android"}
)

// cleanInboundText returns the message an inbound email carries: the plain
// part (else the HTML part as text), normalized, without reply history,
// forwarded header lines, quoted lines or a signature. Pure.
func cleanInboundText(text, htmlBody, subject string) string {
	src := text
	if strings.TrimSpace(src) == "" && strings.TrimSpace(htmlBody) != "" {
		src = htmlToText(htmlBody)
	}

	// Normalize.
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.ReplaceAll(src, "\r", "\n")
	src = strings.ReplaceAll(src, "\u00a0", " ")
	src = zeroWidth.Replace(src)
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	lines = strings.Split(reBlankRun.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"), "\n")

	forward := reForwardSubject.MatchString(subject)
	lines = cutReplyHistory(lines, forward)
	lines = dropForwardHeaders(lines, forward)

	// Quoted lines.
	kept := lines[:0:0]
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), ">") {
			continue
		}
		kept = append(kept, l)
	}

	// Signature.
	out := kept[:0:0]
	for _, l := range kept {
		if l == "--" {
			break
		}
		low := strings.ToLower(strings.TrimSpace(l))
		if inStringList(deviceSignatures, low) || strings.HasPrefix(low, "get outlook for ") {
			continue
		}
		out = append(out, l)
	}

	return strings.TrimSpace(reBlankRun.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
}

// htmlToText turns an HTML body into plain lines: script, style and head are
// dropped with their content, block ends become line breaks, other tags go,
// entities are decoded.
func htmlToText(h string) string {
	// Comments first (Outlook's <!--[if mso]> blocks too); an unclosed
	// comment hides the rest.
	h = reHTMLComment.ReplaceAllString(h, "")
	if i := strings.Index(h, "<!--"); i >= 0 {
		h = h[:i]
	}
	// Non-content elements, each closed by its own tag name. An unclosed
	// script or style drops the rest; other unclosed ones lose the open tag.
	h = dropHTMLElements(h, reHTMLDropOpen, func(name string) bool { return name == "script" || name == "style" })
	// Inline display:none elements (preheaders). The element ends at the first
	// close tag of its own name, so a nested same-name element can leave some
	// hidden text behind, but visible text after the element is never dropped.
	h = dropHTMLElements(h, reHTMLHiddenOpen, func(string) bool { return false })
	h = reHTMLLineBreak.ReplaceAllString(h, "\n")
	h = reHTMLTag.ReplaceAllString(h, "")
	return html.UnescapeString(h)
}

// htmlCloseTags caches one close-tag regex per element name.
var htmlCloseTags sync.Map // name -> *regexp.Regexp

// dropHTMLElements removes, left to right, each element whose open tag
// matches open (submatch 1 is the tag name) through the first close tag of
// the same name. With no close tag, it drops the rest of h when
// dropRestIfUnclosed(name), else only the open tag.
func dropHTMLElements(h string, open *regexp.Regexp, dropRestIfUnclosed func(string) bool) string {
	pos := 0
	for pos < len(h) {
		loc := open.FindStringSubmatchIndex(h[pos:])
		if loc == nil {
			break
		}
		start, openEnd := pos+loc[0], pos+loc[1]
		name := strings.ToLower(h[pos+loc[2] : pos+loc[3]])
		re, ok := htmlCloseTags.Load(name)
		if !ok {
			re, _ = htmlCloseTags.LoadOrStore(name, regexp.MustCompile(`(?i)</`+regexp.QuoteMeta(name)+`\s*>`))
		}
		if c := re.(*regexp.Regexp).FindStringIndex(h[openEnd:]); c != nil {
			h = h[:start] + h[openEnd+c[1]:]
		} else if dropRestIfUnclosed(name) {
			h = h[:start]
		} else {
			h = h[:start] + h[openEnd:]
		}
		pos = start
	}
	return h
}

// cutReplyHistory drops everything from the first reply-history line: an
// "On ... wrote:" attribution (wrote: on the same line or one of the next
// two), an "Original Message" divider, or an Outlook From:/Sent: block that
// is not part of a forward.
func cutReplyHistory(lines []string, forward bool) []string {
	for i, l := range lines {
		if strings.HasPrefix(l, "On ") {
			for j := i; j < len(lines) && j <= i+2; j++ {
				if strings.HasSuffix(strings.TrimSpace(lines[j]), "wrote:") {
					return lines[:i]
				}
			}
		}
		if reOriginalMsg.MatchString(l) {
			return lines[:i]
		}
		if !forward && isOutlookHeaderBlock(lines, i) && !afterForwardMarker(lines, i) {
			return lines[:i]
		}
	}
	return lines
}

// isOutlookHeaderBlock reports whether lines[i] starts "From: " and one of
// the next 4 lines starts "Sent: " or "Date: ".
func isOutlookHeaderBlock(lines []string, i int) bool {
	if !strings.HasPrefix(lines[i], "From: ") {
		return false
	}
	for j := i + 1; j < len(lines) && j <= i+4; j++ {
		if strings.HasPrefix(lines[j], "Sent: ") || strings.HasPrefix(lines[j], "Date: ") {
			return true
		}
	}
	return false
}

// afterForwardMarker reports whether the nearest non-blank line above
// lines[i] is a forwarded-message marker.
func afterForwardMarker(lines []string, i int) bool {
	for j := i - 1; j >= 0; j-- {
		if strings.TrimSpace(lines[j]) == "" {
			continue
		}
		return reForwardMarker.MatchString(lines[j])
	}
	return false
}

// dropForwardHeaders removes each forwarded-message marker (and, in a
// forward, each From:/Sent: header block) with the header lines after it,
// keeping the forwarded content.
func dropForwardHeaders(lines []string, forward bool) []string {
	out := lines[:0:0]
	for i := 0; i < len(lines); i++ {
		marker := reForwardMarker.MatchString(lines[i])
		if !marker && !(forward && isOutlookHeaderBlock(lines, i)) {
			out = append(out, lines[i])
			continue
		}
		j := i
		if marker {
			j++
			for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
				j++
			}
		}
		for j < len(lines) && isForwardHeaderLine(lines[j]) {
			j++
		}
		i = j - 1
	}
	return out
}

func isForwardHeaderLine(l string) bool {
	low := strings.ToLower(strings.TrimLeft(l, " \t"))
	for _, h := range forwardHeaders {
		if strings.HasPrefix(low, h) {
			return true
		}
	}
	return false
}

func inStringList(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// cutInboundText returns s unchanged when it is at most maxParseTextChars
// runes. Otherwise it returns the first maxParseTextChars runes cut after the
// last newline (if that newline is at or after rune 4,000), else after the
// last space, else at the cap exactly, and true.
func cutInboundText(s string) (string, bool) {
	if utf8.RuneCountInString(s) <= maxParseTextChars {
		return s, false
	}
	r := []rune(s)[:maxParseTextChars]
	for i := len(r) - 1; i >= maxParseTextChars/2; i-- {
		if r[i] == '\n' {
			return string(r[:i+1]), true
		}
	}
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == ' ' {
			return string(r[:i+1]), true
		}
	}
	return string(r), true
}

// maxInboundHeaderBytes bounds the raw header block parsed for the reply
// checks; a larger block withholds the reply.
const maxInboundHeaderBytes = 256 << 10

var noReplyLocalParts = []string{"mailer-daemon", "postmaster", "noreply", "no-reply", "do-not-reply"}

// inboundReplyWithheldReason returns why no reply may go to this email, or ""
// when one may. rawHeaders is SendGrid's raw "headers" field, envelope its
// JSON envelope, from the authenticated From address. It fails closed: no
// headers, headers that do not parse, or no envelope sender withhold it.
func inboundReplyWithheldReason(rawHeaders, envelope, from string) string {
	if strings.TrimSpace(rawHeaders) == "" {
		return "no headers"
	}
	if len(rawHeaders) > maxInboundHeaderBytes {
		return "headers too large"
	}
	raw := strings.TrimRight(rawHeaders, "\r\n") + "\r\n\r\n"
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil || len(msg.Header) == 0 {
		return "headers do not parse"
	}
	h := msg.Header
	if v, ok := h[textproto.CanonicalMIMEHeaderKey("Auto-Submitted")]; ok {
		for _, s := range v {
			tok, _, _ := strings.Cut(s, ";")
			if !strings.EqualFold(strings.TrimSpace(tok), "no") {
				return "auto-submitted"
			}
		}
	}
	for _, s := range h["Precedence"] {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "bulk", "junk", "list", "auto_reply":
			return "precedence"
		}
	}
	for _, s := range h[textproto.CanonicalMIMEHeaderKey("X-Auto-Response-Suppress")] {
		for _, tok := range strings.Split(s, ",") {
			switch strings.ToLower(strings.TrimSpace(tok)) {
			case "all", "autoreply", "oof":
				return "auto-response-suppress"
			}
		}
	}
	if _, ok := h[textproto.CanonicalMIMEHeaderKey("List-Id")]; ok {
		return "list mail"
	}
	if _, ok := h[textproto.CanonicalMIMEHeaderKey("List-Unsubscribe")]; ok {
		return "list mail"
	}
	for _, s := range h[textproto.CanonicalMIMEHeaderKey("Return-Path")] {
		if strings.TrimSpace(s) == "<>" {
			return "null return path"
		}
	}
	var env struct {
		From string `json:"from"`
	}
	if err := json.Unmarshal([]byte(envelope), &env); err != nil || strings.TrimSpace(env.From) == "" {
		return "no envelope sender"
	}
	local, _, _ := strings.Cut(strings.ToLower(from), "@")
	if inStringList(noReplyLocalParts, local) {
		return "automated sender"
	}
	return ""
}

// validMessageID reports whether key is a Message-ID safe to echo in
// In-Reply-To and References: one <...> token, printable ASCII, no spaces.
func validMessageID(key string) bool {
	if len(key) < 3 || len(key) > 250 || key[0] != '<' || key[len(key)-1] != '>' {
		return false
	}
	for i := 1; i < len(key)-1; i++ {
		c := key[i]
		if c <= ' ' || c > '~' || c == '<' || c == '>' {
			return false
		}
	}
	return true
}

// addInboundReplyColumns adds the two reply guards (additive, nullable).
func addInboundReplyColumns(db dbExecer) {
	// One reply per inbound message: set by a conditional UPDATE before the send.
	addColumnIfNotExists(db, "inbound_emails", "replied_at", "TIMESTAMPTZ")
	// One reply per user per 24 hours.
	addColumnIfNotExists(db, "users", "last_email_reply_at", "TIMESTAMPTZ")
}

// claimInboundReply marks the claimed message replied (D1) and the user's
// daily reply used (D2) in one transaction, each a conditional UPDATE. It
// returns true only if both took; otherwise nothing changes.
func (s *Server) claimInboundReply(userID, messageKey string) bool {
	tx, err := s.db.Begin()
	if err != nil {
		log.Printf("[email] reply claim failed for user %s: %v", userID, err)
		return false
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE inbound_emails SET replied_at = NOW() WHERE user_id = ? AND message_key = ? AND replied_at IS NULL", userID, messageKey)
	if err != nil {
		log.Printf("[email] reply claim failed for user %s: %v", userID, err)
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		log.Printf("[email] reply withheld for user %s: already replied", userID)
		return false
	}
	res, err = tx.Exec("UPDATE users SET last_email_reply_at = NOW() WHERE id = ? AND (last_email_reply_at IS NULL OR last_email_reply_at < NOW() - INTERVAL '24 hours')", userID)
	if err != nil {
		log.Printf("[email] reply claim failed for user %s: %v", userID, err)
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		log.Printf("[email] reply withheld for user %s: one reply per 24 hours", userID)
		return false
	}
	if err := tx.Commit(); err != nil {
		log.Printf("[email] reply claim failed for user %s: %v", userID, err)
		return false
	}
	return true
}

// prepareLongEmailReply runs every reply guard for a claimed, parsed,
// cut message and returns the send to run after the response is written, or
// nil when no reply goes out. Logs name the user id and the reason only.
func (s *Server) prepareLongEmailReply(userID, to, messageKey, rawHeaders, envelope string) func() {
	if s.config.SendGridAPIKey == "" {
		log.Printf("[email] reply withheld for user %s: no SendGrid key", userID)
		return nil
	}
	if reason := inboundReplyWithheldReason(rawHeaders, envelope, to); reason != "" {
		log.Printf("[email] reply withheld for user %s: %s", userID, reason)
		return nil
	}
	if !s.claimInboundReply(userID, messageKey) {
		return nil
	}
	headers := map[string]string{"Auto-Submitted": "auto-replied"}
	if validMessageID(messageKey) {
		headers["In-Reply-To"] = messageKey
		headers["References"] = messageKey
	}
	return func() {
		inboundReplies.Add(1)
		go func() {
			defer inboundReplies.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[email] reply panicked for user %s: %v", userID, r)
				}
			}()
			// Claimed before the send and never retried: no reply beats two.
			if err := s.sendTransactionalEmailWithHeaders(to, inboundLongReplySubject, inboundLongReplyText, inboundLongReplyHTML, headers); err != nil {
				log.Printf("[email] reply failed for user %s: %s", userID, strings.ReplaceAll(err.Error(), to, "<address>"))
				return
			}
			log.Printf("[email] reply sent for user %s", userID)
		}()
	}
}
