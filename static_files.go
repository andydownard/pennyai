package main

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// serveSPA serves one request for a built single-page app in dir (static/ or
// static-brand/):
//
//   - a real regular file inside dir is served, with the cache headers below;
//   - a path with a segment starting with "." (/.env, /.git/config) or whose last
//     segment has a file extension but is not a real built file (/config.json,
//     /backup.zip) gets 404, so scanner probes no longer receive index.html with a 200;
//   - anything else is an app route and goes to index.
//
// Nothing outside dir is served: the cleaned path cannot climb out, and a symlink that
// resolves outside dir is refused. Directories are never listed.
func serveSPA(w http.ResponseWriter, r *http.Request, dir string, index func(http.ResponseWriter, *http.Request)) {
	clean := path.Clean("/" + r.URL.Path)
	for _, seg := range strings.Split(clean, "/") {
		if strings.HasPrefix(seg, ".") {
			http.NotFound(w, r)
			return
		}
	}
	if clean == "/index.html" {
		index(w, r)
		return
	}
	if file, ok := builtFile(dir, clean); ok {
		if strings.HasPrefix(clean, "/assets/") {
			// Hashed assets (Vite fingerprinted filenames) can be cached aggressively.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else if clean == "/sw.js" {
			// The service worker must not be cached: the browser checks it on each load.
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeFile(w, r, file)
		return
	}
	if path.Ext(clean) != "" {
		http.NotFound(w, r)
		return
	}
	index(w, r)
}

// builtFile returns the file a cleaned URL path names inside dir, when it is a regular
// file whose real location (after symlinks) is inside dir.
func builtFile(dir, clean string) (string, bool) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", false
	}
	real, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(clean)))
	if err != nil {
		return "", false
	}
	real, err = filepath.Abs(real)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	info, err := os.Stat(real)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return real, true
}
