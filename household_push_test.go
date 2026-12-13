package main

// Household nudges (FIX_LIST build requirement 8): web push, household only,
// opt-in, off by default, exactly two nudges. These tests pin down the dedupe
// (one send per event per recipient, persisted), the household check before
// every send, opting out, the key-unset no-op, sign-out, and the life of a
// device's subscription.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"golang.org/x/crypto/hkdf"
)

// hnSend is one push the fake sender saw.
type hnSend struct {
	Endpoint string
	Kind     string
	Title    string
}

// hnRecorder stands in for the push services: it records each push and answers
// with the status set for its endpoint (201 Created when none is set).
type hnRecorder struct {
	mu     sync.Mutex
	sends  []hnSend
	status map[string]int
}

func (r *hnRecorder) all() []hnSend {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]hnSend(nil), r.sends...)
}

func (r *hnRecorder) answer(endpoint string, status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status[endpoint] = status
}

// hnEnable turns household nudges on for server with a fresh VAPID key pair
// and routes every push to a recorder instead of a push service.
func hnEnable(t *testing.T, server *Server) *hnRecorder {
	t.Helper()
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatalf("GenerateVAPIDKeys: %v", err)
	}
	server.config.VAPID = vapidConfig{PublicKey: pub, PrivateKey: priv, Subject: "mailto:nudges@groflo.test"}
	rec := &hnRecorder{status: map[string]int{}}
	server.pushSend = func(dev pushDevice, kind string, payload []byte) (int, error) {
		var p struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Errorf("payload is not JSON: %q", payload)
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.sends = append(rec.sends, hnSend{Endpoint: dev.Endpoint, Kind: kind, Title: p.Title})
		if st, ok := rec.status[dev.Endpoint]; ok {
			return st, nil
		}
		return http.StatusCreated, nil
	}
	return rec
}

// hnDevice is the body a browser sends for its push subscription
// (PushSubscription.toJSON()): a push service endpoint, a real P-256 public
// key and a 16-byte auth secret.
func hnDevice(t *testing.T, name string) map[string]interface{} {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	return map[string]interface{}{
		"endpoint":       "https://fcm.googleapis.com/fcm/send/" + name,
		"expirationTime": nil,
		"keys": map[string]string{
			"p256dh": base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(auth),
		},
	}
}

func hnEndpoint(dev map[string]interface{}) string { return dev["endpoint"].(string) }

func hnNudges(server *Server, method string, body interface{}, cookie *http.Cookie) *httptest.ResponseRecorder {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequest(server.handleHouseholdNudges, method, "/api/household/nudges", body, cookies)
}

// hnOptIn registers dev for cookie's user and fails the test unless it worked.
func hnOptIn(t *testing.T, server *Server, cookie *http.Cookie, dev map[string]interface{}) {
	t.Helper()
	if rr := hnNudges(server, http.MethodPut, dev, cookie); rr.Code != http.StatusOK {
		t.Fatalf("opt in: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
}

func hnAtStore(server *Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequest(server.handleAtStore, http.MethodPost, "/api/household/at-store", map[string]string{}, cookies)
}

// hnPair signs in Alex and Bea and puts Bea in Alex's household.
func hnPair(t *testing.T, server *Server) (alex *http.Cookie, alexID string, bea *http.Cookie, beaID string) {
	t.Helper()
	alex, alexID = loginPhonelessUser(t, server, "Alex")
	bea, beaID = loginPhonelessUser(t, server, "Bea")
	hbJoin(t, server, bea, hbInvite(t, server, alex), http.StatusOK)
	return
}

func hnDeviceCount(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?", userID).Scan(&n); err != nil {
		t.Fatalf("count devices: %v", err)
	}
	return n
}

// hnAdd records that userID added a new item at the given time, the way
// upsertListItemTx records every list add.
func hnAdd(t *testing.T, server *Server, userID, name string, at time.Time) {
	t.Helper()
	itemID := createListItem(t, server.db, userID, name, "Pantry")
	if _, err := server.db.Exec(
		"INSERT INTO item_modifications (item_id, user_id, action, detail, source, created_at) VALUES (?, ?, 'added', '', 'app', ?)",
		itemID, userID, at,
	); err != nil {
		t.Fatalf("record add: %v", err)
	}
}

// hnSettled is a time a member's last add can have and still count as a
// settled burst at now.
func hnSettled(now time.Time) time.Time { return now.Add(-addedNudgeQuiet - time.Minute) }

// hnHash is how the app names a device to the server: SHA-256 of its endpoint, hex.
func hnHash(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

func hnWantTitles(t *testing.T, got []hnSend, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("sends: got %d %v, want %d %v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i].Title != want[i] {
			t.Errorf("send %d title: got %q, want %q", i, got[i].Title, want[i])
		}
	}
}

// =============================================================================
// The copy
// =============================================================================

func TestNudgeText_TheTwoNudges(t *testing.T) {
	cases := []struct {
		kind string
		n    int
		want string
	}{
		{nudgeAtStore, 0, "Someone in your household is at the store"},
		{nudgeAdded, 1, "Someone in your household added 1 item"},
		{nudgeAdded, 3, "Someone in your household added 3 items"},
	}
	for _, c := range cases {
		if got := nudgeText(c.kind, c.n); got != c.want {
			t.Errorf("nudgeText(%q, %d) = %q, want %q", c.kind, c.n, got, c.want)
		}
	}
	for _, kind := range []string{nudgeAtStore, nudgeAdded} {
		if strings.ContainsAny(nudgeText(kind, 2), "—–") {
			t.Errorf("nudge copy has a dash: %q", nudgeText(kind, 2))
		}
	}
}

// =============================================================================
// Keys unset: the feature is fully off, with no errors
// =============================================================================

func TestNudges_KeysUnset_EverythingIsANoOp(t *testing.T) {
	server := newTestServer(t)
	alex, alexID, _, beaID := hnPair(t, server)
	server.pushSend = func(pushDevice, string, []byte) (int, error) {
		t.Error("a push was sent with VAPID keys unset")
		return http.StatusCreated, nil
	}
	// A device row left over from a time push was on must not be used either.
	if _, err := server.db.Exec("INSERT INTO push_subscriptions (endpoint, user_id, p256dh, auth) VALUES ('https://fcm.googleapis.com/fcm/send/old', ?, 'k', 'a')", beaID); err != nil {
		t.Fatalf("seed device: %v", err)
	}

	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		rr := hnNudges(server, method, hnDevice(t, "x"), alex)
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s /api/household/nudges with keys unset: got %d, want 404: %s", method, rr.Code, rr.Body.String())
		}
	}
	if rr := hnAtStore(server, alex); rr.Code != http.StatusOK {
		t.Errorf("at-store with keys unset: got %d, want 200 (Store Mode must not see an error): %s", rr.Code, rr.Body.String())
	}
	hnAdd(t, server, alexID, "Milk", hnSettled(time.Now()))
	server.sendAddedNudges(time.Now())

	var claims int
	server.db.QueryRow("SELECT COUNT(*) FROM household_nudges").Scan(&claims)
	if claims != 0 {
		t.Errorf("household_nudges rows with keys unset: got %d, want 0", claims)
	}
	if n := hnDeviceCount(t, server, alexID); n != 0 {
		t.Errorf("a device was stored with keys unset: %d", n)
	}
}

func TestVAPIDFromEnv(t *testing.T) {
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatalf("GenerateVAPIDKeys: %v", err)
	}
	otherPriv, _, _ := webpush.GenerateVAPIDKeys()
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }

	t.Run("unset is off and quiet", func(t *testing.T) {
		if v := vapidFromEnv(env(nil)); v != (vapidConfig{}) {
			t.Errorf("got %+v, want the zero value", v)
		}
		if (Config{}).pushOn() {
			t.Error("pushOn with no VAPID settings")
		}
	})
	t.Run("valid keys turn push on", func(t *testing.T) {
		v := vapidFromEnv(env(map[string]string{"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:ops@groflo.test"}))
		if v.problem != "" || v.PublicKey != pub || v.PrivateKey != priv || v.Subject != "mailto:ops@groflo.test" {
			t.Errorf("got %+v", v)
		}
		if !(Config{VAPID: v}).pushOn() {
			t.Error("pushOn is false with valid settings")
		}
	})
	t.Run("an https subject is fine", func(t *testing.T) {
		if v := vapidFromEnv(env(map[string]string{"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "https://groflo.rallytasks.com"})); v.problem != "" {
			t.Errorf("problem: %q", v.problem)
		}
	})
	t.Run("padded keys and an upper-case MAILTO are made canonical", func(t *testing.T) {
		padded := func(k string) string {
			b, _ := base64.RawURLEncoding.DecodeString(k)
			return base64.URLEncoding.EncodeToString(b)
		}
		v := vapidFromEnv(env(map[string]string{"VAPID_PUBLIC_KEY": padded(pub), "VAPID_PRIVATE_KEY": padded(priv), "VAPID_SUBJECT": "MAILTO:ops@groflo.test"}))
		if v.problem != "" || v.PublicKey != pub || v.PrivateKey != priv || v.Subject != "mailto:ops@groflo.test" {
			t.Errorf("got %+v, want unpadded keys and a lower-case mailto:", v)
		}
	})
	bad := map[string]map[string]string{
		"only the public key":        {"VAPID_PUBLIC_KEY": pub},
		"no subject":                 {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv},
		"public key not base64":      {"VAPID_PUBLIC_KEY": "not a key!", "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:ops@groflo.test"},
		"private key too short":      {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": "AAAA", "VAPID_SUBJECT": "mailto:ops@groflo.test"},
		"keys from two key pairs":    {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": otherPriv, "VAPID_SUBJECT": "mailto:ops@groflo.test"},
		"subject not an address":     {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "groflo"},
		"subject with no mailto:":    {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "ops@groflo.test"},
		"https subject with no host": {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "https://"},
		"http subject":               {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "http://groflo.test"},
		"mailto: of a URL":           {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:https://groflo.test"},
		"mailto: with a name":        {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:Ops <ops@groflo.test>"},
	}
	for name, kv := range bad {
		t.Run(name, func(t *testing.T) {
			v := vapidFromEnv(env(kv))
			if (Config{VAPID: v}).pushOn() || v.PublicKey != "" || v.PrivateKey != "" || v.Subject != "" {
				t.Errorf("a bad setting left push on: %+v", v)
			}
			if !strings.Contains(v.problem, "VAPID") {
				t.Errorf("problem %q does not name the VAPID settings", v.problem)
			}
			if strings.Contains(v.problem, priv) || strings.Contains(v.problem, otherPriv) {
				t.Errorf("problem prints the private key")
			}
		})
	}
}

func TestBootProblems_VAPIDPartlySetWarns_UnsetIsQuiet(t *testing.T) {
	cfg := Config{EmailWebhookSecret: "s"}
	_, warnings := bootProblems(cfg, gateClerkEnv())
	if containsSub(warnings, "VAPID") {
		t.Errorf("warnings with VAPID unset: %v, want none about VAPID", warnings)
	}
	clerk := gateClerkEnv()
	partly := func(k string) string {
		if k == "VAPID_PUBLIC_KEY" {
			return "BPublicOnly"
		}
		return clerk(k)
	}
	fatal, warnings := bootProblems(cfg, partly)
	if len(fatal) != 0 {
		t.Errorf("fatal: %v, want none (a bad push setting must not stop the server)", fatal)
	}
	if !containsSub(warnings, "VAPID") {
		t.Errorf("warnings: %v, want one about the VAPID settings", warnings)
	}
}

// =============================================================================
// Opting in and out
// =============================================================================

func TestNudges_OffByDefault_OptInRegistersThisDevice(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, alexID := loginPhonelessUser(t, server, "Alex")
	dev := hnDevice(t, "alex-phone")
	// The device is named by the SHA-256 of its endpoint: the endpoint is a
	// capability URL and never travels in a URL.
	path := "/api/household/nudges?device=" + hnHash(hnEndpoint(dev))

	rr := doRequest(server.handleHouseholdNudges, http.MethodGet, path, nil, []*http.Cookie{alex})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	got := parseJSON(rr)
	if got["on"] != false {
		t.Errorf("a new user's device: on = %v, want false (off by default)", got["on"])
	}
	if got["public_key"] != server.config.VAPID.PublicKey {
		t.Errorf("public_key = %v, want the VAPID public key", got["public_key"])
	}

	hnOptIn(t, server, alex, dev)
	hnOptIn(t, server, alex, dev) // the same device again changes nothing
	if n := hnDeviceCount(t, server, alexID); n != 1 {
		t.Errorf("devices after two identical opt-ins: got %d, want 1", n)
	}
	rr = doRequest(server.handleHouseholdNudges, http.MethodGet, path, nil, []*http.Cookie{alex})
	if parseJSON(rr)["on"] != true {
		t.Errorf("after opting in: on = %v, want true", parseJSON(rr)["on"])
	}
	// Another device of the same user is still off.
	other := "/api/household/nudges?device=" + hnHash(hnEndpoint(hnDevice(t, "alex-laptop")))
	if rr := doRequest(server.handleHouseholdNudges, http.MethodGet, other, nil, []*http.Cookie{alex}); parseJSON(rr)["on"] != false {
		t.Errorf("a device that never opted in: on = true")
	}
	// Another user asking about Alex's device learns nothing.
	bea, _ := loginPhonelessUser(t, server, "Bea")
	if rr := doRequest(server.handleHouseholdNudges, http.MethodGet, path, nil, []*http.Cookie{bea}); parseJSON(rr)["on"] != false {
		t.Errorf("Bea sees Alex's device as hers")
	}
}

// A device registered to one account cannot be moved to another by sending
// its endpoint: the server answers 409 and the browser must subscribe anew.
func TestNudges_AnotherAccountCannotTakeADevice(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, alexID, bea, _ := hnPair(t, server)
	dev := hnDevice(t, "alex-phone")
	hnOptIn(t, server, alex, dev)

	stolen := hnDevice(t, "alex-phone") // same endpoint, Bea's own keys
	if rr := hnNudges(server, http.MethodPut, stolen, bea); rr.Code != http.StatusConflict {
		t.Fatalf("PUT of another account's endpoint: got %d, want 409: %s", rr.Code, rr.Body.String())
	}
	var owner, key string
	server.db.QueryRow("SELECT user_id, p256dh FROM push_subscriptions WHERE endpoint = ?", hnEndpoint(dev)).Scan(&owner, &key)
	if owner != alexID || key != dev["keys"].(map[string]string)["p256dh"] {
		t.Errorf("the device changed hands: owner %s", owner)
	}
	hnAtStore(server, bea)
	if got := rec.all(); len(got) != 1 || got[0].Endpoint != hnEndpoint(dev) {
		t.Errorf("Alex's device should still get Bea's nudge as Alex's: %v", got)
	}
}

func TestNudges_ConcurrentOptInsKeepTheCap(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, alexID := loginPhonelessUser(t, server, "Alex")
	for i := 0; i < maxNudgeDevicesPerUser-1; i++ {
		hnOptIn(t, server, alex, hnDevice(t, "old-"+string(rune('a'+i))))
	}
	devices := make([]map[string]interface{}, 6)
	for i := range devices {
		devices[i] = hnDevice(t, "new-"+string(rune('a'+i)))
	}
	hammer(t, len(devices), func(i int) { hnNudges(server, http.MethodPut, devices[i], alex) })
	if n := hnDeviceCount(t, server, alexID); n != maxNudgeDevicesPerUser {
		t.Errorf("devices after concurrent opt-ins: %d, want %d", n, maxNudgeDevicesPerUser)
	}
}

// Turning nudges off is never blocked by the limit on turning them on.
func TestNudges_OptOutHasItsOwnLimit(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, alexID := loginPhonelessUser(t, server, "Alex")
	dev := hnDevice(t, "alex-phone")
	for i := 0; i < socialActionsPerUserPerHour; i++ {
		hnOptIn(t, server, alex, dev)
	}
	if rr := hnNudges(server, http.MethodDelete, map[string]string{"endpoint": hnEndpoint(dev)}, alex); rr.Code != http.StatusOK {
		t.Fatalf("opt out after 20 opt-ins: got %d, want 200", rr.Code)
	}
	if n := hnDeviceCount(t, server, alexID); n != 0 {
		t.Errorf("devices after opting out: %d", n)
	}
}

// If the devices cannot be removed, sign-out fails and keeps the session, so
// the person can try again; it never reports success with devices left behind.
func TestNudges_SignOutFailsClosedWhenDevicesCannotBeRemoved(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, _ := loginPhonelessUser(t, server, "Alex")
	phone := hnDevice(t, "alex-phone")
	hnOptIn(t, server, alex, phone)
	failDBAfterSignIn(t, server)

	rr := doRequest(server.handleLogout, http.MethodPost, "/auth/logout", map[string]string{"endpoint": hnEndpoint(phone)}, []*http.Cookie{alex})
	wantDBFaultStatus(t, rr, http.StatusInternalServerError)
	if _, ok := server.sessions.GetSession(alex.Value); !ok {
		t.Error("the session was ended though the device was not removed")
	}
}

// at-store takes a JSON body, so a page on another site cannot fire it with a
// plain form post (a JSON content type needs a CORS preflight).
func TestNudges_AtStore_NeedsAJSONBody(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, _, bea, _ := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	req := httptest.NewRequest(http.MethodPost, "/api/household/at-store", strings.NewReader("x=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(alex)
	rr := httptest.NewRecorder()
	server.handleAtStore(rr, req)
	if rr.Code != http.StatusUnsupportedMediaType {
		t.Errorf("form post: got %d, want 415", rr.Code)
	}
	if got := rec.all(); len(got) != 0 {
		t.Errorf("a form post sent a nudge: %v", got)
	}
}

func TestNudges_OptOut_StopsTheNudges(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, _, bea, beaID := hnPair(t, server)
	dev := hnDevice(t, "bea-phone")
	hnOptIn(t, server, bea, dev)

	for i := 0; i < 2; i++ { // turning off twice is fine
		rr := hnNudges(server, http.MethodDelete, map[string]string{"endpoint": hnEndpoint(dev)}, bea)
		if rr.Code != http.StatusOK {
			t.Fatalf("opt out %d: want 200, got %d: %s", i, rr.Code, rr.Body.String())
		}
		if parseJSON(rr)["on"] != false {
			t.Errorf("opt out answer: on = %v, want false", parseJSON(rr)["on"])
		}
	}
	if n := hnDeviceCount(t, server, beaID); n != 0 {
		t.Errorf("devices after opting out: %d, want 0", n)
	}
	hnAtStore(server, alex)
	if got := rec.all(); len(got) != 0 {
		t.Errorf("an opted-out member got nudges: %v", got)
	}
}

func TestNudges_OptOut_CannotRemoveSomeoneElsesDevice(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, _, bea, beaID := hnPair(t, server)
	dev := hnDevice(t, "bea-phone")
	hnOptIn(t, server, bea, dev)

	hnNudges(server, http.MethodDelete, map[string]string{"endpoint": hnEndpoint(dev)}, alex)
	if n := hnDeviceCount(t, server, beaID); n != 1 {
		t.Errorf("Alex removed Bea's device: Bea has %d, want 1", n)
	}
}

// Sign-out removes the device that signed out (the endpoint it sends), and
// only that one: the same person's other devices keep their nudges.
func TestNudges_SignOutRemovesOnlyThisDevice(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, alexID, bea, beaID := hnPair(t, server)
	beaPhone, beaLaptop := hnDevice(t, "bea-phone"), hnDevice(t, "bea-laptop")
	alexPhone := hnDevice(t, "alex-phone")
	hnOptIn(t, server, alex, alexPhone)
	hnOptIn(t, server, bea, beaPhone)
	hnOptIn(t, server, bea, beaLaptop)

	rr := doRequest(server.handleLogout, http.MethodPost, "/auth/logout", map[string]string{"endpoint": hnEndpoint(beaPhone)}, []*http.Cookie{bea})
	if rr.Code != http.StatusOK {
		t.Fatalf("logout: %d %s", rr.Code, rr.Body.String())
	}
	if _, ok := server.sessions.GetSession(bea.Value); ok {
		t.Error("the session survived sign-out")
	}
	if n := hnDeviceCount(t, server, beaID); n != 1 {
		t.Errorf("Bea's devices after signing out on her phone: %d, want 1 (the laptop)", n)
	}
	if n := hnDeviceCount(t, server, alexID); n != 1 {
		t.Errorf("Alex's devices after Bea signed out: %d, want 1", n)
	}
	hnAtStore(server, alex)
	got := rec.all()
	if len(got) != 1 || got[0].Endpoint != hnEndpoint(beaLaptop) {
		t.Errorf("after Bea signed out on her phone, want one nudge to her laptop, got %v", got)
	}
}

// A sign-out that names no device, or names someone else's, removes nothing
// and still signs out.
func TestNudges_SignOutRemovesOnlyTheCallersOwnDevice(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, alexID, bea, beaID := hnPair(t, server)
	alexPhone := hnDevice(t, "alex-phone")
	hnOptIn(t, server, alex, alexPhone)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))

	if rr := doRequest(server.handleLogout, http.MethodPost, "/auth/logout", map[string]string{"endpoint": hnEndpoint(alexPhone)}, []*http.Cookie{bea}); rr.Code != http.StatusOK {
		t.Fatalf("logout naming Alex's device: %d", rr.Code)
	}
	if n := hnDeviceCount(t, server, alexID); n != 1 {
		t.Errorf("Bea's sign-out removed Alex's device")
	}
	if rr := doRequest(server.handleLogout, http.MethodPost, "/auth/logout", nil, []*http.Cookie{alex}); rr.Code != http.StatusOK {
		t.Fatalf("logout with no body: %d", rr.Code)
	}
	if _, ok := server.sessions.GetSession(alex.Value); ok {
		t.Error("a sign-out with no body did not end the session")
	}
	if hnDeviceCount(t, server, alexID) != 1 || hnDeviceCount(t, server, beaID) != 1 {
		t.Error("a sign-out that named no device removed one")
	}
}

func TestNudges_AtMostTenDevicesPerUser_NewestKept(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, alexID := loginPhonelessUser(t, server, "Alex")
	first := hnDevice(t, "device-0")
	hnOptIn(t, server, alex, first)
	server.db.Exec("UPDATE push_subscriptions SET registered_at = NOW() - INTERVAL '1 day' WHERE endpoint = ?", hnEndpoint(first))
	for i := 1; i <= maxNudgeDevicesPerUser; i++ {
		hnOptIn(t, server, alex, hnDevice(t, "device-"+string(rune('a'+i))))
	}
	if n := hnDeviceCount(t, server, alexID); n != maxNudgeDevicesPerUser {
		t.Errorf("devices: got %d, want %d", n, maxNudgeDevicesPerUser)
	}
	var oldest int
	server.db.QueryRow("SELECT COUNT(*) FROM push_subscriptions WHERE endpoint = ?", hnEndpoint(first)).Scan(&oldest)
	if oldest != 0 {
		t.Errorf("the oldest device was kept over the cap")
	}
}

func TestNudges_RejectsSubscriptionsThatAreNotAPushService(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, alexID := loginPhonelessUser(t, server, "Alex")
	good := hnDevice(t, "ok")
	keys := good["keys"].(map[string]string)
	with := func(endpoint, p256dh, auth string) map[string]interface{} {
		return map[string]interface{}{"endpoint": endpoint, "keys": map[string]string{"p256dh": p256dh, "auth": auth}}
	}
	bad := map[string]map[string]interface{}{
		"plain http":            with("http://fcm.googleapis.com/fcm/send/x", keys["p256dh"], keys["auth"]),
		"cloud metadata":        with("https://169.254.169.254/latest/meta-data", keys["p256dh"], keys["auth"]),
		"internal host":         with("https://pennyai.railway.internal/api/list", keys["p256dh"], keys["auth"]),
		"any other host":        with("https://example.com/push", keys["p256dh"], keys["auth"]),
		"lookalike host":        with("https://fcm.googleapis.com.evil.example/x", keys["p256dh"], keys["auth"]),
		"userinfo trick":        with("https://fcm.googleapis.com@evil.example/x", keys["p256dh"], keys["auth"]),
		"no endpoint":           with("", keys["p256dh"], keys["auth"]),
		"key not on the curve":  with(hnEndpoint(good), base64.RawURLEncoding.EncodeToString(append([]byte{4}, make([]byte, 64)...)), keys["auth"]),
		"key the wrong length":  with(hnEndpoint(good), base64.RawURLEncoding.EncodeToString(make([]byte, 33)), keys["auth"]),
		"auth the wrong length": with(hnEndpoint(good), keys["p256dh"], base64.RawURLEncoding.EncodeToString(make([]byte, 8))),
		"keys not base64":       with(hnEndpoint(good), "%%%", "%%%"),
		// A fragment never reaches the push service, so two rows could name
		// one subscription and it would get the nudge twice.
		"fragment":                 with(hnEndpoint(good)+"#again", keys["p256dh"], keys["auth"]),
		"empty Windows host label": with("https://.notify.windows.com/w/?token=abc", keys["p256dh"], keys["auth"]),
		"no path":                  with("https://fcm.googleapis.com/", keys["p256dh"], keys["auth"]),
		"legacy GCM":               with("https://android.googleapis.com/gcm/send/x", keys["p256dh"], keys["auth"]),
	}
	for name, body := range bad {
		t.Run(name, func(t *testing.T) {
			if rr := hnNudges(server, http.MethodPut, body, alex); rr.Code != http.StatusBadRequest {
				t.Errorf("want 400, got %d: %s", rr.Code, rr.Body.String())
			}
		})
	}
	if n := hnDeviceCount(t, server, alexID); n != 0 {
		t.Errorf("a bad subscription was stored: %d rows", n)
	}
	// The push services browsers really use are accepted.
	for _, endpoint := range []string{
		"https://fcm.googleapis.com/wp/abc",
		"https://updates.push.services.mozilla.com/wpush/v2/abc",
		"https://web.push.apple.com/QGx",
		"https://wns2-par02p.notify.windows.com/w/?token=abc",
	} {
		if rr := hnNudges(server, http.MethodPut, with(endpoint, keys["p256dh"], keys["auth"]), alex); rr.Code != http.StatusOK {
			t.Errorf("%s: want 200, got %d: %s", endpoint, rr.Code, rr.Body.String())
		}
	}
	// Padded keys are stored in the unpadded form the push library expects.
	padded := func(k string) string {
		b, _ := base64.RawURLEncoding.DecodeString(k)
		return base64.URLEncoding.EncodeToString(b)
	}
	endpoint := "https://fcm.googleapis.com/wp/padded"
	if rr := hnNudges(server, http.MethodPut, with(endpoint, padded(keys["p256dh"]), padded(keys["auth"])), alex); rr.Code != http.StatusOK {
		t.Fatalf("padded keys: want 200, got %d", rr.Code)
	}
	var p256dh, auth string
	server.db.QueryRow("SELECT p256dh, auth FROM push_subscriptions WHERE endpoint = ?", endpoint).Scan(&p256dh, &auth)
	if p256dh != keys["p256dh"] || auth != keys["auth"] {
		t.Errorf("stored keys %q %q, want the unpadded form", p256dh, auth)
	}
}

func TestNudges_SignInAndMethodRequired(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		if rr := hnNudges(server, method, hnDevice(t, "x"), nil); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s nudges with no session: got %d, want 401", method, rr.Code)
		}
	}
	if rr := hnAtStore(server, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("at-store with no session: got %d, want 401", rr.Code)
	}
	alex, _ := loginPhonelessUser(t, server, "Alex")
	if rr := hnNudges(server, http.MethodPost, nil, alex); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST nudges: got %d, want 405", rr.Code)
	}
	if rr := doRequest(server.handleAtStore, http.MethodGet, "/api/household/at-store", nil, []*http.Cookie{alex}); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET at-store: got %d, want 405", rr.Code)
	}
}

func TestNudges_RateLimited(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	alex, _ := loginPhonelessUser(t, server, "Alex")
	dev := hnDevice(t, "alex-phone")
	for i := 0; i < socialActionsPerUserPerHour; i++ {
		hnOptIn(t, server, alex, dev)
	}
	if rr := hnNudges(server, http.MethodPut, dev, alex); rr.Code != http.StatusTooManyRequests {
		t.Errorf("opt in over the limit: got %d, want 429", rr.Code)
	}
	for i := 0; i < socialActionsPerUserPerHour; i++ {
		if rr := hnAtStore(server, alex); rr.Code != http.StatusOK {
			t.Fatalf("at-store %d: %d", i, rr.Code)
		}
	}
	if rr := hnAtStore(server, alex); rr.Code != http.StatusTooManyRequests {
		t.Errorf("at-store over the limit: got %d, want 429", rr.Code)
	}
}

// =============================================================================
// "Someone in your household is at the store"
// =============================================================================

func TestNudges_AtStore_ReachesTheHouseholdOnly(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, _, bea, _ := hnPair(t, server)
	carl, _ := loginPhonelessUser(t, server, "Carl") // another household
	beaPhone, beaLaptop := hnDevice(t, "bea-phone"), hnDevice(t, "bea-laptop")
	hnOptIn(t, server, bea, beaPhone)
	hnOptIn(t, server, bea, beaLaptop)
	hnOptIn(t, server, alex, hnDevice(t, "alex-phone")) // the sender's own device
	hnOptIn(t, server, carl, hnDevice(t, "carl-phone"))

	if rr := hnAtStore(server, alex); rr.Code != http.StatusOK {
		t.Fatalf("at-store: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	got := rec.all()
	hnWantTitles(t, got, "Someone in your household is at the store", "Someone in your household is at the store")
	reached := map[string]bool{}
	for _, s := range got {
		reached[s.Endpoint] = true
	}
	if !reached[hnEndpoint(beaPhone)] || !reached[hnEndpoint(beaLaptop)] {
		t.Errorf("Bea's two devices: got %v", got)
	}
}

func TestNudges_AtStore_DedupedPerEventAndPersisted(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, alexID, bea, beaID := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))

	for i := 0; i < 3; i++ { // leaving and reopening Store Mode on one trip
		hnAtStore(server, alex)
	}
	if got := rec.all(); len(got) != 1 {
		t.Fatalf("three opens on one trip: %d nudges, want 1", len(got))
	}
	var sentAt time.Time
	if err := server.db.QueryRow("SELECT sent_at FROM household_nudges WHERE kind = ? AND sender_id = ? AND recipient_id = ?", nudgeAtStore, alexID, beaID).Scan(&sentAt); err != nil {
		t.Fatalf("the send is not recorded: %v", err)
	}

	// The record, not memory, holds the dedupe: a restarted server still knows.
	restarted := &Server{config: server.config, db: server.db, sessions: server.sessions, pushSend: server.pushSend}
	hnAtStore(restarted, alex)
	if got := rec.all(); len(got) != 1 {
		t.Fatalf("after a restart: %d nudges, want 1", len(got))
	}

	// Once the window has passed, a new trip nudges again.
	server.db.Exec("UPDATE household_nudges SET sent_at = ? WHERE kind = ?", time.Now().Add(-nudgeKinds[nudgeAtStore].window-time.Minute), nudgeAtStore)
	hnAtStore(server, alex)
	if got := rec.all(); len(got) != 2 {
		t.Errorf("a trip after the window: %d nudges in all, want 2", len(got))
	}
}

func TestNudges_AtStore_ConcurrentOpensSendOnce(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, _, bea, _ := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))

	hammer(t, 8, func(int) { hnAtStore(server, alex) })
	if got := rec.all(); len(got) != 1 {
		t.Errorf("8 opens at once: %d nudges, want 1", len(got))
	}
}

// The deterministic partner of the hammer test: a claim already on record for
// this window wins, whatever the timing.
func TestNudges_ClaimRefusesASecondSendInTheWindow(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	_, alexID, bea, beaID := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	now := time.Now()
	if !server.claimNudge(nudgeAtStore, alexID, beaID, now) {
		t.Fatal("first claim refused")
	}
	if server.claimNudge(nudgeAtStore, alexID, beaID, now.Add(time.Second)) {
		t.Error("second claim in the window was granted")
	}
	// Kinds and senders are separate events.
	if !server.claimNudge(nudgeAdded, alexID, beaID, now) {
		t.Error("an added nudge was blocked by an at-store nudge")
	}
}

func TestNudges_HouseholdCheckedBeforeEverySend(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, alexID, bea, beaID := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	carl, carlID := loginPhonelessUser(t, server, "Carl")
	hnOptIn(t, server, carl, hnDevice(t, "carl-phone"))
	beaPhone := hnEndpoint(hnDevice(t, "bea-phone"))

	// Not the same household: no claim, even for a recipient who opts in.
	if server.claimNudge(nudgeAtStore, alexID, carlID, time.Now()) {
		t.Error("claimed a nudge across households")
	}
	// Right before each device's push the check runs again.
	if !server.stillNudgeable(alexID, beaID, beaPhone) {
		t.Fatal("Bea's phone is not nudgeable while she shares Alex's household")
	}
	if server.stillNudgeable(alexID, carlID, hnEndpoint(hnDevice(t, "carl-phone"))) {
		t.Error("Carl's phone is nudgeable from another household")
	}
	if server.stillNudgeable(alexID, beaID, hnEndpoint(hnDevice(t, "carl-phone"))) {
		t.Error("a device that is not Bea's counts as hers")
	}
	// Bea leaves (Alex's household keeps a third member, so the leave is real).
	dan, _ := loginPhonelessUser(t, server, "Dan")
	hbJoin(t, server, dan, hbInvite(t, server, alex), http.StatusOK)
	hbLeave(t, server, bea)
	if server.claimNudge(nudgeAtStore, alexID, beaID, time.Now()) {
		t.Error("claimed a nudge for someone who left the household")
	}
	if server.stillNudgeable(alexID, beaID, beaPhone) {
		t.Error("Bea's phone is still nudgeable after she left")
	}
	hnAtStore(server, alex)
	if got := rec.all(); len(got) != 0 {
		t.Errorf("a member who left got a nudge: %v", got)
	}
}

func TestNudges_RecipientMustStillOptIn(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	_, alexID, _, beaID := hnPair(t, server)
	if server.claimNudge(nudgeAtStore, alexID, beaID, time.Now()) {
		t.Error("claimed a nudge for a member with no device registered")
	}
}

func TestNudges_DeviceThePushServiceForgotIsRemoved(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, _, bea, beaID := hnPair(t, server)
	gone, unknown, flaky := hnDevice(t, "gone"), hnDevice(t, "unknown"), hnDevice(t, "flaky")
	for _, d := range []map[string]interface{}{gone, unknown, flaky} {
		hnOptIn(t, server, bea, d)
	}
	rec.answer(hnEndpoint(gone), http.StatusGone)
	rec.answer(hnEndpoint(unknown), http.StatusNotFound)
	rec.answer(hnEndpoint(flaky), http.StatusInternalServerError)

	out := captureLog(func() { hnAtStore(server, alex) })
	rows, err := server.db.Query("SELECT endpoint FROM push_subscriptions WHERE user_id = ?", beaID)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var left []string
	for rows.Next() {
		var e string
		rows.Scan(&e)
		left = append(left, e)
	}
	if len(left) != 1 || left[0] != hnEndpoint(flaky) {
		t.Errorf("devices left: %v, want only the one that answered 500", left)
	}
	// An endpoint is a capability URL: it never goes to the log.
	for _, d := range []map[string]interface{}{gone, unknown, flaky} {
		if strings.Contains(out, hnEndpoint(d)) {
			t.Errorf("the log holds a push endpoint: %s", out)
		}
	}
}

// =============================================================================
// "Someone in your household added N items"
// =============================================================================

func TestNudges_Added_GroupedIntoOneNudgeWithTheCount(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	_, alexID, bea, _ := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	now := time.Now()
	last := hnSettled(now)
	hnAdd(t, server, alexID, "Milk", last.Add(-2*time.Minute))
	hnAdd(t, server, alexID, "Eggs", last.Add(-time.Minute))
	hnAdd(t, server, alexID, "Bread", last)

	server.sendAddedNudges(now)
	server.sendAddedNudges(now.Add(time.Minute)) // the next tick sends nothing more
	hnWantTitles(t, rec.all(), "Someone in your household added 3 items")
	if got := rec.all()[0].Kind; got != nudgeAdded {
		t.Errorf("kind %q, want %q", got, nudgeAdded)
	}
}

func TestNudges_Added_WaitsForTheBurstToSettle(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	_, alexID, bea, _ := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	now := time.Now()
	hnAdd(t, server, alexID, "Milk", now.Add(-addedNudgeQuiet-time.Minute))
	hnAdd(t, server, alexID, "Eggs", now.Add(-20*time.Second)) // still adding

	server.sendAddedNudges(now)
	if got := rec.all(); len(got) != 0 {
		t.Fatalf("nudged in the middle of a burst: %v", got)
	}
	server.sendAddedNudges(now.Add(addedNudgeQuiet))
	hnWantTitles(t, rec.all(), "Someone in your household added 2 items")
}

func TestNudges_Added_OneNudgePerMemberPer30Minutes(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, alexID, bea, _ := hnPair(t, server)
	carl, carlID := loginPhonelessUser(t, server, "Carl")
	hbJoin(t, server, carl, hbInvite(t, server, alex), http.StatusOK)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	start := time.Now()
	settle := addedNudgeQuiet + time.Minute

	hnAdd(t, server, alexID, "Milk", hnSettled(start))
	server.sendAddedNudges(start)
	// Alex adds again nine minutes later: inside the 30 minutes, no second nudge.
	hnAdd(t, server, alexID, "Eggs", start.Add(9*time.Minute))
	server.sendAddedNudges(start.Add(9*time.Minute + settle))
	// Carl is another member: his adds are his own nudge.
	hnAdd(t, server, carlID, "Rice", start.Add(9*time.Minute))
	server.sendAddedNudges(start.Add(10*time.Minute + settle))
	hnWantTitles(t, rec.all(), "Someone in your household added 1 item", "Someone in your household added 1 item")

	// After 30 minutes Alex's next burst nudges again, counting what the
	// 30 minutes held back (Eggs) with the new adds.
	hnAdd(t, server, alexID, "Bread", start.Add(32*time.Minute))
	server.sendAddedNudges(start.Add(32*time.Minute + settle))
	got := rec.all()
	if len(got) != 3 || got[2].Title != "Someone in your household added 2 items" {
		t.Errorf("after 30 minutes: got %v, want a third nudge for 2 items", got)
	}
}

// Adds held back by the 30 minutes go out, counted together, as soon as the
// 30 minutes are up; adds already reported are not reported again.
func TestNudges_Added_HeldBackAddsGoOutWhenTheWindowOpens(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	_, alexID, bea, _ := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	start := time.Now()
	hnAdd(t, server, alexID, "Milk", hnSettled(start))
	server.sendAddedNudges(start)
	for i, name := range []string{"Rice", "Beans", "Salsa", "Tortillas", "Cheese"} {
		hnAdd(t, server, alexID, name, start.Add(5*time.Minute+time.Duration(i)*time.Second))
	}
	for m := 7; m < 30; m++ { // every tick inside the 30 minutes
		server.sendAddedNudges(start.Add(time.Duration(m) * time.Minute))
	}
	server.sendAddedNudges(start.Add(30 * time.Minute))
	server.sendAddedNudges(start.Add(31 * time.Minute))
	server.sendAddedNudges(start.Add(62 * time.Minute)) // nothing new since
	hnWantTitles(t, rec.all(), "Someone in your household added 1 item", "Someone in your household added 5 items")
}

// The 30 minutes end in the middle of a burst: the nudge that follows still
// counts the add made just after the previous nudge (no blind spot at the
// boundary).
func TestNudges_Added_NoAddLostAtTheWindowBoundary(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	_, alexID, bea, _ := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	start := time.Now()
	hnAdd(t, server, alexID, "Milk", hnSettled(start))
	server.sendAddedNudges(start)
	hnAdd(t, server, alexID, "Eggs", start.Add(10*time.Second))
	hnAdd(t, server, alexID, "Bread", start.Add(29*time.Minute+40*time.Second))
	for m := 30; m <= 40; m++ {
		server.sendAddedNudges(start.Add(time.Duration(m) * time.Minute))
	}
	hnWantTitles(t, rec.all(), "Someone in your household added 1 item", "Someone in your household added 2 items")
}

// A member who re-added another member's item and then moved to a new
// household: that item stayed on the old list, so the new household is not
// told about it.
func TestNudges_Added_OnlyItemsOnTheSendersHouseholdList(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, alexID, _, beaID := hnPair(t, server)
	beasMilk := createListItem(t, server.db, beaID, "Milk", "Dairy & Eggs")
	now := time.Now()
	server.db.Exec("INSERT INTO item_modifications (item_id, user_id, action, detail, source, created_at) VALUES (?, ?, 're-added', '', 'app', ?)", beasMilk, alexID, hnSettled(now))

	carl, _ := loginPhonelessUser(t, server, "Carl")
	hnOptIn(t, server, carl, hnDevice(t, "carl-phone"))
	hbJoin(t, server, alex, hbInvite(t, server, carl), http.StatusOK)

	server.sendAddedNudges(now)
	if got := rec.all(); len(got) != 0 {
		t.Errorf("Carl's household was told about an item on Alex's old list: %v", got)
	}
}

// The job looks only at members with someone in their household to nudge.
func TestNudges_Added_NoOneOptedIn_NoClaims(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	_, alexID, _, _ := hnPair(t, server)
	now := time.Now()
	hnAdd(t, server, alexID, "Milk", hnSettled(now))
	server.sendAddedNudges(now)
	var claims int
	server.db.QueryRow("SELECT COUNT(*) FROM household_nudges").Scan(&claims)
	if len(rec.all()) != 0 || claims != 0 {
		t.Errorf("sends %v, claims %d: want none when no one opts in", rec.all(), claims)
	}
}

func TestNudges_Added_OnlyNewItemsCount(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	_, alexID, bea, _ := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	now := time.Now()
	itemID := createListItem(t, server.db, alexID, "Milk", "Dairy & Eggs")
	for _, action := range []string{"checked", "quantity_changed", "updated"} {
		server.db.Exec("INSERT INTO item_modifications (item_id, user_id, action, detail, source, created_at) VALUES (?, ?, ?, '', 'app', ?)", itemID, alexID, action, hnSettled(now))
	}
	server.sendAddedNudges(now)
	if got := rec.all(); len(got) != 0 {
		t.Errorf("edits and check-offs were nudged as adds: %v", got)
	}
	// A checked item put back on the list is an add.
	server.db.Exec("INSERT INTO item_modifications (item_id, user_id, action, detail, source, created_at) VALUES (?, ?, 're-added', '', 'app', ?)", itemID, alexID, hnSettled(now))
	server.sendAddedNudges(now)
	hnWantTitles(t, rec.all(), "Someone in your household added 1 item")
}

// End to end through the real add handler: an item added with POST /api/list
// becomes a nudge once the burst settles.
func TestNudges_Added_ThroughTheListAddHandler(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, _, bea, _ := hnPair(t, server)
	hnOptIn(t, server, bea, hnDevice(t, "bea-phone"))
	for _, name := range []string{"Milk", "Eggs"} {
		rr := doRequest(server.handleList, http.MethodPost, "/api/list", map[string]interface{}{"name": name, "department": "Dairy & Eggs", "quantity": 1}, []*http.Cookie{alex})
		if rr.Code != http.StatusOK && rr.Code != http.StatusCreated {
			t.Fatalf("add %s: %d %s", name, rr.Code, rr.Body.String())
		}
	}
	server.sendAddedNudges(server.dbNow().Add(addedNudgeQuiet + time.Second))
	hnWantTitles(t, rec.all(), "Someone in your household added 2 items")
}

func TestNudges_Added_NotToTheMemberWhoAdded(t *testing.T) {
	server := newTestServer(t)
	rec := hnEnable(t, server)
	alex, alexID, _, _ := hnPair(t, server)
	hnOptIn(t, server, alex, hnDevice(t, "alex-phone"))
	now := time.Now()
	hnAdd(t, server, alexID, "Milk", hnSettled(now))
	server.sendAddedNudges(now)
	if got := rec.all(); len(got) != 0 {
		t.Errorf("Alex was nudged about Alex's own adds: %v", got)
	}
	if server.claimNudge(nudgeAdded, alexID, alexID, now) {
		t.Error("claimed a nudge from Alex to Alex")
	}
}

// =============================================================================
// The real sender: VAPID and RFC 8291 encryption against a stand-in push service
// =============================================================================

// hnDecrypt opens an aes128gcm Web Push body (RFC 8188, RFC 8291) the way the
// browser does, with the device's private key and auth secret.
func hnDecrypt(t *testing.T, body []byte, device *ecdh.PrivateKey, auth []byte) []byte {
	t.Helper()
	if len(body) < 21 {
		t.Fatalf("body too short: %d bytes", len(body))
	}
	salt, idLen := body[:16], int(body[20])
	serverPub, ciphertext := body[21:21+idLen], body[21+idLen:]
	pub, err := ecdh.P256().NewPublicKey(serverPub)
	if err != nil {
		t.Fatalf("server key: %v", err)
	}
	secret, err := device.ECDH(pub)
	if err != nil {
		t.Fatalf("ECDH: %v", err)
	}
	expand := func(r io.Reader, n int) []byte {
		out := make([]byte, n)
		if _, err := io.ReadFull(r, out); err != nil {
			t.Fatalf("hkdf: %v", err)
		}
		return out
	}
	info := append(append([]byte("WebPush: info\x00"), device.PublicKey().Bytes()...), serverPub...)
	ikm := expand(hkdf.New(sha256.New, secret, auth, info), 32)
	key := expand(hkdf.New(sha256.New, ikm, salt, []byte("Content-Encoding: aes128gcm\x00")), 16)
	nonce := expand(hkdf.New(sha256.New, ikm, salt, []byte("Content-Encoding: nonce\x00")), 12)
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	plain = bytes.TrimRight(plain, "\x00")
	if len(plain) == 0 || plain[len(plain)-1] != 2 {
		t.Fatalf("no record delimiter")
	}
	return plain[:len(plain)-1]
}

func TestNudges_RealWebPush_SignedEncryptedAndGoneDeviceRemoved(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	server.pushSend = nil // the real sender
	alex, alexID, _, beaID := hnPair(t, server)

	var mu sync.Mutex
	var got *http.Request
	var body []byte
	status := http.StatusCreated
	push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		got = r
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
	}))
	defer push.Close()

	device, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	endpoint := push.URL + "/push/bea-phone"
	if _, err := server.db.Exec("INSERT INTO push_subscriptions (endpoint, user_id, p256dh, auth) VALUES (?, ?, ?, ?)",
		endpoint, beaID, base64.RawURLEncoding.EncodeToString(device.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(auth)); err != nil {
		t.Fatalf("seed device: %v", err)
	}

	hnAtStore(server, alex)
	mu.Lock()
	if got == nil {
		mu.Unlock()
		t.Fatal("the push service got nothing")
	}
	if got.Method != http.MethodPost || got.URL.Path != "/push/bea-phone" {
		t.Errorf("request: %s %s", got.Method, got.URL.Path)
	}
	if ce := got.Header.Get("Content-Encoding"); ce != "aes128gcm" {
		t.Errorf("Content-Encoding = %q", ce)
	}
	// "At the store" matters only during the trip: urgent, and dropped after 30 minutes.
	if ttl, urgency := got.Header.Get("TTL"), got.Header.Get("Urgency"); ttl != "1800" || urgency != "high" {
		t.Errorf("TTL %q Urgency %q, want 1800 and high", ttl, urgency)
	}
	// Every push service must take 4096 bytes; Apple answers 413 above that.
	if len(body) > 4096 {
		t.Errorf("encrypted body is %d bytes, over the 4096 every push service accepts", len(body))
	}
	hnCheckVAPID(t, got.Header.Get("Authorization"), server.config.VAPID.PublicKey, push.URL, "mailto:nudges@groflo.test")
	var payload struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(hnDecrypt(t, body, device, auth), &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if payload.Title != "Someone in your household is at the store" {
		t.Errorf("title = %q", payload.Title)
	}
	status = http.StatusGone
	mu.Unlock()

	// A nudge of the other kind finds the device gone and removes it.
	hnAdd(t, server, alexID, "Milk", hnSettled(time.Now()))
	server.sendAddedNudges(time.Now())
	mu.Lock()
	if ttl, urgency := got.Header.Get("TTL"), got.Header.Get("Urgency"); ttl != "3600" || urgency != "" {
		t.Errorf("added: TTL %q Urgency %q, want 3600 and none", ttl, urgency)
	}
	mu.Unlock()
	if n := hnDeviceCount(t, server, beaID); n != 0 {
		t.Errorf("a device the push service called gone (410) is still stored")
	}
}

// hnCheckVAPID checks a VAPID Authorization header (RFC 8292): an ES256 JWT
// for the push service's origin with our contact as its subject, signed by
// the key it names, and that key is ours.
func hnCheckVAPID(t *testing.T, header, publicKey, audience, subject string) {
	t.Helper()
	token, key, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	if !ok || !strings.HasPrefix(header, "vapid t=") || key != publicKey {
		t.Fatalf("Authorization = %q, want vapid t=<jwt>, k=<our public key>", header)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", token)
	}
	var head struct {
		Alg string `json:"alg"`
	}
	var claims struct {
		Aud string `json:"aud"`
		Sub string `json:"sub"`
		Exp int64  `json:"exp"`
	}
	for i, v := range []interface{}{&head, &claims} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil || json.Unmarshal(raw, v) != nil {
			t.Fatalf("JWT part %d does not decode", i)
		}
	}
	if head.Alg != "ES256" || claims.Aud != audience || claims.Sub != subject {
		t.Errorf("JWT alg %q aud %q sub %q, want ES256, %q, %q", head.Alg, claims.Aud, claims.Sub, audience, subject)
	}
	if exp := time.Unix(claims.Exp, 0); exp.Before(time.Now()) || exp.After(time.Now().Add(24*time.Hour)) {
		t.Errorf("JWT exp %v, want within the next 24 hours", exp)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(publicKey)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("signature is not 64 raw bytes")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("the VAPID JWT is not signed by our key")
	}
}

// A push service that redirects is not followed: the server posts only to
// the push service host the subscription named.
func TestNudges_RealWebPush_RedirectsAreNotFollowed(t *testing.T) {
	server := newTestServer(t)
	hnEnable(t, server)
	server.pushSend = nil
	alex, _, _, beaID := hnPair(t, server)

	var followed int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&followed, 1)
	}))
	defer elsewhere.Close()
	push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/internal", http.StatusTemporaryRedirect)
	}))
	defer push.Close()

	device, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	if _, err := server.db.Exec("INSERT INTO push_subscriptions (endpoint, user_id, p256dh, auth) VALUES (?, ?, ?, ?)",
		push.URL+"/push/bea-phone", beaID, base64.RawURLEncoding.EncodeToString(device.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(auth)); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	hnAtStore(server, alex)
	if n := atomic.LoadInt32(&followed); n != 0 {
		t.Errorf("the redirect was followed %d times", n)
	}
	if n := hnDeviceCount(t, server, beaID); n != 1 {
		t.Errorf("a redirect removed the device: %d left", n)
	}
}
