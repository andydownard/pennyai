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
// removes all of the user's devices, and a push service answering 404 or 410
// removes that one. Before each send, claimNudge records it in
// household_nudges in the same statement that checks the sender and the
// recipient still share a household and the recipient still has a device:
// one send per event per recipient, held in the database, so a retry, a
// restart or a second server cannot send it again.

import (
	"bytes"
	"crypto/ecdh"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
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
	addedNudgeQuiet = time.Minute

	// A push service drops a nudge the device has not collected in an hour.
	nudgeTTLSeconds = 3600

	// A user keeps at most this many devices; a new one past the cap
	// replaces the oldest.
	maxNudgeDevicesPerUser = 10
)

// nudgeWindow is how long a sent nudge of each kind holds back the next one
// of that kind from the same member to the same recipient. "added" is the
// owner's 30 minutes. "at_store" is two hours, so leaving and reopening
// Store Mode on one trip does not nudge twice.
var nudgeWindow = map[string]time.Duration{
	nudgeAtStore: 2 * time.Hour,
	nudgeAdded:   30 * time.Minute,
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
	Subject    string // mailto: address or https URL the push services can reach
	// problem says why nudges are off when the settings are partly set or
	// invalid. Empty when all three are unset: that is how nudges stay off.
	problem string
}

// pushOn reports whether household nudges are on.
func (c Config) pushOn() bool {
	return c.VAPID.PublicKey != "" && c.VAPID.PrivateKey != "" && c.VAPID.Subject != ""
}

// vapidFromEnv reads the VAPID settings. It keeps them only when all three
// are set, the keys are one P-256 key pair in base64url, and the subject is
// a mailto: address or an https URL. Otherwise it keeps none, so nudges stay
// off, and problem says why (never quoting a key).
func vapidFromEnv(getenv func(string) string) vapidConfig {
	v := vapidConfig{
		PublicKey:  strings.TrimSpace(getenv("VAPID_PUBLIC_KEY")),
		PrivateKey: strings.TrimSpace(getenv("VAPID_PRIVATE_KEY")),
		Subject:    strings.TrimSpace(getenv("VAPID_SUBJECT")),
	}
	off := func(why string) vapidConfig {
		return vapidConfig{problem: "Household nudges are off: " + why}
	}
	switch {
	case v.PublicKey == "" && v.PrivateKey == "" && v.Subject == "":
		return vapidConfig{}
	case v.PublicKey == "" || v.PrivateKey == "" || v.Subject == "":
		return off("set all three of VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY and VAPID_SUBJECT, or none.")
	}
	pub, err := decodeB64URL(v.PublicKey)
	if err != nil {
		return off("VAPID_PUBLIC_KEY is not base64url.")
	}
	raw, err := decodeB64URL(v.PrivateKey)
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
	if s := strings.TrimPrefix(v.Subject, "mailto:"); !strings.HasPrefix(s, "https://") && !strings.Contains(s, "@") {
		return off("VAPID_SUBJECT must be a mailto: address or an https URL.")
	}
	return v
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
	"android.googleapis.com":            true,
	"updates.push.services.mozilla.com": true,
	"web.push.apple.com":                true,
}

// valid reports whether d is a subscription the server will send to: an
// https endpoint on a known push service, a P-256 public key on the curve
// and a 16-byte auth secret.
func (d pushDevice) valid() bool {
	if len(d.Endpoint) > 2048 {
		return false
	}
	u, err := url.Parse(d.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if !pushServiceHosts[host] && !strings.HasSuffix(host, ".notify.windows.com") {
		return false
	}
	key, err := decodeB64URL(d.Keys.P256dh)
	if err != nil {
		return false
	}
	if _, err := ecdh.P256().NewPublicKey(key); err != nil {
		return false
	}
	auth, err := decodeB64URL(d.Keys.Auth)
	return err == nil && len(auth) == 16
}

// registerNudgeDevice stores dev for userID in one transaction: the device,
// moved to userID if another account registered this browser before, then
// the cap, which drops the user's oldest devices past maxNudgeDevicesPerUser.
func (s *Server) registerNudgeDevice(userID string, dev pushDevice) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(
		`INSERT INTO push_subscriptions (endpoint, user_id, p256dh, auth, registered_at) VALUES (?, ?, ?, ?, NOW())
		 ON CONFLICT (endpoint) DO UPDATE SET user_id = EXCLUDED.user_id, p256dh = EXCLUDED.p256dh,
		   auth = EXCLUDED.auth, registered_at = EXCLUDED.registered_at`,
		dev.Endpoint, userID, dev.Keys.P256dh, dev.Keys.Auth,
	); err != nil {
		return err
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

// forgetNudgeDevices removes every device userID registered. Sign-out calls
// it, so a signed-out phone gets no household nudges.
func (s *Server) forgetNudgeDevices(userID string) {
	if _, err := s.db.Exec("DELETE FROM push_subscriptions WHERE user_id = ?", userID); err != nil {
		log.Printf("[nudge] removing devices at sign-out failed: %v", err)
	}
}

// =============================================================================
// Handlers
// =============================================================================

// handleHouseholdNudges serves /api/household/nudges, the Household nudges
// switch for this device:
//
//	GET ?endpoint=  {"public_key", "on"}: the VAPID public key the browser
//	                subscribes with, and whether this device is registered
//	PUT             the subscription (PushSubscription.toJSON()): register
//	                this device. The same body again changes nothing.
//	DELETE          {"endpoint"}: remove this device. Twice is fine.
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
		if endpoint := r.URL.Query().Get("endpoint"); endpoint != "" {
			if err := s.db.QueryRow(
				"SELECT EXISTS (SELECT 1 FROM push_subscriptions WHERE user_id = ? AND endpoint = ?)",
				session.UserID, endpoint,
			).Scan(&on); err != nil {
				dbError(w, err, "Failed to load household nudges")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"public_key": s.config.VAPID.PublicKey, "on": on})
		return
	}

	if s.socialRateLimited(w, "nudges", session.UserID) {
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
	if !dev.valid() {
		writeBadRequest(w, "Invalid push subscription")
		return
	}
	if err := s.registerNudgeDevice(session.UserID, dev); err != nil {
		dbError(w, err, "Failed to turn on household nudges")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"on": true})
}

// handleAtStore handles POST /api/household/at-store. Store Mode calls it when
// it opens: the caller's household gets "Someone in your household is at the
// store", at most once per member per two hours. It answers 200 with push
// off too, so Store Mode never sees an error.
func (s *Server) handleAtStore(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if s.config.pushOn() {
		if s.socialRateLimited(w, "atstore", session.UserID) {
			return
		}
		s.sendNudge(nudgeAtStore, session.UserID, 0, time.Now())
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// =============================================================================
// Sending
// =============================================================================

// sendAddedNudges sends "added N items" for every member who added items in
// the last 30 minutes and has added nothing for addedNudgeQuiet, when someone
// in their household opts in. N counts the items added in those 30 minutes.
// claimNudge allows one such nudge per member per recipient per 30 minutes,
// so adds made inside the 30 minutes go out together once they are up, and
// none is counted twice. Every list add records "added" or "re-added" in
// item_modifications (upsertListItemTx), so no add handler needs a hook.
// main runs it every minute while push is on.
func (s *Server) sendAddedNudges(now time.Time) {
	if !s.config.pushOn() {
		return
	}
	rows, err := s.db.Query(
		`SELECT im.user_id, COUNT(DISTINCT im.item_id) FROM item_modifications im
		 WHERE im.action IN ('added', 're-added') AND im.created_at > ?
		   AND EXISTS (SELECT 1 FROM household_members me
		               JOIN household_members them ON them.household_id = me.household_id AND them.user_id <> me.user_id
		               JOIN push_subscriptions d ON d.user_id = them.user_id
		               WHERE me.user_id = im.user_id)
		 GROUP BY im.user_id
		 HAVING MAX(im.created_at) <= ?`,
		now.Add(-nudgeWindow[nudgeAdded]), now.Add(-addedNudgeQuiet),
	)
	if err != nil {
		log.Printf("[nudge] reading list adds failed: %v", err)
		return
	}
	type burst struct {
		userID string
		n      int
	}
	var bursts []burst
	for rows.Next() {
		var b burst
		if err := rows.Scan(&b.userID, &b.n); err == nil {
			bursts = append(bursts, b)
		}
	}
	rows.Close()
	for _, b := range bursts {
		s.sendNudge(nudgeAdded, b.userID, b.n, now)
	}
}

// sendNudge sends a nudge of kind from senderID to every other member of the
// sender's household who has a device registered. Each recipient is claimed
// first (claimNudge), then gets the nudge once on each device. Nothing is
// retried: a lost nudge is better than a repeated one.
func (s *Server) sendNudge(kind, senderID string, n int, now time.Time) {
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

	payload, _ := json.Marshal(map[string]string{"title": nudgeText(kind, n)})
	for _, recipientID := range recipients {
		if !s.claimNudge(kind, senderID, recipientID, now) {
			continue
		}
		for _, dev := range s.nudgeDevices(recipientID) {
			s.pushTo(dev, payload)
		}
	}
}

// claimNudge records that a nudge of kind from senderID reaches recipientID
// at now, and reports whether the caller may send it. One statement does it
// all, so two requests or two servers cannot both win. It claims only while
// the sender and the recipient share a household and the recipient still has
// a device, and only when no nudge of this kind from this sender reached the
// recipient within nudgeWindow.
func (s *Server) claimNudge(kind, senderID, recipientID string, now time.Time) bool {
	var sentAt time.Time
	err := s.db.QueryRow(
		`INSERT INTO household_nudges (kind, sender_id, recipient_id, sent_at)
		 SELECT ?::TEXT, ?::TEXT, ?::TEXT, ?::TIMESTAMPTZ
		 WHERE EXISTS (SELECT 1 FROM household_members me
		               JOIN household_members them ON them.household_id = me.household_id
		               WHERE me.user_id = ? AND them.user_id = ?)
		   AND EXISTS (SELECT 1 FROM push_subscriptions WHERE user_id = ?)
		 ON CONFLICT (kind, sender_id, recipient_id) DO UPDATE SET sent_at = EXCLUDED.sent_at
		 WHERE household_nudges.sent_at <= ?
		 RETURNING sent_at`,
		kind, senderID, recipientID, now,
		senderID, recipientID,
		recipientID,
		now.Add(-nudgeWindow[kind]),
	).Scan(&sentAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("[nudge] claim failed: %v", err)
	}
	return err == nil
}

// pushHTTPClient posts to the push services. Transport stays nil so requests
// go through http.DefaultTransport (and the test suite's egress guard).
var pushHTTPClient = &http.Client{Timeout: 10 * time.Second}

// pushTo sends payload to one device. A device the push service no longer
// knows (404 or 410) is removed. Only the status is logged: an endpoint is a
// capability URL and never goes to the log.
func (s *Server) pushTo(dev pushDevice, payload []byte) {
	send := s.pushSend
	if send == nil {
		send = s.sendWebPush
	}
	status, err := send(dev, payload)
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
// (RFC 8292), posts it to the push service and returns the service's status.
func (s *Server) sendWebPush(dev pushDevice, payload []byte) (int, error) {
	resp, err := webpush.SendNotification(payload, &webpush.Subscription{
		Endpoint: dev.Endpoint,
		Keys:     webpush.Keys{P256dh: dev.Keys.P256dh, Auth: dev.Keys.Auth},
	}, &webpush.Options{
		HTTPClient: pushHTTPClient,
		// The library adds "mailto:" to anything that is not an https URL.
		Subscriber:      strings.TrimPrefix(s.config.VAPID.Subject, "mailto:"),
		VAPIDPublicKey:  s.config.VAPID.PublicKey,
		VAPIDPrivateKey: s.config.VAPID.PrivateKey,
		TTL:             nudgeTTLSeconds,
	})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}
