package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (s *Server) handleLogoProxy(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	domain := r.URL.Query().Get("domain")
	brand := r.URL.Query().Get("brand")

	// If brand name provided, resolve to domain via brands table
	if brand != "" && domain == "" {
		var d string
		if err := s.db.QueryRow("SELECT domain FROM brands WHERE LOWER(name) = LOWER(?)", brand).Scan(&d); err == nil {
			domain = d
		} else {
			// Guess domain from brand name
			domain = strings.ToLower(brand)
			domain = strings.Map(func(r rune) rune {
				if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
					return r
				}
				return -1
			}, domain) + ".com"
		}
	}

	if domain == "" {
		writeBadRequest(w, "Missing domain or brand parameter")
		return
	}
	// Sanitize: only allow alphanumeric, dots, hyphens
	for _, c := range domain {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-') {
			writeBadRequest(w, "Invalid domain")
			return
		}
	}
	// 253 is the DNS maximum; longer keys would only pin memory in the caches.
	if len(domain) > 253 {
		writeBadRequest(w, "Invalid domain")
		return
	}

	cacheKey := strings.ToLower(domain)

	// Layer 1: in-memory cache
	if cached, ok := s.logoCache.Load(cacheKey); ok {
		cl := cached.(*cachedLogo)
		w.Header().Set("Content-Type", cl.contentType)
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", logoCacheMaxAge))
		w.Write(cl.data)
		return
	}

	// A recent Logo.dev miss: answer the same 404 without DB or network work.
	if v, ok := s.logoMiss.Load(cacheKey); ok && time.Since(v.(time.Time)) < logoMissTTL {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.WriteHeader(http.StatusNotFound)
		return
	}

	// Layer 2: database BLOB
	var logoData []byte
	var contentType string
	err := s.db.QueryRow(
		"SELECT bl.logo_data, bl.content_type FROM brand_logos bl JOIN brands b ON b.id = bl.brand_id WHERE LOWER(b.domain) = LOWER(?)",
		domain,
	).Scan(&logoData, &contentType)
	if err == nil && len(logoData) > 0 {
		s.storeLogo(cacheKey, &cachedLogo{data: logoData, contentType: contentType})
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", logoCacheMaxAge))
		w.Write(logoData)
		return
	}

	// Layer 3: fetch from external APIs
	var brandID int
	var brandName string
	s.db.QueryRow("SELECT id, name FROM brands WHERE LOWER(domain) = LOWER(?)", domain).Scan(&brandID, &brandName)

	// Only this layer spends the Logo.dev token, so only it is rate limited.
	if checkRateLimitBucket(&s.logoFetchLimiter, getClientIP(r), time.Minute, logoFetchPerMinute) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	logoData, contentType = fetchBrandLogo(domain, s.config.LogoDevSecret, s.config.LogoDevToken)
	if logoData != nil {
		// Store in the database if brand exists (async)
		if brandID > 0 {
			go func(id int, data []byte, ct string) {
				defer recoverBackground("storeBrandLogo")
				s.db.Exec(
					`INSERT INTO brand_logos (brand_id, logo_data, content_type, fetched_at, source) VALUES (?, ?, ?, CURRENT_TIMESTAMP, 'logodev')
					ON CONFLICT(brand_id) DO UPDATE SET logo_data = excluded.logo_data, content_type = excluded.content_type, fetched_at = excluded.fetched_at, source = excluded.source`,
					id, data, ct,
				)
			}(brandID, logoData, contentType)
		}
		s.storeLogo(cacheKey, &cachedLogo{data: logoData, contentType: contentType})
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", logoCacheMaxAge))
		w.Write(logoData)
		return
	}

	// No real logo found — remember the miss, return 404 so frontend falls back to emoji
	s.recordLogoMiss(cacheKey)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusNotFound)
}

// fetchBrandLogo fetches a brand logo from Logo.dev.
//
// Logo.dev issues two credentials:
//   - Public token  (pk_...): validated by Referer header — only works in browsers
//     where the referring page matches a registered domain. Server-side Go HTTP
//     clients send no Referer, so Logo.dev rejects these requests with non-200.
//   - Secret key    (sk_...): for Logo.dev's REST API only. The image CDN
//     rejects it with 401 (verified 2026-10-03), so it is never sent there.
//
// The image CDN accepts the publishable token from a server when the request
// carries a Referer, so that is what we send. secretKey is accepted for
// signature compatibility and ignored: preferring it made every logo fetch
// fail whenever LOGODEV_SECRET was configured.
func fetchBrandLogo(domain, secretKey, publicToken string) ([]byte, string) {
	_ = secretKey
	token := publicToken
	useReferer := true
	if token == "" {
		return nil, ""
	}
	client := &http.Client{Timeout: 5 * time.Second}
	reqURL := logoDevImageBaseURL + url.QueryEscape(domain) + "?token=" + url.QueryEscape(token) + "&size=128&format=png"
	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, ""
	}
	if useReferer {
		req.Header.Set("Referer", "https://app.groflo.io/")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		io.Copy(io.Discard, resp.Body) // drain for connection reuse
		return nil, ""
	}
	data, err := io.ReadAll(resp.Body)
	if err == nil && len(data) > 200 {
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "image/png"
		}
		return data, ct
	}
	return nil, ""
}

// warmLogoCache pre-fetches logos for brands missing from the brand_logos table.
// Runs in the background after server starts.
func (s *Server) warmLogoCache() {
	// First, load all existing logos into memory
	rows, err := s.db.Query("SELECT b.domain, bl.logo_data, bl.content_type FROM brand_logos bl JOIN brands b ON b.id = bl.brand_id")
	if err == nil {
		count := 0
		for rows.Next() {
			var domain, ct string
			var data []byte
			if rows.Scan(&domain, &data, &ct) == nil {
				s.storeLogo(strings.ToLower(domain), &cachedLogo{data: data, contentType: ct})
				count++
			}
		}
		rows.Close() // close explicitly before next query to avoid holding cursor
		if count > 0 {
			log.Printf("[logos] loaded %d logos from database", count)
		}
	}

	// Collect missing logos first, then close the cursor before any HTTP I/O
	type missingBrand struct {
		id     int
		name   string
		domain string
	}
	var missing []missingBrand
	rows2, err := s.db.Query(`
		SELECT b.id, b.name, b.domain FROM brands b
		LEFT JOIN brand_logos bl ON bl.brand_id = b.id
		WHERE bl.brand_id IS NULL AND b.domain != ''
	`)
	if err != nil {
		return
	}
	for rows2.Next() {
		var mb missingBrand
		if rows2.Scan(&mb.id, &mb.name, &mb.domain) == nil {
			missing = append(missing, mb)
		}
	}
	rows2.Close()

	for _, mb := range missing {
		data, ct := fetchBrandLogo(mb.domain, s.config.LogoDevSecret, s.config.LogoDevToken)
		if data != nil {
			s.db.Exec(
				`INSERT INTO brand_logos (brand_id, logo_data, content_type, fetched_at, source) VALUES (?, ?, ?, CURRENT_TIMESTAMP, 'logodev')
					ON CONFLICT(brand_id) DO UPDATE SET logo_data = excluded.logo_data, content_type = excluded.content_type, fetched_at = excluded.fetched_at, source = excluded.source`,
				mb.id, data, ct,
			)
			s.storeLogo(strings.ToLower(mb.domain), &cachedLogo{data: data, contentType: ct})
			log.Printf("[logos] fetched logo for %s (%s)", mb.name, mb.domain)
		}
		if s.config.LogoDevToken != "" {
			time.Sleep(500 * time.Millisecond) // rate limit the Logo.dev calls actually made
		}
	}
	log.Printf("[logos] warm-up complete")
}

func (s *Server) handleBrands(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	rows, err := s.db.Query("SELECT name, domain FROM brands")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal error"})
		return
	}
	defer rows.Close()

	result := make(map[string]string)
	for rows.Next() {
		var name, domain string
		if err := rows.Scan(&name, &domain); err != nil {
			continue
		}
		result[strings.ToLower(name)] = domain
	}
	if err := rows.Err(); err != nil {
		log.Printf("[brands] row iteration error: %v", err)
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	json.NewEncoder(w).Encode(result)
}

// Bounds on the public logo proxy. Variables so tests can lower them.
var (
	logoCacheMaxEntries int64 = 5000      // keys kept in the in-memory logo cache
	logoMissTTL               = time.Hour // how long a Logo.dev miss is remembered
	logoFetchPerMinute        = 60        // Logo.dev fetches per client IP per minute
	logoMissMaxEntries  int64 = 5000      // keys kept in the Logo.dev miss cache
)

// storeLogo caches a logo in memory. Replacing an existing key always works; a
// new key is added only while the cache holds fewer than logoCacheMaxEntries.
// Logos that do not fit are still served from brand_logos or Logo.dev.
func (s *Server) storeLogo(key string, cl *cachedLogo) {
	if _, ok := s.logoCache.Load(key); ok {
		s.logoCache.Store(key, cl)
		return
	}
	if s.logoCacheCount.Add(1) > logoCacheMaxEntries {
		s.logoCacheCount.Add(-1)
		return
	}
	if _, loaded := s.logoCache.LoadOrStore(key, cl); loaded {
		s.logoCacheCount.Add(-1)
	}
}

// recordLogoMiss remembers a Logo.dev miss. Refreshing a known key always
// works; a new key is added only while the map holds fewer than
// logoMissMaxEntries, so the map stays bounded however many clients ask.
func (s *Server) recordLogoMiss(key string) {
	now := time.Now()
	if old, ok := s.logoMiss.Load(key); ok && s.logoMiss.CompareAndSwap(key, old, now) {
		return
	}
	if s.logoMissCount.Add(1) > logoMissMaxEntries {
		s.logoMissCount.Add(-1)
		return
	}
	if _, loaded := s.logoMiss.LoadOrStore(key, now); loaded {
		s.logoMissCount.Add(-1)
	}
}

// pruneLogoMisses drops misses older than logoMissTTL.
func (s *Server) pruneLogoMisses() {
	s.logoMiss.Range(func(k, v any) bool {
		if time.Since(v.(time.Time)) >= logoMissTTL && s.logoMiss.CompareAndDelete(k, v) {
			s.logoMissCount.Add(-1)
		}
		return true
	})
}

// logoDevImageBaseURL is the Logo.dev image CDN. A variable so tests can point
// it at a local server.
var logoDevImageBaseURL = "https://img.logo.dev/"
