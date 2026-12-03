package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// BRN-7: the brand logo upload trusted the MIME named in the data URI and
// accepted any image/* (including SVG with script), read an unbounded body,
// and the public serve route echoed the stored type with no nosniff or CSP.

const brn7SVG = `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`

func brn7Image(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, color.RGBA{uint8(x * 7), uint8(y * 11), 80, 255})
		}
	}
	return img
}

func brn7PNG(t *testing.T, side int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, brn7Image(side, side)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func brn7JPEG(t *testing.T, side int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, brn7Image(side, side), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func brn7GIF(t *testing.T, side int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.Encode(&buf, brn7Image(side, side), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func brn7Upload(server *Server, cookie *http.Cookie, image string) *httptest.ResponseRecorder {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequest(server.handleBrandLogoUpload, "POST", "/brand/logo", map[string]string{"image": image}, cookies)
}

func brn7Serve(server *Server, brandUserID int) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.HandleFunc("/brand/logo/", server.handleBrandLogoServe)
	req := httptest.NewRequest("GET", fmt.Sprintf("/brand/logo/%d", brandUserID), nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func brn7Stored(t *testing.T, server *Server, brandUserID int) (data, mime string) {
	t.Helper()
	server.db.QueryRow("SELECT COALESCE(logo_data,''), COALESCE(logo_mime,'') FROM brand_users WHERE id = ?", brandUserID).Scan(&data, &mime)
	return data, mime
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestBrandLogoUpload_RejectsSVG(t *testing.T) {
	server := newTestServer(t)
	cookie, id := brandRegister(t, server, "svg@brand.com", "password1234", "SVG Co")

	rr := brn7Upload(server, cookie, "data:image/svg+xml;base64,"+b64([]byte(brn7SVG)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("SVG upload: got %d, want 400: %s", rr.Code, rr.Body.String())
	}
	if data, _ := brn7Stored(t, server, id); data != "" {
		t.Fatal("SVG upload was stored")
	}
}

func TestBrandLogoUpload_MimeComesFromBytesNotHeader(t *testing.T) {
	server := newTestServer(t)
	cookie, id := brandRegister(t, server, "sniff@brand.com", "password1234", "Sniff Co")

	rr := brn7Upload(server, cookie, "data:image/png;base64,"+b64([]byte(brn7SVG)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("SVG labelled image/png: got %d, want 400: %s", rr.Code, rr.Body.String())
	}
	if data, _ := brn7Stored(t, server, id); data != "" {
		t.Fatal("SVG labelled image/png was stored")
	}

	rr = brn7Upload(server, cookie, "data:text/html;base64,"+b64(brn7PNG(t, 8)))
	if rr.Code != http.StatusOK {
		t.Fatalf("PNG labelled text/html: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if _, mime := brn7Stored(t, server, id); mime != "image/png" {
		t.Fatalf("logo_mime = %q, want image/png (from the bytes)", mime)
	}
}

func TestBrandLogoUpload_AcceptsPNGAndJPEG(t *testing.T) {
	server := newTestServer(t)
	cookie, id := brandRegister(t, server, "raster@brand.com", "password1234", "Raster Co")

	for _, tc := range []struct {
		name string
		img  []byte
		mime string
	}{
		{"jpeg", brn7JPEG(t, 8), "image/jpeg"},
		{"gif", brn7GIF(t, 8), "image/gif"},
		{"png", brn7PNG(t, 8), "image/png"},
	} {
		rr := brn7Upload(server, cookie, "data:"+tc.mime+";base64,"+b64(tc.img))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s upload: got %d, want 200: %s", tc.name, rr.Code, rr.Body.String())
		}
		if _, mime := brn7Stored(t, server, id); mime != tc.mime {
			t.Fatalf("%s: logo_mime = %q, want %q", tc.name, mime, tc.mime)
		}
	}

	// Raw base64 (no data: prefix) still works.
	if rr := brn7Upload(server, cookie, b64(brn7PNG(t, 8))); rr.Code != http.StatusOK {
		t.Fatalf("raw base64 PNG: got %d, want 200: %s", rr.Code, rr.Body.String())
	}

	w := brn7Serve(server, id)
	if w.Code != http.StatusOK {
		t.Fatalf("serve: got %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", ct)
	}
	if v := w.Header().Get("X-Content-Type-Options"); v != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", v)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("Content-Security-Policy = %q, want default-src 'none' and sandbox", csp)
	}
}

func TestBrandLogoServe_StoredSVGIs404(t *testing.T) {
	server := newTestServer(t)
	_, id := brandRegister(t, server, "oldsvg@brand.com", "password1234", "Old SVG Co")
	server.db.Exec("UPDATE brand_users SET logo_data = ?, logo_mime = ? WHERE id = ?", b64([]byte(brn7SVG)), "image/svg+xml", id)

	if w := brn7Serve(server, id); w.Code != http.StatusNotFound {
		t.Fatalf("stored SVG logo: got %d (%s), want 404", w.Code, w.Header().Get("Content-Type"))
	}
}

func TestBrandLogoServe_StoredBytesThatAreNotRasterIs404(t *testing.T) {
	server := newTestServer(t)
	_, id := brandRegister(t, server, "liar@brand.com", "password1234", "Liar Co")
	// A legacy row labelled image/png whose bytes are SVG must not be served.
	server.db.Exec("UPDATE brand_users SET logo_data = ?, logo_mime = ? WHERE id = ?", b64([]byte(brn7SVG)), "image/png", id)

	if w := brn7Serve(server, id); w.Code != http.StatusNotFound {
		t.Fatalf("stored SVG bytes under image/png: got %d, want 404", w.Code)
	}
}

func TestBrandLogoUpload_BodyOver1MB_Rejected(t *testing.T) {
	server := newTestServer(t)
	cookie, id := brandRegister(t, server, "huge@brand.com", "password1234", "Huge Co")

	// A valid small PNG plus a 2MB unknown field: an unbounded decoder reads
	// all of it and accepts the logo; a bounded one stops at 1MB.
	rr := doRequest(server.handleBrandLogoUpload, "POST", "/brand/logo", map[string]string{
		"image": "data:image/png;base64," + b64(brn7PNG(t, 8)),
		"pad":   strings.Repeat("A", 2<<20),
	}, []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest && rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("2MB body: got %d, want 400 or 413", rr.Code)
	}
	if data, _ := brn7Stored(t, server, id); data != "" {
		t.Fatal("oversized body stored a logo")
	}
}

func TestBrandLogoUpload_RequiresSession(t *testing.T) {
	server := newTestServer(t)
	rr := brn7Upload(server, nil, "data:image/png;base64,"+b64(brn7PNG(t, 8)))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("no session: got %d, want 401", rr.Code)
	}
}

func TestBrandLogoUpload_TwiceReplaces(t *testing.T) {
	server := newTestServer(t)
	cookieA, idA := brandRegister(t, server, "a@brand.com", "password1234", "A Co")
	cookieB, idB := brandRegister(t, server, "b@brand.com", "password1234", "B Co")

	pngB := brn7PNG(t, 4)
	if rr := brn7Upload(server, cookieB, "data:image/png;base64,"+b64(pngB)); rr.Code != http.StatusOK {
		t.Fatalf("B upload: %d", rr.Code)
	}

	first, second := brn7PNG(t, 8), brn7JPEG(t, 16)
	for _, img := range [][]byte{first, second} {
		if rr := brn7Upload(server, cookieA, "data:image/png;base64,"+b64(img)); rr.Code != http.StatusOK {
			t.Fatalf("A upload: %d %s", rr.Code, rr.Body.String())
		}
	}
	data, mime := brn7Stored(t, server, idA)
	if data != b64(second) || mime != "image/jpeg" {
		t.Fatalf("after two uploads A holds mime %q and %d chars; want the second (jpeg)", mime, len(data))
	}
	if dataB, mimeB := brn7Stored(t, server, idB); dataB != b64(pngB) || mimeB != "image/png" {
		t.Fatal("brand A's uploads changed brand B's logo")
	}
	if w := brn7Serve(server, idB); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), pngB) {
		t.Fatalf("serve B: got %d, wrong bytes", w.Code)
	}
}
