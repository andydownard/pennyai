package main

// The parse cache holds at most parseCacheMaxEntries entries. At the cap a new
// entry replaces the oldest one, so memory stays bounded however many
// different short inputs arrive.

import (
	"fmt"
	"sync"
	"testing"
)

func parseCacheLen(s *Server) int {
	n := 0
	s.parseCache.Range(func(_, _ any) bool { n++; return true })
	return n
}

func lowerParseCacheCap(t *testing.T, n int) {
	t.Helper()
	old := parseCacheMaxEntries
	parseCacheMaxEntries = n
	t.Cleanup(func() { parseCacheMaxEntries = old })
}

func TestParseCache_EvictsOldestAtCap(t *testing.T) {
	server := newTestServer(t)
	lowerParseCacheCap(t, 3)
	calls := 0
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		calls++
		return []ParsedItem{{Name: text}}, nil
	}
	for _, text := range []string{"milk", "eggs", "bread", "butter"} {
		if _, err := server.cachedParseItems("test-key", text, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := parseCacheLen(server); n != 3 {
		t.Fatalf("cache holds %d entries, want the cap of 3", n)
	}
	if _, ok := server.parseCache.Load("milk"); ok {
		t.Error("the oldest entry (milk) survived at the cap")
	}
	for _, key := range []string{"eggs", "bread", "butter"} {
		if _, ok := server.parseCache.Load(key); !ok {
			t.Errorf("%s was evicted; only the oldest entry should go", key)
		}
	}

	// A hit neither calls the model nor evicts anything.
	calls = 0
	if items, err := server.cachedParseItems("test-key", "eggs", nil); err != nil || len(items) != 1 || items[0].Name != "eggs" {
		t.Fatalf("cache hit: %v %v", items, err)
	}
	if calls != 0 || parseCacheLen(server) != 3 {
		t.Errorf("cache hit: %d model calls and %d entries, want 0 and 3", calls, parseCacheLen(server))
	}
}

// Parallel misses for different inputs never push the cache past the cap.
func TestParseCache_CapHoldsUnderConcurrentMisses(t *testing.T) {
	server := newTestServer(t)
	lowerParseCacheCap(t, 10)
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		return []ParsedItem{{Name: text}}, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			server.cachedParseItems("test-key", fmt.Sprintf("item %d", i), nil)
		}(i)
	}
	wg.Wait()
	if n := parseCacheLen(server); n != 10 {
		t.Fatalf("cache holds %d entries after 64 parallel misses, want the cap of 10", n)
	}
}
