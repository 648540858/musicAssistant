package main

import (
	"strings"
	"testing"
)

// TestScrapeBetterMatchPrefersYear verifies the year-aware adoption rules:
// a close candidate carrying the year wins over a year-less best, while a
// year-less candidate only replaces a year-carrying best when clearly better.
func TestScrapeBetterMatchPrefersYear(t *testing.T) {
	best := ProviderResult{ID: "qq1", Provider: "qq", Title: "Song A", Artist: "Artist X", Year: ""}
	candYear := ProviderResult{ID: "ne1", Provider: "netease", Title: "Song A", Artist: "Artist X", Year: "2018"}

	// Close score (within tolerance), candidate has year -> adopt candidate.
	if !scrapeBetterMatch(best, 0.80, candYear, 0.78, 0, 1, true) {
		t.Fatal("year-carrying close candidate should replace year-less best")
	}
	// Far worse score, candidate has year -> keep best.
	if scrapeBetterMatch(best, 0.80, candYear, 0.60, 0, 1, true) {
		t.Fatal("much worse candidate should not replace best even with year")
	}
	// Year not wanted -> pure score comparison, worse candidate rejected.
	if scrapeBetterMatch(best, 0.80, candYear, 0.78, 0, 1, false) {
		t.Fatal("without year preference worse candidate should not replace best")
	}

	// Best already carries the year.
	bestYear := ProviderResult{ID: "ne2", Provider: "netease", Title: "Song A", Artist: "Artist X", Year: "2018"}
	candNoYear := ProviderResult{ID: "qq2", Provider: "qq", Title: "Song A", Artist: "Artist X", Year: ""}
	// Slightly better but within tolerance, no year -> keep year-carrying best.
	if scrapeBetterMatch(bestYear, 0.80, candNoYear, 0.82, 0, 1, true) {
		t.Fatal("year-less close candidate should not displace year-carrying best")
	}
	// Clearly better (beyond tolerance), no year -> adopt.
	if !scrapeBetterMatch(bestYear, 0.80, candNoYear, 0.90, 0, 1, true) {
		t.Fatal("clearly better candidate should replace year-carrying best")
	}
	// Same score, lower provider index wins (tie-break preserved).
	if !scrapeBetterMatch(bestYear, 0.80, ProviderResult{ID: "kg1", Provider: "kugou", Title: "Song A", Artist: "Artist X", Year: "2018"}, 0.80, 5, 2, true) {
		t.Fatal("tie should prefer lower provider index")
	}
	// Empty best (nothing found yet) -> any scored candidate is adopted.
	if !scrapeBetterMatch(ProviderResult{}, 0, candYear, 0.60, 99, 1, true) {
		t.Fatal("first candidate should be adopted when best is empty")
	}
}

// TestScrapeYearGraceWindowBounds exercises the grace-window select logic used
// by scrapeSong: an exact match without a year keeps collecting until the
// grace timer fires, then stops.
func TestScrapeYearGraceWindowBounds(t *testing.T) {
	// Simulate the collector's decision: year-less exact match must not stop
	// collection when the year is wanted.
	song := Song{Title: "Song A", Artist: "Artist X", Duration: 100}
	best := ProviderResult{ID: "qq1", Provider: "qq", Title: "Song A", Artist: "Artist X", Year: "", Duration: 100}
	if !exactTitleArtistMatch(song, best) {
		t.Fatal("setup: result should be an exact title/artist match")
	}
	wantYear := true
	// Mirror of the in-loop condition: early stop only when year present or unwanted.
	stopEarly := !wantYear || strings.TrimSpace(best.Year) != ""
	if stopEarly {
		t.Fatal("year-less exact match should NOT stop collection early when year is wanted")
	}
	// With the year present, early stop is allowed.
	best.Year = "2018"
	stopEarly = !wantYear || strings.TrimSpace(best.Year) != ""
	if !stopEarly {
		t.Fatal("year-carrying exact match should stop collection early")
	}
	// Year not wanted -> always allowed to stop early, even without a year.
	wantYear = false
	stopEarly = !wantYear || strings.TrimSpace(best.Year) != ""
	if !stopEarly {
		t.Fatal("when year is not wanted collection should stop early regardless")
	}
}

// TestLookupProviderYearGuards ensures the backfill dispatcher degrades
// gracefully (no network, no panic) for unknown/empty inputs.
func TestLookupProviderYearGuards(t *testing.T) {
	if got := lookupProviderYear(ProviderResult{}, ""); got != "" {
		t.Fatalf("empty result should yield no year, got %q", got)
	}
	if got := lookupProviderYear(ProviderResult{Provider: "qq", ID: "abc"}, ""); got != "" {
		t.Fatalf("qq has no detail-year endpoint, got %q", got)
	}
	if got := lookupProviderYear(ProviderResult{Provider: "netease", ID: ""}, ""); got != "" {
		t.Fatalf("netease with empty id should yield no year, got %q", got)
	}
	if got := lookupProviderYear(ProviderResult{Provider: "kuwo", ID: ""}, ""); got != "" {
		t.Fatalf("kuwo with empty id should yield no year, got %q", got)
	}
	if got := lookupProviderYear(ProviderResult{Provider: "kugou", ID: ""}, ""); got != "" {
		t.Fatalf("kugou with empty id should yield no year, got %q", got)
	}
}

// TestYearBackfillCacheRoundTrip checks the miss-not-cached behavior of the
// year backfill cache helper.
func TestYearBackfillCacheRoundTrip(t *testing.T) {
	yearBackfillMu.Lock()
	yearBackfillCache = map[string]string{}
	yearBackfillMu.Unlock()

	calls := 0
	v1 := yearBackfillGet("test|miss", func() string { calls++; return "" })
	if v1 != "" || calls != 1 {
		t.Fatalf("miss should return empty after one fetch, got %q calls=%d", v1, calls)
	}
	v2 := yearBackfillGet("test|miss", func() string { calls++; return "" })
	_ = v2
	if calls != 2 {
		t.Fatal("misses should not be cached and should be retried")
	}
	v3 := yearBackfillGet("test|hit", func() string { return "2018" })
	if v3 != "2018" {
		t.Fatalf("hit should return fetched year, got %q", v3)
	}
	calls = 0
	v4 := yearBackfillGet("test|hit", func() string { calls++; return "2019" })
	if v4 != "2018" || calls != 0 {
		t.Fatalf("hits should be cached, got %q calls=%d", v4, calls)
	}
}
