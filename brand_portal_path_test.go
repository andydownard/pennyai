package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Andy's decision (2026-12-13): the brand portal is served at
// {APP_BASE_URL}/brand on the live app host. Its build lives under /brand/,
// the brand API keeps its /brand/<name> routes, the consumer app never
// answers a /brand path, and the brand session cookie is scoped to /brand.

// brandPortalDir writes a fake portal build: index.html and one asset.
func brandPortalDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("BRAND-INDEX"), 0o644)
	os.WriteFile(filepath.Join(dir, "assets", "index-abc.js"), []byte("BRAND-JS"), 0o644)
	return dir
}

// brandTestMux mirrors main's wiring: a brand API route, the consumer
// catch-all, and the portal registered by registerBrandPortal.
func brandTestMux(t *testing.T) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/brand/me", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "API-ME") })
	mux.HandleFunc("/brand/deals/", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "API-DEALS") })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "CONSUMER") })
	registerBrandPortal(mux, brandPortalDir(t))
	return mux
}

func serve(mux http.Handler, method, target string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(method, target, nil))
	return rr
}

func TestBrandPortal_ServedUnderBrandPath(t *testing.T) {
	mux := brandTestMux(t)
	cases := []struct {
		method, target string
		code           int
		body           string
	}{
		{"GET", "/brand/", 200, "BRAND-INDEX"},
		{"GET", "/brand/index.html", 200, "BRAND-INDEX"},
		{"GET", "/brand/assets/index-abc.js", 200, "BRAND-JS"},
		{"GET", "/brand/dashboard/settings", 200, "BRAND-INDEX"}, // SPA fallback
		{"HEAD", "/brand/account", 200, ""},
		{"GET", "/brand/me", 200, "API-ME"},          // API routes still win
		{"GET", "/brand/deals/12", 200, "API-DEALS"}, // API subtree still wins
		{"GET", "/", 200, "CONSUMER"},                // consumer untouched
		{"GET", "/list", 200, "CONSUMER"},
	}
	for _, c := range cases {
		rr := serve(mux, c.method, c.target)
		if rr.Code != c.code || (c.body != "" && !strings.Contains(rr.Body.String(), c.body)) {
			t.Errorf("%s %s: got %d %q, want %d containing %q", c.method, c.target, rr.Code, rr.Body.String(), c.code, c.body)
		}
	}
}

// "/brand" without the slash goes to the portal, never the consumer app.
func TestBrandPortal_BarePathRedirectsToPortal(t *testing.T) {
	isRedirect := func(code int) bool { return code == 301 || code == 307 || code == 308 }
	rr := serve(brandTestMux(t), "GET", "/brand")
	if !isRedirect(rr.Code) || rr.Header().Get("Location") != "/brand/" {
		t.Fatalf("GET /brand: got %d Location=%q, want a redirect to /brand/", rr.Code, rr.Header().Get("Location"))
	}
	rr = serve(brandTestMux(t), "GET", "/brand?deposit=success")
	if loc := rr.Header().Get("Location"); !isRedirect(rr.Code) || loc != "/brand/?deposit=success" {
		t.Fatalf("GET /brand?deposit=success: got %d Location=%q", rr.Code, loc)
	}
}

// Probes for files that do not exist get 404, not the portal page, and
// nothing outside the build directory is reachable.
func TestBrandPortal_ScannerProbesAre404(t *testing.T) {
	mux := brandTestMux(t)
	for _, target := range []string{
		"/brand/.env",
		"/brand/.git/config",
		"/brand/wp-login.php",
		"/brand/assets/missing.js",
		"/brand/config.json",
		"/brand/../server.go",
		"/brand/%2e%2e/server.go",
	} {
		rr := serve(mux, "GET", target)
		if rr.Code == http.StatusOK && strings.Contains(rr.Body.String(), "BRAND-INDEX") {
			t.Errorf("GET %s served the portal page", target)
		}
		if strings.Contains(rr.Body.String(), "package main") {
			t.Errorf("GET %s leaked a file outside the build", target)
		}
		if rr.Code == http.StatusOK {
			t.Errorf("GET %s: got 200, want an error status", target)
		}
	}
}

// Only GET and HEAD reach the portal; an unknown API call stays a JSON 404.
func TestBrandPortal_UnknownBrandAPICallIs404JSON(t *testing.T) {
	rr := serve(brandTestMux(t), "POST", "/brand/not-a-route")
	if rr.Code != http.StatusNotFound || !strings.Contains(rr.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("POST /brand/not-a-route: got %d %s", rr.Code, rr.Header().Get("Content-Type"))
	}
}

// The portal follows the consumer app's one rule (serveSPA): built files as
// they are, deep links get the portal page, and probes, dot paths and missing
// assets get 404. A real dotfile or a symlink out of the build is never sent.
func TestBrandPortal_FollowsTheSPARule(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "static-brand")
	files := map[string]string{
		"index.html":          "BRAND-INDEX",
		"assets/index-abc.js": "BRAND-JS",
		".hidden":             "HIDDEN",
	}
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "secret.env"), []byte("SECRET=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "secret.env"), filepath.Join(dir, "leak.txt")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	mux := http.NewServeMux()
	registerBrandPortal(mux, dir)

	cases := []struct {
		target string
		code   int
		body   string
	}{
		{"/brand/", 200, "BRAND-INDEX"},
		{"/brand/deals", 200, "BRAND-INDEX"},            // deep link
		{"/brand/deals/12/edit", 200, "BRAND-INDEX"},    // nested deep link
		{"/brand/r/ABC.", 200, "BRAND-INDEX"},           // a dot that is not a scanner extension
		{"/brand/assets/index-abc.js", 200, "BRAND-JS"}, // built asset
		{"/brand/assets/missing.js", 404, ""},           // missing asset
		{"/brand/assets/missing", 404, ""},              // missing asset, no extension
		{"/brand/.env", 404, ""},                        // dot path probe
		{"/brand/.hidden", 404, ""},                     // a real dotfile is still not served
		{"/brand/backup.zip", 404, ""},                  // scanner extension
		{"/brand/leak.txt", 200, "BRAND-INDEX"},         // symlink out of the build: page, not the file
	}
	for _, c := range cases {
		rr := serve(mux, "GET", c.target)
		if rr.Code != c.code {
			t.Errorf("GET %s: got %d, want %d", c.target, rr.Code, c.code)
		}
		if c.body != "" && !strings.Contains(rr.Body.String(), c.body) {
			t.Errorf("GET %s: body %q, want it to contain %q", c.target, rr.Body.String(), c.body)
		}
		for _, leaked := range []string{"HIDDEN", "SECRET"} {
			if strings.Contains(rr.Body.String(), leaked) {
				t.Errorf("GET %s leaked %s", c.target, leaked)
			}
		}
	}
}

func TestBrandPortal_CacheHeaders(t *testing.T) {
	mux := brandTestMux(t)
	if cc := serve(mux, "GET", "/brand/assets/index-abc.js").Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("asset Cache-Control = %q, want immutable", cc)
	}
	if cc := serve(mux, "GET", "/brand/").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("index Cache-Control = %q, want no-cache", cc)
	}
}

func TestBrandPortalURL(t *testing.T) {
	server := newTestServer(t)
	if got := server.brandPortalURL(); got != "https://groflo.rallytasks.com/brand/" {
		t.Fatalf("brandPortalURL = %q", got)
	}
}

// Stripe Checkout returns the brand to the portal on the app host.
func TestBrandDeposit_StripeReturnsToBrandPath(t *testing.T) {
	server := newTestServer(t)
	server.config.StripeSecretKey = "sk_test_stub"
	cookie, _ := brandRegister(t, server, "dep-path@brand.com", "password1234", "PathCo")
	var gotBody string
	stubDefaultClient(t, func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		return stubResponse(200, `{"id":"cs_test_1","url":"https://checkout.stripe.com/c/pay/cs_test_1"}`), nil
	})
	body := depositBody(12345)
	rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", body, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("deposit: got %d: %s", rr.Code, rr.Body.String())
	}
	// Checkout returns with the attempt, so the portal can wait for that deposit.
	attempt := "&attempt=" + url.QueryEscape(body["idempotency_key"].(string))
	form, _ := url.ParseQuery(gotBody)
	if got := form.Get("success_url"); got != "https://groflo.rallytasks.com/brand/?deposit=success"+attempt {
		t.Errorf("success_url = %q", got)
	}
	if got := form.Get("cancel_url"); got != "https://groflo.rallytasks.com/brand/?deposit=cancel"+attempt {
		t.Errorf("cancel_url = %q", got)
	}
}

// The recap's View Dashboard button opens the portal on the app host.
func TestBrandDigest_DashboardLinkIsBrandPath(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	dueDigestBrand(t, server, "dashlink@brand.com")
	server.sendPendingBrandDigests()

	mu.Lock()
	defer mu.Unlock()
	for _, c := range *calls {
		m := decodeSendGrid(t, c.body)
		if strings.Contains(m.Personalizations[0].Subject, "Weekly Recap") {
			if !strings.Contains(m.html(), `href="https://groflo.rallytasks.com/brand/"`) {
				t.Fatalf("recap dashboard link is not the /brand portal:\n%s", m.html())
			}
			if strings.Contains(m.html(), "brands.groflo.io") {
				t.Fatal("recap still links the unattached brands.groflo.io host")
			}
			return
		}
	}
	t.Fatal("no recap email was sent")
}

func brandCookieFrom(t *testing.T, rr *httptest.ResponseRecorder) []*http.Cookie {
	t.Helper()
	var out []*http.Cookie
	for _, c := range rr.Result().Cookies() {
		if c.Name == "brand_session" {
			out = append(out, c)
		}
	}
	return out
}

// The brand session cookie is sent only to /brand paths, never to the
// consumer app that now shares the host, and has a different name from the
// consumer "session" cookie.
func TestBrandSessionCookie_ScopedToBrandPath(t *testing.T) {
	server := newTestServer(t)
	server.config.SecureCookies = true
	rr := doRequest(server.handleBrandRegister, "POST", "/brand/register", map[string]string{
		"email": "cookie@brand.com", "password": "password1234", "company_name": "Cookie Co",
	}, nil)
	cs := brandCookieFrom(t, rr)
	if len(cs) != 1 || cs[0].Path != "/brand" || !cs[0].HttpOnly || !cs[0].Secure {
		t.Fatalf("register cookie = %+v, want one HttpOnly Secure cookie with Path /brand", cs)
	}

	rr = doRequest(server.handleBrandLogin, "POST", "/brand/login", map[string]string{
		"email": "cookie@brand.com", "password": "password1234",
	}, nil)
	if cs = brandCookieFrom(t, rr); len(cs) != 1 || cs[0].Path != "/brand" {
		t.Fatalf("login cookie = %+v, want Path /brand", cs)
	}
}

// Sign-out clears the /brand cookie and any older cookie set at "/".
func TestBrandLogout_ClearsScopedAndLegacyCookies(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "logout@brand.com", "password1234", "Logout Co")
	rr := doRequest(server.handleBrandLogout, "POST", "/brand/logout", nil, []*http.Cookie{cookie})
	paths := map[string]bool{}
	for _, c := range brandCookieFrom(t, rr) {
		if c.MaxAge >= 0 {
			t.Errorf("logout cookie at %q is not cleared (MaxAge %d)", c.Path, c.MaxAge)
		}
		paths[c.Path] = true
	}
	if !paths["/brand"] || !paths["/"] {
		t.Fatalf("logout cleared paths %v, want both /brand and /", paths)
	}
	if rr := doRequest(server.handleBrandMe, "GET", "/brand/me", nil, []*http.Cookie{cookie}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("session still works after logout: %d", rr.Code)
	}
}
