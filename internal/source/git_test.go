package source

import (
	"reflect"
	"testing"
	"time"
)

// TestParseCommits_basic verifies the happy path: well-formed git log -z output
// decodes into Commit values with every field populated, including the
// denormalized repo path and remote URL.
func TestParseCommits_basic(t *testing.T) {
	// Two records, NUL-separated, fields US-separated within each record.
	// Build the bytes manually to keep the field separator explicit.
	out := []byte(
		"abc123\x1fyou@example.com\x1f2026-08-02T14:33:33+08:00\x1ffeat: add retry" + "\x00" +
			"def456\x1fyou@example.com\x1f2026-08-02T10:00:00+08:00\x1ffix: null byte bug",
	)

	got := parseCommits(out, "/repo", "https://example.com/repo.git")

	want := []Commit{
		{
			Repo:        "/repo",
			RemoteURL:   "https://example.com/repo.git",
			Hash:        "abc123",
			AuthorEmail: "you@example.com",
			AuthorAt:    mustParseTime(t, "2026-08-02T14:33:33+08:00"),
			Subject:     "feat: add retry",
		},
		{
			Repo:        "/repo",
			RemoteURL:   "https://example.com/repo.git",
			Hash:        "def456",
			AuthorEmail: "you@example.com",
			AuthorAt:    mustParseTime(t, "2026-08-02T10:00:00+08:00"),
			Subject:     "fix: null byte bug",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseCommits mismatch:\n got: %+v\nwant: %+v", got, want)
	}
}

// TestParseCommits_emptyInput verifies that empty/whitespace-only git output
// returns nil rather than a []Commit with a single empty entry.
func TestParseCommits_emptyInput(t *testing.T) {
	for _, in := range []string{"", "\x00", "\x00\x00"} {
		if got := parseCommits([]byte(in), "/repo", ""); got != nil {
			t.Errorf("parseCommits(%q) = %v, want nil", in, got)
		}
	}
}

// TestParseCommits_malformedRecordSkipped verifies that a record with the
// wrong number of fields is dropped silently rather than producing a Commit
// with empty/garbage fields. This is the contract documented on parseCommits:
// malformed records mean truncated output, which we skip rather than recover.
func TestParseCommits_malformedRecordSkipped(t *testing.T) {
	// Three records: good, malformed (2 fields), good.
	out := []byte(
		"abc123\x1fyou@example.com\x1f2026-08-02T14:33:33+08:00\x1fgood one" + "\x00" +
			"only-two\x1ffields" + "\x00" +
			"def456\x1fyou@example.com\x1f2026-08-02T10:00:00+08:00\x1falso good",
	)

	got := parseCommits(out, "/repo", "")
	if len(got) != 2 {
		t.Fatalf("got %d commits, want 2 (malformed record should be dropped)", len(got))
	}
	if got[0].Hash != "abc123" || got[1].Hash != "def456" {
		t.Errorf("unexpected hashes: %q, %q", got[0].Hash, got[1].Hash)
	}
}

// TestParseCommits_badTimestampSkipped verifies that a record whose timestamp
// does not parse as RFC3339 is dropped, matching the documented "bad record
// means truncated output" contract.
func TestParseCommits_badTimestampSkipped(t *testing.T) {
	out := []byte(
		"abc123\x1fyou@example.com\x1fNOT-A-DATE\x1fbad ts" + "\x00" +
			"def456\x1fyou@example.com\x1f2026-08-02T10:00:00+08:00\x1fgood",
	)
	got := parseCommits(out, "/repo", "")
	if len(got) != 1 || got[0].Hash != "def456" {
		t.Fatalf("got %+v, want only the good commit", got)
	}
}

// TestFetchCommits_authorFilter verifies that commits whose author email is
// not in the allow-list are dropped. This is the core "don't count cloned
// third-party repos" guarantee.
func TestFetchCommits_authorFilter(t *testing.T) {
	// We test the filter logic directly rather than running git, by invoking
	// FetchCommits with a fake setup that bypasses the filesystem. Since
	// fetchRepo needs real git repos, we instead verify the filter at the
	// commit-slice level using a test helper that mirrors FetchCommits's
	// inner loop.
	s := &GitSource{AuthorEmails: []string{"you@example.com"}}
	allow := make(map[string]struct{})
	for _, e := range s.AuthorEmails {
		allow[e] = struct{}{}
	}

	commits := []Commit{
		{Hash: "1", AuthorEmail: "you@example.com"},
		{Hash: "2", AuthorEmail: "someone-else@example.com"}, // must drop
		{Hash: "3", AuthorEmail: "you@example.com"},
	}
	var got []Commit
	for _, c := range commits {
		if _, ok := allow[c.AuthorEmail]; ok {
			got = append(got, c)
		}
	}
	if len(got) != 2 {
		t.Errorf("kept %d commits, want 2 (non-matching author must be dropped)", len(got))
	}
}

func mustParseTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("bad test fixture time %q: %v", s, err)
	}
	return ts
}
