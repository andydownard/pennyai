package main

// Household nudges (FIX_LIST build requirement 8). Owner decision: household
// web push only, opt-in, off by default, and exactly two nudges:
//
//   - "Someone in your household is at the store": a member opened Store
//     Mode, which calls POST /api/household/at-store.
//   - "Someone in your household added N items": list adds, grouped into one
//     nudge per member per 30 minutes (sendAddedNudges, every minute).
//
// No marketing pushes and no phone numbers: Web Push with VAPID keys only.
// Nudges are fully off, every path a quiet no-op, unless VAPID_PUBLIC_KEY,
// VAPID_PRIVATE_KEY and VAPID_SUBJECT are all set and valid (vapidFromEnv).
//
// A device is one browser's push subscription (push_subscriptions). The
// Household nudges switch registers this device or removes it; signing out
// removes the device that signed out, and a push service answering 404 or
// 410 removes that one. Before each send, claimNudge records it in
// household_nudges in the same statement that checks the sender and the
// recipient still share a household and the recipient still has a device:
// one send per event per recipient, held in the database, so a retry, a
// restart or a second server cannot send it again. Right before each push to
// one device, stillNudgeable checks the household and that device again.

import (
	"bytes"
	"crypto/ecdh"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const (
	nudgeAtStore = "at_store"
	nudgeAdded   = "added"

	// nudgeWho names the sender. Groflo does not know how members are
	// related, so a nudge never guesses "partner", and it shows on a lock
	// screen, so it names no one.
	nudgeWho = "Someone in your household"

	// A burst of adds becomes one nudge once the member has added nothing
	// for addedNudgeQuiet.
	addedNudgeQuiet = 3 * time.Minute

	// A user keeps at most this many devices; a new one past the cap
	// replaces the oldest.
	maxNudgeDevicesPerUser = 10
)

// nudgeKind is how one kind of nudge is paced and delivered.
type nudgeKind struct {
	window  time.Duration   // at most one per member per recipient per window
	ttl     int             // seconds a push service keeps it for a phone that is off
	urgency webpush.Urgency // empty: the push service's normal
}

var nudgeKinds = map[string]nudgeKind{
	// Two hours, so leaving and reopening Store Mode on one trip does not
	// nudge twice. It matters only during the trip: urgent, and dropped
	// after 30 minutes.
	nudgeAtStore: {window: 2 * time.Hour, ttl: 30 * 60, urgency: webpush.UrgencyHigh},
	// The owner's 30 minutes.
	nudgeAdded: {window: 30 * time.Minute, ttl: 60 * 60},
}

// nudgeText is the whole nudge: it is the notification's title.
func nudgeText(kind string, n int) string {
	if kind == nudgeAtStore {
		return nudgeWho + " is at the store"
	}
	return fmt.Sprintf("%s added %d item%s", nudgeWho, n, pluralS(n))
}

// =============================================================================
// VAPID settings
// =============================================================================

// vapidConfig is the Web Push setup from VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY
// and VAPID_SUBJECT. The zero value means household nudges are off.
type vapidConfig struct {
	PublicKey  string // base64url P-256 public key; browsers subscribe with it
	PrivateKey string // base64url P-256 private key; signs each push. Never logged.
	Subject    string // "mailto:" address or https URL the push services can reach
	// problem says why nudges are off when the settings are partly set or
	// invalid. Empty when all three are unset: that is how nudges stay off.
	problem string
}

// pushOn reports whether household nudges are on.
func (c Config) pushOn() bool {
	return c.VAPID.PublicKey != "" && c.VAPID.PrivateKey != "" && c.VAPID.Subject != ""
}

// vapidFromEnv reads the VAPID settings. It keeps them only when all three
// are set, the keys are one P-256 key pair in base64url, and the subject is a
// mailto: address or an https URL; keys come back unpadded and the subject
// in the form push services expect. Otherwise it keeps none, so nudges stay
// off, and problem says why (never quoting a key).
func vapidFromEnv(getenv func(string) string) vapidConfig {
	pubText := strings.TrimSpace(getenv("VAPID_PUBLIC_KEY"))
	privText := strings.TrimSpace(getenv("VAPID_PRIVATE_KEY"))
	subjectText := strings.TrimSpace(getenv("VAPID_SUBJECT"))
	off := func(why string) vapidConfig {
		return vapidConfig{problem: "Household nudges are off: " + why}
	}
	switch {
	case pubText == "" && privText == "" && subjectText == "":
		return vapidConfig{}
	case pubText == "" || privText == "" || subjectText == "":
		return off("set all three of VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY and VAPID_SUBJECT, or none.")
	}
	pub, err := decodeB64URL(pubText)
	if err != nil {
		return off("VAPID_PUBLIC_KEY is not base64url.")
	}
	raw, err := decodeB64URL(privText)
	if err != nil {
		return off("VAPID_PRIVATE_KEY is not base64url.")
	}
	priv, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		return off("VAPID_PRIVATE_KEY is not a P-256 private key.")
	}
	if !bytes.Equal(priv.PublicKey().Bytes(), pub) {
		return off("VAPID_PUBLIC_KEY is not the public half of VAPID_PRIVATE_KEY.")
	}
	subject, ok := vapidSubject(subjectText)
	if !ok {
		return off("VAPID_SUBJECT must be mailto: and one address, or an https URL.")
	}
	return vapidConfig{
		PublicKey:  base64.RawURLEncoding.EncodeToString(pub),
		PrivateKey: base64.RawURLEncoding.EncodeToString(raw),
		Subject:    subject,
	}
}

// vapidSubject returns s as push services want it: a lower-case "mailto:"
// with one bare address, or an https URL with a host.
func vapidSubject(s string) (string, bool) {
	if len(s) > len("mailto:") && strings.EqualFold(s[:len("mailto:")], "mailto:") {
		addr := s[len("mailto:"):]
		parsed, err := mail.ParseAddress(addr)
		if err != nil || parsed.Address != addr {
			return "", false
		}
		return "mailto:" + addr, true
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", false
	}
	return s, true
}

// decodeB64URL decodes base64url with or without "=" padding, the form
// browsers and key generators use for push keys.
func decodeB64URL(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// =============================================================================
// Devices
// =============================================================================

// pushDevice is one browser's push subscription, as PushSubscription.toJSON()
// sends it.
type pushDevice struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// pushServiceHosts are the push services browsers use: FCM (Chrome, Edge on
// Android, Samsung Internet, Opera), Mozilla's (Firefox) and Apple's
// (Safari). Windows push (WNS) has regional hosts under notify.windows.com.
// The server posts only to these, never to an address a client made up, so
// a subscription cannot point the server at an internal host.
var pushServiceHosts = map[string]bool{
	"fcm.googleapis.com":                true,
	"updates.push.services.mozilla.com": true,
	"web.push.apple.com":                true,
}

// canonical returns d in the one form the server stores, and whether it is
// a subscription the server will send to: an https URL on a known push
// service with a path and no fragment (a fragment never reaches the service,
// so two rows could name one subscription), a P-256 public key on the curve
// and a 16-byte auth secret, both base64url without padding.
func (d pushDevice) canonical() (pushDevice, bool) {
	if len(d.Endpoint) > 2048 || strings.Contains(d.Endpoint, "#") {
		return d, false
	}
	u, err := url.Parse(d.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || strings.Trim(u.Path, "/") == "" {
		return d, false
	}
	host := strings.ToLower(u.Hostname())
	wns := strings.HasSuffix(host, ".notify.windows.com") && !strings.HasPrefix(host, ".")
	if !pushServiceHosts[host] && !wns {
		return d, false
	}
	key, err := decodeB64URL(d.Keys.P256dh)
	if err != nil {
		return d, false
	}
	if _, err := ecdh.P256().NewPublicKey(key); err != nil {
		return d, false
	}
	auth, err := decodeB64URL(d.Keys.Auth)
	if err != nil || len(auth) != 16 {
		return d, false
	}
	d.Keys.P256dh = base64.RawURLEncoding.EncodeToString(key)
	d.Keys.Auth = base64.RawURLEncoding.EncodeToString(auth)
	return d, true
}

// deviceHash names a device by the SHA-256 of its endpoint, hex. The app
// asks about its device this way, so the endpoint, a capability URL, never
// travels in a URL (and so never in a log or a browser trace).
func deviceHash(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

// errNudgeDeviceTaken: the endpoint is registered to another account. The
// browser must make a fresh subscription; a device never changes hands.
var errNudgeDeviceTaken = errors.New("push subscription belongs to another account")

// registerNudgeDevice stores dev for userID in one transaction, under a
// per-user lock so concurrent registrations cannot pass the cap: the device,
// then the cap, which drops the user's oldest devices past
// maxNudgeDevicesPerUser. A device registered to another account is left
// alone (errNudgeDeviceTaken).
func (s *Server) registerNudgeDevice(userID string, dev pushDevice) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "push_subscriptions:"+userID); err != nil {
		return err
	}
	res, err := tx.Exec(
		`INSERT INTO push_subscriptions (endpoint, user_id, p256dh, auth, registered_at) VALUES (?, ?, ?, ?, NOW())
		 ON CONFLICT (endpoint) DO UPDATE SET p256dh = EXCLUDED.p256dh, auth = EXCLUDED.auth, registered_at = EXCLUDED.registered_at
		 WHERE push_subscriptions.user_id = EXCLUDED.user_id`,
		dev.Endpoint, userID, dev.Keys.P256dh, dev.Keys.Auth,
	)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errNudgeDeviceTaken
	}
	if _, err := tx.Exec(
		`DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint NOT IN (
		   SELECT endpoint FROM push_subscriptions WHERE user_id = ? ORDER BY registered_at DESC, endpoint LIMIT ?)`,
		userID, userID, maxNudgeDevicesPerUser,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// nudgeDevices returns userID's registered devices.
func (s *Server) nudgeDevices(userID string) []pushDevice {
	rows, err := s.db.Query("SELECT endpoint, p256dh, auth FROM push_subscriptions WHERE user_id = ?", userID)
	if err != nil {
		log.Printf("[nudge] reading devices failed: %v", err)
		return nil
	}
	defer rows.Close()
	var out []pushDevice
	for rows.Next() {
		var d pushDevice
		if err := rows.Scan(&d.Endpoint, &d.Keys.P256dh, &d.Keys.Auth); err == nil {
			out = append(out, d)
		}
	}
	return out
}

// forgetNudgeDevice removes the device of userID with this endpoint, if any.
// Sign-out calls it with the endpoint the signing-out browser registered, so
// that phone gets no household nudges and the person's other devices keep
// theirs (owner decision 2026-12-13).
func (s *Server) forgetNudgeDevice(userID, endpoint string) error {
	if endpoint == "" {
		return nil
	}
	_, err := s.db.Exec("DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?", userID, endpoint)
	return err
}

// =============================================================================
// Handlers
// =============================================================================

// handleHouseholdNudges serves /api/household/nudges, the Household nudges
// switch for this device:
//
//	GET ?device=  {"public_key", "on"}: the VAPID public key the browser
//	              subscribes with, and whether the device whose endpoint has
//	              this SHA-256 (deviceHash) is registered to the caller
//	PUT           the subscription (PushSubscription.toJSON()): register this
//	              device. The same body again changes nothing; an endpoint
//	              registered to another account answers 409.
//	DELETE        {"endpoint"}: remove this device. Twice is fine.
//
// With push off every method answers 404, and the switch stays hidden.
func (s *Server) handleHouseholdNudges(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodPut, http.MethodDelete:
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if !s.config.pushOn() {
		writeNotFound(w, "Household nudges are off")
		return
	}
	if r.Method == http.MethodGet {
		on := false
		if device := r.URL.Query().Get("device"); device != "" {
			for _, d := range s.nudgeDevices(session.UserID) {
				on = on || deviceHash(d.Endpoint) == device
			}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"public_key": s.config.VAPID.PublicKey, "on": on})
		return
	}

	// Turning off has its own allowance, so turning on can never block it.
	limit := "nudges"
	if r.Method == http.MethodDelete {
		limit = "nudges-off"
	}
	if s.socialRateLimited(w, limit, session.UserID) {
		return
	}
	var dev pushDevice
	if !decodeJSON(w, r, &dev) {
		return
	}
	if r.Method == http.MethodDelete {
		if _, err := s.db.Exec("DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?", session.UserID, dev.Endpoint); err != nil {
			dbError(w, err, "Failed to turn off household nudges")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"on": false})
		return
	}
	dev, ok = dev.canonical()
	if !ok {
		writeBadRequest(w, "Invalid push subscription")
		return
	}
	if err := s.registerNudgeDevice(session.UserID, dev); errors.Is(err, errNudgeDeviceTaken) {
		writeConflict(w, "This browser's push subscription belongs to another account")
		return
	} else if err != nil {
		dbError(w, err, "Failed to turn on household nudges")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"on": true})
}

// handleAtStore handles POST /api/household/at-store with a JSON body ({}).
// Store Mode calls it when it opens: the caller's household gets "Someone in
// your household is at the store", at most once per member per two hours.
// The JSON body keeps other sites from firing it with a plain form post (a
// JSON content type needs a CORS preflight). It answers 200 with push off
// too, so Store Mode never sees an error.
func (s *Server) handleAtStore(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	var body struct{}
	if !decodeJSON(w, r, &body) {
		return
	}
	if s.config.pushOn() {
		if s.socialRateLimited(w, "atstore", session.UserID) {
			return
		}
		s.sendNudge(nudgeAtStore, session.UserID, s.dbNow())
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// =============================================================================
// Sending
// =============================================================================

// sharesHousehold is true while the members in its two parameters, sender
// then recipient, are two different people in one household.
const sharesHousehold = `EXISTS (SELECT 1 FROM household_members me
	JOIN household_members them ON them.household_id = me.household_id AND them.user_id <> me.user_id
	WHERE me.user_id = ? AND them.user_id = ?)`

// memberAdds is the FROM and WHERE of a member's list adds (new items, and
// checked items put back) of items now on that member's household list, the
// member being im.user_id. An item left behind in a household the member has
// since left does not count. Every list add is recorded this way
// (upsertListItemTx), so no add handler needs a hook.
const memberAdds = ` FROM item_modifications im
	JOIN list_items li ON li.id = im.item_id
	JOIN household_members owner ON owner.user_id = li.user_id
	JOIN household_members adder ON adder.user_id = im.user_id AND adder.household_id = owner.household_id
	WHERE im.action IN ('added', 're-added')`

// dbNow is the database's clock, the one item_modifications.created_at uses,
// so the quiet wait and the windows are measured on one clock.
func (s *Server) dbNow() time.Time {
	var now time.Time
	if err := s.db.QueryRow("SELECT NOW()").Scan(&now); err != nil {
		return time.Now()
	}
	return now
}

// sendAddedNudges looks for members who added items in the last hour, have
// added nothing for addedNudgeQuiet, and have someone in their household who
// opts in, and nudges each of them (sendNudge decides who hears and what N
// is). main runs it every minute while push is on.
func (s *Server) sendAddedNudges(now time.Time) {
	if !s.config.pushOn() {
		return
	}
	rows, err := s.db.Query(
		`SELECT im.user_id`+memberAdds+` AND im.created_at > ?
		   AND EXISTS (SELECT 1 FROM household_members them JOIN push_subscriptions d ON d.user_id = them.user_id
		               WHERE them.household_id = adder.household_id AND them.user_id <> im.user_id)
		 GROUP BY im.user_id
		 HAVING MAX(im.created_at) <= ?`,
		now.Add(-2*nudgeKinds[nudgeAdded].window), now.Add(-addedNudgeQuiet),
	)
	if err != nil {
		log.Printf("[nudge] reading list adds failed: %v", err)
		return
	}
	var senders []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			senders = append(senders, id)
		}
	}
	rows.Close()
	for _, id := range senders {
		s.sendNudge(nudgeAdded, id, now)
	}
}

// unreportedAdds counts the items senderID added that recipientID has not
// been told about: since the last "added" nudge from senderID reached them,
// or over the last 30 minutes when that was more than an hour ago or never.
func (s *Server) unreportedAdds(senderID, recipientID string, now time.Time) int {
	window := nudgeKinds[nudgeAdded].window
	since := now.Add(-window)
	var last time.Time
	if err := s.db.QueryRow(
		"SELECT sent_at FROM household_nudges WHERE kind = ? AND sender_id = ? AND recipient_id = ?",
		nudgeAdded, senderID, recipientID,
	).Scan(&last); err == nil && last.After(now.Add(-2*window)) {
		since = last
	}
	var n int
	if err := s.db.QueryRow(
		"SELECT COUNT(DISTINCT im.item_id)"+memberAdds+" AND im.user_id = ? AND im.created_at > ? AND im.created_at <= ?",
		senderID, since, now,
	).Scan(&n); err != nil {
		log.Printf("[nudge] counting list adds failed: %v", err)
		return 0
	}
	return n
}

// sendNudge sends a nudge of kind from senderID to every other member of the
// sender's household who has a device registered. An "added" nudge skips a
// recipient with nothing new to hear. Each recipient is claimed first
// (claimNudge), then gets the nudge on each device at once, each push
// checked again right before it goes (stillNudgeable). Nothing is retried:
// a lost nudge is better than a repeated one.
func (s *Server) sendNudge(kind, senderID string, now time.Time) {
	if !s.config.pushOn() {
		return
	}
	rows, err := s.db.Query(
		`SELECT DISTINCT d.user_id FROM push_subscriptions d
		 JOIN household_members them ON them.user_id = d.user_id
		 JOIN household_members me ON me.household_id = them.household_id
		 WHERE me.user_id = ? AND d.user_id <> ?`,
		senderID, senderID,
	)
	if err != nil {
		log.Printf("[nudge] reading the household failed: %v", err)
		return
	}
	var recipients []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			recipients = append(recipients, id)
		}
	}
	rows.Close()

	for _, recipientID := range recipients {
		n := 0
		if kind == nudgeAdded {
			if n = s.unreportedAdds(senderID, recipientID, now); n == 0 {
				continue
			}
		}
		if !s.claimNudge(kind, senderID, recipientID, now) {
			continue
		}
		payload, _ := json.Marshal(map[string]string{"title": nudgeText(kind, n)})
		var wg sync.WaitGroup
		for _, dev := range s.nudgeDevices(recipientID) {
			wg.Add(1)
			go func(dev pushDevice) {
				defer wg.Done()
				defer recoverBackground("nudge push")
				if s.stillNudgeable(senderID, recipientID, dev.Endpoint) {
					s.pushTo(kind, dev, payload)
				}
			}(dev)
		}
		wg.Wait()
	}
}

// claimNudge records that a nudge of kind from senderID reaches recipientID
// at now, and reports whether the caller may send it. One statement does it
// all, so two requests or two servers cannot both win. It claims only while
// the sender and the recipient are two members of one household and the
// recipient still has a device, and only when no nudge of this kind from
// this sender reached the recipient within the kind's window.
func (s *Server) claimNudge(kind, senderID, recipientID string, now time.Time) bool {
	var sentAt time.Time
	err := s.db.QueryRow(
		`INSERT INTO household_nudges (kind, sender_id, recipient_id, sent_at)
		 SELECT ?::TEXT, ?::TEXT, ?::TEXT, ?::TIMESTAMPTZ
		 WHERE `+sharesHousehold+`
		   AND EXISTS (SELECT 1 FROM push_subscriptions WHERE user_id = ?)
		 ON CONFLICT (kind, sender_id, recipient_id) DO UPDATE SET sent_at = EXCLUDED.sent_at
		 WHERE household_nudges.sent_at <= ?
		 RETURNING sent_at`,
		kind, senderID, recipientID, now,
		senderID, recipientID,
		recipientID,
		now.Add(-nudgeKinds[kind].window),
	).Scan(&sentAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("[nudge] claim failed: %v", err)
	}
	return err == nil
}

// stillNudgeable checks, right before a push goes to one device, that the
// sender and the recipient still share a household and that the device is
// still registered to the recipient.
func (s *Server) stillNudgeable(senderID, recipientID, endpoint string) bool {
	var ok bool
	err := s.db.QueryRow(
		"SELECT "+sharesHousehold+" AND EXISTS (SELECT 1 FROM push_subscriptions WHERE user_id = ? AND endpoint = ?)",
		senderID, recipientID, recipientID, endpoint,
	).Scan(&ok)
	return err == nil && ok
}

// pushHTTPClient posts to the push services. Transport stays nil so requests
// go through http.DefaultTransport (and the test suite's egress guard). It
// never follows a redirect: the server posts only to the push service host
// the subscription named.
var pushHTTPClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// pushTo sends payload to one device. A device the push service no longer
// knows (404 or 410) is removed. Only the status is logged: an endpoint is a
// capability URL and never goes to the log.
func (s *Server) pushTo(kind string, dev pushDevice, payload []byte) {
	send := s.pushSend
	if send == nil {
		send = s.sendWebPush
	}
	status, err := send(dev, kind, payload)
	switch {
	case err != nil:
		log.Printf("[nudge] push failed: %v", stripURLFromError(err))
	case status == http.StatusNotFound || status == http.StatusGone:
		if _, err := s.db.Exec("DELETE FROM push_subscriptions WHERE endpoint = ?", dev.Endpoint); err != nil {
			log.Printf("[nudge] removing a gone device failed: %v", err)
		}
	case status >= 300:
		log.Printf("[nudge] push service answered %d", status)
	}
}

// sendWebPush encrypts payload for dev (RFC 8291), signs it with the VAPID key
// (RFC 8292), posts it to the push service with the kind's TTL and urgency,
// and returns the service's status.
func (s *Server) sendWebPush(dev pushDevice, kind string, payload []byte) (int, error) {
	resp, err := webpush.SendNotification(payload, &webpush.Subscription{
		Endpoint: dev.Endpoint,
		Keys:     webpush.Keys{P256dh: dev.Keys.P256dh, Auth: dev.Keys.Auth},
	}, &webpush.Options{
		HTTPClient: pushHTTPClient,
		// The library adds "mailto:" to anything that is not an https URL.
		Subscriber:      strings.TrimPrefix(s.config.VAPID.Subject, "mailto:"),
		VAPIDPublicKey:  s.config.VAPID.PublicKey,
		VAPIDPrivateKey: s.config.VAPID.PrivateKey,
		TTL:             nudgeKinds[kind].ttl,
		Urgency:         nudgeKinds[kind].urgency,
	})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}
