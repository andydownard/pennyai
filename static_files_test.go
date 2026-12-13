package main

// The SPA catch-all serves real built files, falls back to index.html for app routes, and
// answers 404 to scanner probes (/.env, /.git/config, /config.json, /backup.zip) instead of
// handing them index.html with a 200. It never serves a file from outside the built dist.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// staticTestDist builds a small dist: index.html, a hashed asset, sw.js, a manifest, and an
// assets directory. A secret sits beside the dist, and a symlink inside points at it.
func staticTestDist(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dist := filepath.Join(root, "static")
	files := map[string]string{
		"index.html":            "<html>INDEX</html>",
		"assets/index-abc12.js": "console.log('app')",
		"sw.js":                 "self.addEventListener('fetch',()=>{})",
		"manifest.json":         `{"name":"Groflo"}`,
		"penny.png":             "PNG",
	}
	for rel, body := range files {
		p := filepath.Join(dist, filepath.FromSlash(rel))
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
	if err := os.Symlink(filepath.Join(root, "secret.env"), filepath.Join(dist, "leak.txt")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	return dist
}

func staticGet(t *testing.T, dist, target string) (int, string, http.Header) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	serveSPA(rec, req, dist, func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(dist, "index.html"))
	})
	body, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(body), rec.Header()
}

// Negative: scanner probes get 404, never the SPA's index.html with a 200.
func TestServeSPA_ScannerProbesAre404(t *testing.T) {
	dist := staticTestDist(t)
	for _, p := range []string{
		"/.env", "/.git/config", "/.git/HEAD", "/config.json", "/backup.zip",
		"/wp-login.php", "/.aws/credentials", "/.DS_Store", "/db.sql", "/app/.env",
		"/assets/missing-xyz.js", "/static/../secret.env", "/site.tar.gz", "/dump.BAK",
		"/docker-compose.yml", "/settings.ini", "/error.log", "/server.key", "/repo.git",
		"/cert.pem", "/config.toml", "/app.yaml",
		// Escaped dot segments reach the handler decoded (ServeMux cleans the escaped
		// path): a path that tries to climb out is a probe, not an app route.
		"/%2e%2e/server.go", "/assets/%2e%2e/%2e%2e/etc/passwd", "/%2e/settings",
	} {
		code, body, _ := staticGet(t, dist, p)
		if code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
		if strings.Contains(body, "INDEX") {
			t.Errorf("GET %s served index.html", p)
		}
	}
}

// Positive: app routes still get index.html for SPA routing. A dot that is not a scanner
// extension is still an app route: a pasted "/r/ABC." (a sentence's full stop) gets the page.
func TestServeSPA_AppRoutesGetIndex(t *testing.T) {
	dist := staticTestDist(t)
	for _, p := range []string{"/", "/list", "/settings", "/join/ABC123", "/shared/9f8e7d", "/r/xyz",
		"/r/ABC.", "/join/abc.def", "/shared/x.y"} {
		code, body, _ := staticGet(t, dist, p)
		if code != http.StatusOK || !strings.Contains(body, "INDEX") {
			t.Errorf("GET %s = %d %q, want 200 index.html", p, code, body)
		}
	}
}

// Positive: real built files are served, with the cache headers they had before.
func TestServeSPA_RealFilesAreServed(t *testing.T) {
	dist := staticTestDist(t)
	code, body, h := staticGet(t, dist, "/assets/index-abc12.js")
	if code != http.StatusOK || body != "console.log('app')" {
		t.Errorf("asset: %d %q", code, body)
	}
	if got := h.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("asset Cache-Control = %q", got)
	}
	code, _, h = staticGet(t, dist, "/sw.js")
	if code != http.StatusOK || h.Get("Cache-Control") != "no-cache" {
		t.Errorf("sw.js: %d, Cache-Control %q", code, h.Get("Cache-Control"))
	}
	for _, p := range []string{"/manifest.json", "/penny.png"} {
		if code, _, _ := staticGet(t, dist, p); code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", p, code)
		}
	}
	// /index.html goes to the index handler (which redirects it to /), never a 404.
	if code, _, _ := staticGet(t, dist, "/index.html"); code == http.StatusNotFound {
		t.Errorf("GET /index.html = 404")
	}
}

// Negative: nothing outside the dist is served, even through a symlink inside it, and a
// directory is never listed.
func TestServeSPA_NeverServesOutsideDistOrListsDirectories(t *testing.T) {
	dist := staticTestDist(t)
	code, body, _ := staticGet(t, dist, "/leak.txt")
	// .txt is not a scanner extension, so it falls to the app's index; what matters is that
	// the file behind the symlink is never sent.
	if strings.Contains(body, "SECRET") {
		t.Errorf("symlink out of the dist served the outside file: %d %q", code, body)
	}
	code, body, _ = staticGet(t, dist, "/assets/")
	if strings.Contains(body, "index-abc12.js") {
		t.Errorf("GET /assets/ listed the directory: %d %q", code, body)
	}
}
