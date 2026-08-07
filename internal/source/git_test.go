package source

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/WSQS/autre/internal/config"
)

// TestParseCommits_basic verifies the happy path: well-formed git log -z output
// decodes into Commit values with hash/email/time/subject only (no Repo).
func TestParseCommits_basic(t *testing.T) {
	// Two records, NUL-separated, fields US-separated within each record.
	// Build the bytes manually to keep the field separator explicit.
	out := []byte(
		"abc123\x1fyou@example.com\x1f2026-08-02T14:33:33+08:00\x1ffeat: add retry" + "\x00" +
			"def456\x1fyou@example.com\x1f2026-08-02T10:00:00+08:00\x1ffix: null byte bug",
	)

	got := parseCommits(out)

	want := []Commit{
		{
			Hash:        "abc123",
			AuthorEmail: "you@example.com",
			AuthorAt:    mustParseTime(t, "2026-08-02T14:33:33+08:00"),
			Subject:     "feat: add retry",
		},
		{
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
		if got := parseCommits([]byte(in)); got != nil {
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

	got := parseCommits(out)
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
	got := parseCommits(out)
	if len(got) != 1 || got[0].Hash != "def456" {
		t.Fatalf("got %+v, want only the good commit", got)
	}
}

// TestFetchGitCommits_authorFilter verifies the author-email filter end to end
// using a real (temporary) git repository. This is the core "don't count
// cloned third-party repos" guarantee.
func TestFetchGitCommits_authorFilter(t *testing.T) {
	repo := setupTempRepo(t)
	// Two commits in the temp repo: one by "you", one by "someone-else".
	// Both land in the same day window so both are fetched; only "you" survives
	// the filter.
	now := time.Now()
	writeCommit(t, repo, "you@example.com", "feat: mine")
	writeCommit(t, repo, "someone-else@example.com", "feat: theirs")

	cfg := config.GitConfig{
		Repos:        []string{repo},
		AuthorEmails: []string{"you@example.com"},
	}
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	until := since.AddDate(0, 0, 1)

	got, _, err := FetchGitCommits(context.Background(), cfg, since, until)
	if err != nil {
		t.Fatalf("FetchGitCommits: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d commits, want 1 (non-matching author must be dropped)", len(got))
	}
	if got[0].AuthorEmail != "you@example.com" {
		t.Errorf("kept commit by %q, want you@example.com", got[0].AuthorEmail)
	}
	if got[0].Repo != repo {
		t.Errorf("Repo = %q, want %q (fetchRepo must attach it)", got[0].Repo, repo)
	}
}

// TestFetchGitCommits_attachesRepo verifies that fetchRepo stamps Repo on
// returned commits to the config path when the window is non-empty.
// Without this, dropping commits[i].Repo = repo would still leave author-filter
// tests green while emptying local_path in autre today digests (digest groups
// on c.Repo).
func TestFetchGitCommits_attachesRepo(t *testing.T) {
	repo := setupTempRepo(t)

	now := time.Now()
	writeCommit(t, repo, "you@example.com", "feat: stamp repo")

	cfg := config.GitConfig{
		Repos:        []string{repo},
		AuthorEmails: []string{"you@example.com"},
	}
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	until := since.AddDate(0, 0, 1)

	got, _, err := FetchGitCommits(context.Background(), cfg, since, until)
	if err != nil {
		t.Fatalf("FetchGitCommits: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d commits, want 1", len(got))
	}
	if got[0].Repo != repo {
		t.Errorf("Repo = %q, want %q (fetchRepo must attach it)", got[0].Repo, repo)
	}
}

// TestFetchGitCommits_attachesRemoteURL verifies that fetchRepo stamps RemoteURL
// on commits when the repo has a remote and at least one commit in the window.
// Without this, dropping the repoRemoteURL loop would still leave author-filter
// tests green while emptying remote_url in autre today digests.
func TestFetchGitCommits_attachesRemoteURL(t *testing.T) {
	repo := setupTempRepo(t)
	const remoteURL = "https://example.com/owner/repo.git"
	mustRun(t, "git", "-C", repo, "remote", "add", "origin", remoteURL)

	now := time.Now()
	writeCommit(t, repo, "you@example.com", "feat: with remote")

	cfg := config.GitConfig{
		Repos:        []string{repo},
		AuthorEmails: []string{"you@example.com"},
	}
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	until := since.AddDate(0, 0, 1)

	got, _, err := FetchGitCommits(context.Background(), cfg, since, until)
	if err != nil {
		t.Fatalf("FetchGitCommits: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d commits, want 1", len(got))
	}
	if got[0].RemoteURL != remoteURL {
		t.Errorf("RemoteURL = %q, want %q (fetchRepo must attach it)", got[0].RemoteURL, remoteURL)
	}
}

// setupTempRepo creates a fresh git repo in a temp dir and returns its path.
// It is configured with a benign identity so commits can be authored with
// arbitrary emails via writeCommit.
func setupTempRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustRun(t, "git", "-C", dir, "init", "-q")
	mustRun(t, "git", "-C", dir, "config", "user.name", "test")
	mustRun(t, "git", "-C", dir, "config", "user.email", "test@test.test")
	mustRun(t, "git", "-C", dir, "config", "commit.gpgsign", "false")
	// Create a file so the first commit has something to stage.
	mustWriteFile(t, dir, "README", "initial\n")
	mustRun(t, "git", "-C", dir, "add", "README")
	mustRun(t, "git", "-C", dir, "commit", "-q", "-m", "init")
	return dir
}

// writeCommit appends a line to repo's only file and commits it as `email`.
func writeCommit(t *testing.T, repo, email, subject string) {
	t.Helper()
	mustRun(t, "git", "-C", repo, "config", "user.email", email)
	mustAppendFile(t, repo, "README", subject+"\n")
	mustRun(t, "git", "-C", repo, "add", "README")
	mustRun(t, "git", "-C", repo, "commit", "-q", "-m", subject)
}

func mustRun(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

func mustWriteFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func mustAppendFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("append %s: %v", path, err)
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
