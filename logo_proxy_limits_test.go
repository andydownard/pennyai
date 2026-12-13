package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// logoStub points logoDevImageBaseURL at a local server and returns its
// request counter. found decides whether a domain has a logo.
func logoStub(t *testing.T, found func(path string) bool) *atomic.Int64 {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !found(r.URL.Path) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes(400))
	}))
	t.Cleanup(srv.Close)
	old := logoDevImageBaseURL
	logoDevImageBaseURL = srv.URL + "/"
	t.Cleanup(func() { logoDevImageBaseURL = old })
	return &hits
}

func logoRequest(server *Server, query, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/logo?"+query, nil)
	req.RemoteAddr = remoteAddr
	rr := httptest.NewRecorder()
	server.handleLogoProxy(rr, req)
	return rr
}

func TestLogoProxy_MissIsNegativeCached(t *testing.T) {
	server := newTestServer(t)
	server.config.LogoDevToken = "pk_test"
	hits := logoStub(t, func(string) bool { return false })

	for i := 0; i < 2; i++ {
		rr := logoRequest(server, "domain=nologo.example", "10.0.0.1:1234")
		if rr.Code != http.StatusNotFound {
			t.Fatalf("request %d: got %d, want 404", i+1, rr.Code)
		}
		if cc := rr.Header().Get("Cache-Control"); cc != "public, max-age=3600" {
			t.Errorf("request %d: Cache-Control = %q", i+1, cc)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("upstream fetches = %d, want 1 (miss must be remembered)", n)
	}
}

func TestLogoProxy_ExternalFetchesRateLimitedPerIP(t *testing.T) {
	server := newTestServer(t)
	server.config.LogoDevToken = "pk_test"
	hits := logoStub(t, func(string) bool { return false })

	for i := 0; i < 60; i++ {
		rr := logoRequest(server, fmt.Sprintf("domain=d%d.example", i), "10.0.0.2:1234")
		if rr.Code != http.StatusNotFound {
			t.Fatalf("request %d: got %d, want 404", i+1, rr.Code)
		}
	}
	rr := logoRequest(server, "domain=d60.example", "10.0.0.2:1234")
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("61st request: got %d, want 429", rr.Code)
	}
	if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("429 Cache-Control = %q, want no-store", cc)
	}
	if n := hits.Load(); n != 60 {
		t.Errorf("upstream fetches = %d, want 60", n)
	}
	// A limited request is not a miss: once the window passes the domain is
	// fetched again, so it must not be negative-cached.
	if _, ok := server.logoMiss.Load("d60.example"); ok {
		t.Error("rate-limited domain was recorded as a miss")
	}
}

func TestLogoProxy_OtherIPNotLimited(t *testing.T) {
	server := newTestServer(t)
	server.config.LogoDevToken = "pk_test"
	hits := logoStub(t, func(string) bool { return false })

	for i := 0; i < 61; i++ {
		logoRequest(server, fmt.Sprintf("domain=a%d.example", i), "10.0.0.3:1234")
	}
	before := hits.Load()
	rr := logoRequest(server, "domain=other.example", "10.0.0.4:1234")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("second IP: got %d, want 404 (fetched, no logo)", rr.Code)
	}
	if hits.Load() != before+1 {
		t.Errorf("second IP did not reach upstream: %d -> %d", before, hits.Load())
	}
}

func TestLogoProxy_CachedLogosNeverLimited(t *testing.T) {
	server := newTestServer(t)
	clearSeededBrands(t, server)
	server.config.LogoDevToken = "pk_test"
	hits := logoStub(t, func(string) bool { return true })

	res, err := server.db.Exec("INSERT INTO brands (name, domain) VALUES ('Stored', 'stored.example')")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := server.db.Exec("INSERT INTO brand_logos (brand_id, logo_data, content_type) VALUES (?, ?, 'image/png')", id, pngBytes(300)); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 200; i++ {
		rr := logoRequest(server, "domain=stored.example", "10.0.0.5:1234")
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d: got %d, want 200", i+1, rr.Code)
		}
		if rr.Body.Len() != 300 {
			t.Fatalf("request %d: body %d bytes, want 300", i+1, rr.Body.Len())
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("upstream fetches = %d, want 0", n)
	}
}

func TestLogoProxy_MemoryCacheBounded(t *testing.T) {
	server := newTestServer(t)
	server.config.LogoDevToken = "pk_test"
	logoStub(t, func(string) bool { return true })
	old := logoCacheMaxEntries
	logoCacheMaxEntries = 3
	t.Cleanup(func() { logoCacheMaxEntries = old })

	for i := 0; i < 6; i++ {
		rr := logoRequest(server, fmt.Sprintf("domain=b%d.example", i), "10.0.0.6:1234")
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d: got %d, want 200 (served even when not cached)", i+1, rr.Code)
		}
	}
	n := 0
	server.logoCache.Range(func(_, _ any) bool { n++; return true })
	if n > 3 {
		t.Errorf("logoCache entries = %d, want at most 3", n)
	}
}

func TestLogoProxy_InvalidDomainStill400(t *testing.T) {
	server := newTestServer(t)
	for _, q := range []string{"domain=bad%2Fpath", "domain=a%20b.com", ""} {
		rr := logoRequest(server, q, "10.0.0.7:1234")
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%q: got %d, want 400", q, rr.Code)
		}
	}
}

func TestLogoProxy_MissExpiresAndIsPruned(t *testing.T) {
	server := newTestServer(t)
	server.config.LogoDevToken = "pk_test"
	hits := logoStub(t, func(string) bool { return false })

	logoRequest(server, "domain=late.example", "10.0.0.8:1234")
	// Age the miss past its TTL: the next request fetches again.
	server.logoMiss.Store("late.example", time.Now().Add(-logoMissTTL-time.Minute))
	logoRequest(server, "domain=late.example", "10.0.0.8:1234")
	if n := hits.Load(); n != 2 {
		t.Errorf("upstream fetches = %d, want 2 after the miss expired", n)
	}

	server.logoMiss.Store("old.example", time.Now().Add(-logoMissTTL-time.Minute))
	server.logoFetchLimiter.Store("10.9.9.9", []time.Time{time.Now().Add(-2 * time.Minute)})
	pruneLimiters(server)
	if _, ok := server.logoMiss.Load("old.example"); ok {
		t.Error("expired miss survived the prune")
	}
	if _, ok := server.logoMiss.Load("late.example"); !ok {
		t.Error("fresh miss was pruned")
	}
	if _, ok := server.logoFetchLimiter.Load("10.9.9.9"); ok {
		t.Error("stale logo fetch limiter key survived the prune")
	}
}

func countLogoMisses(s *Server) int {
	n := 0
	s.logoMiss.Range(func(_, _ any) bool { n++; return true })
	return n
}

func TestLogoProxy_OverlongDomainRejected(t *testing.T) {
	server := newTestServer(t)
	clearSeededBrands(t, server)
	server.config.LogoDevToken = "pk_test"
	hits := logoStub(t, func(string) bool { return false })

	long := strings.Repeat("a", 246) + ".example" // 254 chars
	brand := strings.Repeat("b", 250)             // guessed domain: 254 chars
	for _, q := range []string{"domain=" + long, "brand=" + brand} {
		rr := logoRequest(server, q, "10.0.1.1:1234")
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%.20s...: got %d, want 400", q, rr.Code)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("upstream fetches = %d, want 0", n)
	}
	if n := countLogoMisses(server); n != 0 {
		t.Errorf("logoMiss entries = %d, want 0", n)
	}

	// 253 chars is the DNS maximum and is still accepted.
	ok := strings.Repeat("a", 245) + ".example"
	if rr := logoRequest(server, "domain="+ok, "10.0.1.1:1234"); rr.Code != http.StatusNotFound {
		t.Errorf("253-char domain: got %d, want 404", rr.Code)
	}
}

func TestLogoProxy_MissCacheBounded(t *testing.T) {
	server := newTestServer(t)
	server.config.LogoDevToken = "pk_test"
	logoStub(t, func(string) bool { return false })
	old := logoMissMaxEntries
	logoMissMaxEntries = 3
	t.Cleanup(func() { logoMissMaxEntries = old })

	// Six IPs so the per-IP fetch limit plays no part.
	for i := 0; i < 6; i++ {
		rr := logoRequest(server, fmt.Sprintf("domain=m%d.example", i), fmt.Sprintf("10.0.2.%d:1234", i))
		if rr.Code != http.StatusNotFound {
			t.Fatalf("request %d: got %d, want 404 (served even when not remembered)", i+1, rr.Code)
		}
	}
	if n := countLogoMisses(server); n != 3 {
		t.Errorf("logoMiss entries = %d, want 3", n)
	}
	// Re-recording a known miss refreshes it without taking a new slot.
	server.recordLogoMiss("m0.example")
	if n := server.logoMissCount.Load(); n != 3 {
		t.Errorf("logoMissCount = %d, want 3", n)
	}

	// Pruning frees slots for new misses.
	server.logoMiss.Range(func(k, _ any) bool {
		server.logoMiss.Store(k, time.Now().Add(-logoMissTTL-time.Minute))
		return true
	})
	server.pruneLogoMisses()
	if n := server.logoMissCount.Load(); n != 0 {
		t.Errorf("logoMissCount after prune = %d, want 0", n)
	}
	logoRequest(server, "domain=fresh.example", "10.0.2.9:1234")
	if _, ok := server.logoMiss.Load("fresh.example"); !ok {
		t.Error("miss not recorded after prune freed space")
	}
}
