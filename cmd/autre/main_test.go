package main

import (
	"testing"
	"time"
)

// TestDayWindow_today verifies dayOffset 0 yields [00:00 today, 00:00 tomorrow).
func TestDayWindow_today(t *testing.T) {
	now := time.Date(2026, 8, 2, 15, 30, 0, 0, time.UTC)

	since, until := dayWindow(now, 0)

	wantSince := time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC)
	wantUntil := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if !since.Equal(wantSince) {
		t.Errorf("since = %v, want %v", since, wantSince)
	}
	if !until.Equal(wantUntil) {
		t.Errorf("until = %v, want %v", until, wantUntil)
	}
}

// TestDayWindow_yesterday verifies dayOffset -1 yields
// [00:00 yesterday, 00:00 today).
func TestDayWindow_yesterday(t *testing.T) {
	now := time.Date(2026, 8, 2, 15, 30, 0, 0, time.UTC)

	since, until := dayWindow(now, -1)

	wantSince := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	wantUntil := time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC)
	if !since.Equal(wantSince) {
		t.Errorf("since = %v, want %v", since, wantSince)
	}
	if !until.Equal(wantUntil) {
		t.Errorf("until = %v, want %v", until, wantUntil)
	}
}
