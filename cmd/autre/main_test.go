package main

import (
	"testing"
	"time"
)

// TestResolveWindow_defaultToday verifies that empty --since/--until produce
// the local-day window [00:00 today, 00:00 tomorrow).
func TestResolveWindow_defaultToday(t *testing.T) {
	// A fixed "now" so the test is deterministic regardless of when it runs.
	now := time.Date(2026, 8, 2, 15, 30, 0, 0, time.UTC)

	since, until, err := resolveWindow("", "", now, 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantSince := time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC)
	wantUntil := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if !since.Equal(wantSince) {
		t.Errorf("since = %v, want %v", since, wantSince)
	}
	if !until.Equal(wantUntil) {
		t.Errorf("until = %v, want %v", until, wantUntil)
	}
}

// TestResolveWindow_defaultYesterday verifies dayOffset -1 yields
// [00:00 yesterday, 00:00 today).
func TestResolveWindow_defaultYesterday(t *testing.T) {
	now := time.Date(2026, 8, 2, 15, 30, 0, 0, time.UTC)

	since, until, err := resolveWindow("", "", now, -1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantSince := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	wantUntil := time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC)
	if !since.Equal(wantSince) {
		t.Errorf("since = %v, want %v", since, wantSince)
	}
	if !until.Equal(wantUntil) {
		t.Errorf("until = %v, want %v", until, wantUntil)
	}
}

// TestResolveWindow_explicitFlags verifies that explicit RFC3339 flags are
// parsed in the "now" location and override the default window.
func TestResolveWindow_explicitFlags(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 8, 2, 15, 0, 0, 0, loc)

	since, until, err := resolveWindow(
		"2026-07-01T00:00:00+08:00",
		"2026-08-01T00:00:00+08:00",
		now,
		0,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := time.Date(2026, 7, 1, 0, 0, 0, 0, loc); !since.Equal(want) {
		t.Errorf("since = %v, want %v", since, want)
	}
	if want := time.Date(2026, 8, 1, 0, 0, 0, 0, loc); !until.Equal(want) {
		t.Errorf("until = %v, want %v", until, want)
	}
}

// TestResolveWindow_untilBeforeSince verifies the invariant that until must
// be strictly after since.
func TestResolveWindow_untilBeforeSince(t *testing.T) {
	now := time.Date(2026, 8, 2, 15, 0, 0, 0, time.UTC)
	_, _, err := resolveWindow(
		"2026-08-05T00:00:00+00:00",
		"2026-08-03T00:00:00+00:00", // before since
		now,
		0,
	)
	if err == nil {
		t.Fatal("expected error for until <= since, got nil")
	}
}

// TestResolveWindow_untilEqualsSince verifies the boundary: until == since
// is also rejected (the window must be non-empty).
func TestResolveWindow_untilEqualsSince(t *testing.T) {
	now := time.Date(2026, 8, 2, 15, 0, 0, 0, time.UTC)
	_, _, err := resolveWindow(
		"2026-08-05T00:00:00+00:00",
		"2026-08-05T00:00:00+00:00", // equal to since
		now,
		0,
	)
	if err == nil {
		t.Fatal("expected error for until == since, got nil")
	}
}

// TestResolveWindow_badSinceFormat verifies that a malformed --since value
// produces a clear error wrapping the flag name.
func TestResolveWindow_badSinceFormat(t *testing.T) {
	now := time.Date(2026, 8, 2, 15, 0, 0, 0, time.UTC)
	_, _, err := resolveWindow("not-a-date", "", now, 0)
	if err == nil {
		t.Fatal("expected error for malformed --since, got nil")
	}
}
