package main

import (
	"net/http"
	"os"
	"path/filepath"
)

// The brand portal is served at {APP_BASE_URL}/brand on the app host (owner
// decision 2026-12-13). Its Vite build uses base "/brand/" and lands in
// static-brand/. The brand API keeps its own /brand/<name> routes; ServeMux
// sends an exact or longer registered pattern there first, so this handler
// only sees paths no API route claims.

// brandPortalURL is the portal's address, for email links and Stripe returns.
func (s *Server) brandPortalURL() string {
	return s.config.AppBaseURL + "/brand/"
}

// registerBrandPortal serves the portal build in dir under /brand/ by the
// consumer app's rule (serveSPA), with the portal's own index page. ServeMux
// redirects a bare "/brand" to "/brand/", so the consumer app never answers a
// /brand path.
func registerBrandPortal(mux *http.ServeMux, dir string) {
	portal := http.StripPrefix("/brand", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveSPA(w, r, dir, func(w http.ResponseWriter, r *http.Request) { serveBrandIndex(w, r, dir) })
	}))
	mux.HandleFunc("/brand/", func(w http.ResponseWriter, r *http.Request) {
		// Anything but a page load is an API call no route matched.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeNotFound(w, "Not found")
			return
		}
		portal.ServeHTTP(w, r)
	})
}

// serveBrandIndex sends the portal page without ServeFile's index.html
// redirect, and never cached so a deploy takes effect at once.
func serveBrandIndex(w http.ResponseWriter, r *http.Request, dir string) {
	f, err := os.Open(filepath.Join(dir, "index.html"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", info.ModTime(), f)
}
