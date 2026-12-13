package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// countPlacesUpstream stubs Google and counts calls; it keeps the last body.
func countPlacesUpstream(t *testing.T) (calls *int, lastBody *string) {
	t.Helper()
	var mu sync.Mutex
	n, body := 0, ""
	stubDefaultTransport(t, func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		if r.Body != nil {
			b, _ := io.ReadAll(r.Body)
			body = string(b)
		}
		if strings.Contains(r.URL.Path, "autocomplete") {
			return stubResponse(200, `{"suggestions":[{"placePrediction":{"placeId":"abc","text":{"text":"1 Main St"}}}]}`), nil
		}
		return stubResponse(200, `{"formattedAddress":"1 Main St"}`), nil
	})
	return &n, &body
}

const placesAutoPath = "/api/places/autocomplete?input=main+street"

func TestPlacesAutocomplete_RateLimitedPerUser(t *testing.T) {
	server := newTestServer(t)
	server.config.GooglePlacesAPIKey = "places-key"
	cookie, _ := loginUser(t, server, "5550140101")
	calls, _ := countPlacesUpstream(t)

	for i := 0; i < 60; i++ {
		if rr := doRequest(server.handlePlacesAutocomplete, "GET", placesAutoPath, nil, []*http.Cookie{cookie}); rr.Code != http.StatusOK {
			t.Fatalf("request %d: got %d, want 200", i+1, rr.Code)
		}
	}
	rr := doRequest(server.handlePlacesAutocomplete, "GET", placesAutoPath, nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("61st request: got %d, want 429", rr.Code)
	}
	if got := parseJSON(rr)["error"]; got != "Too many address lookups. Try again in a minute." {
		t.Errorf("429 error = %v", got)
	}
	if *calls != 60 {
		t.Errorf("upstream calls = %d, want 60", *calls)
	}
}

func TestPlacesDetail_SharesTheUserLimit(t *testing.T) {
	server := newTestServer(t)
	server.config.GooglePlacesAPIKey = "places-key"
	cookie, _ := loginUser(t, server, "5550140102")
	calls, _ := countPlacesUpstream(t)

	for i := 0; i < 60; i++ {
		doRequest(server.handlePlacesAutocomplete, "GET", placesAutoPath, nil, []*http.Cookie{cookie})
	}
	rr := doRequest(server.handlePlacesDetail, "GET", "/api/places/detail?place_id=abc", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("detail after 60 lookups: got %d, want 429", rr.Code)
	}
	if *calls != 60 {
		t.Errorf("upstream calls = %d, want 60", *calls)
	}
}

func TestPlaces_OtherUserNotLimited(t *testing.T) {
	server := newTestServer(t)
	server.config.GooglePlacesAPIKey = "places-key"
	cookieA, _ := loginUser(t, server, "5550140103")
	cookieB, _ := loginUser(t, server, "5550140104")
	countPlacesUpstream(t)

	for i := 0; i < 61; i++ {
		doRequest(server.handlePlacesAutocomplete, "GET", placesAutoPath, nil, []*http.Cookie{cookieA})
	}
	if rr := doRequest(server.handlePlacesAutocomplete, "GET", placesAutoPath, nil, []*http.Cookie{cookieA}); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("user A: got %d, want 429", rr.Code)
	}
	if rr := doRequest(server.handlePlacesAutocomplete, "GET", placesAutoPath, nil, []*http.Cookie{cookieB}); rr.Code != http.StatusOK {
		t.Errorf("user B autocomplete: got %d, want 200", rr.Code)
	}
	if rr := doRequest(server.handlePlacesDetail, "GET", "/api/places/detail?place_id=abc", nil, []*http.Cookie{cookieB}); rr.Code != http.StatusOK {
		t.Errorf("user B detail: got %d, want 200", rr.Code)
	}
}

func TestPlacesAutocomplete_LongInput_NoUpstream(t *testing.T) {
	server := newTestServer(t)
	server.config.GooglePlacesAPIKey = "places-key"
	cookie, _ := loginUser(t, server, "5550140105")
	calls, _ := countPlacesUpstream(t)

	rr := doRequest(server.handlePlacesAutocomplete, "GET", "/api/places/autocomplete?input="+strings.Repeat("a", 5000), nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != "[]" {
		t.Errorf("long input: %d %q, want 200 []", rr.Code, rr.Body.String())
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d, want 0", *calls)
	}
}

func TestPlacesDetail_LongPlaceID_400(t *testing.T) {
	server := newTestServer(t)
	server.config.GooglePlacesAPIKey = "places-key"
	cookie, _ := loginUser(t, server, "5550140106")
	calls, _ := countPlacesUpstream(t)

	rr := doRequest(server.handlePlacesDetail, "GET", "/api/places/detail?place_id="+strings.Repeat("a", 301), nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("long place_id: got %d, want 400", rr.Code)
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d, want 0", *calls)
	}
}

func TestPlacesAutocomplete_BodyIsValidJSON(t *testing.T) {
	server := newTestServer(t)
	server.config.GooglePlacesAPIKey = "places-key"
	cookie, _ := loginUser(t, server, "5550140107")
	_, body := countPlacesUpstream(t)

	input := "caf\x01é main"
	rr := doRequest(server.handlePlacesAutocomplete, "GET", "/api/places/autocomplete?input="+url.QueryEscape(input), nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d", rr.Code)
	}
	if !json.Valid([]byte(*body)) {
		t.Fatalf("upstream body is not valid JSON: %s", *body)
	}
	var parsed struct {
		Input               string   `json:"input"`
		IncludedRegionCodes []string `json:"includedRegionCodes"`
		LanguageCode        string   `json:"languageCode"`
	}
	json.Unmarshal([]byte(*body), &parsed)
	if parsed.Input != input {
		t.Errorf("input round-trip = %q, want %q", parsed.Input, input)
	}
	if len(parsed.IncludedRegionCodes) != 1 || parsed.IncludedRegionCodes[0] != "us" || parsed.LanguageCode != "en" {
		t.Errorf("fields changed: %s", *body)
	}
}

func TestPlaces_NoKey_NoUpstream(t *testing.T) {
	server := newTestServer(t)
	server.config.GooglePlacesAPIKey = ""
	cookie, _ := loginUser(t, server, "5550140108")
	calls, _ := countPlacesUpstream(t)

	rr := doRequest(server.handlePlacesAutocomplete, "GET", placesAutoPath, nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != "[]" {
		t.Errorf("autocomplete without key: %d %q, want 200 []", rr.Code, rr.Body.String())
	}
	rr = doRequest(server.handlePlacesDetail, "GET", "/api/places/detail?place_id=abc", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK || parseJSON(rr)["address"] != "" {
		t.Errorf("detail without key: %d %s, want 200 address empty", rr.Code, rr.Body.String())
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d, want 0", *calls)
	}
}

// Guard: passes before and after the fix.
func TestPlaces_Unauthenticated_401(t *testing.T) {
	server := newTestServer(t)
	server.config.GooglePlacesAPIKey = "places-key"
	calls, _ := countPlacesUpstream(t)

	if rr := doRequest(server.handlePlacesAutocomplete, "GET", placesAutoPath, nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("autocomplete: got %d, want 401", rr.Code)
	}
	if rr := doRequest(server.handlePlacesDetail, "GET", "/api/places/detail?place_id=abc", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("detail: got %d, want 401", rr.Code)
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d, want 0", *calls)
	}
}
