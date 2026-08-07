package source

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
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

// TestFetchRepo_emptyWindowSkipsRemoteLookup locks the empty-window short-circuit:
// when parseCommits returns nothing, fetchRepo must not call repoRemoteURL.
// Dropping only that guard would still leave the RemoteURL happy path green.
func TestFetchRepo_emptyWindowSkipsRemoteLookup(t *testing.T) {
	repo := setupTempRepo(t)
	countRemote := installGitRemoteProbe(t)

	// Far-past window: setupTempRepo's init commit is "now", so this is empty.
	since := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)

	got, err := fetchRepo(context.Background(), repo, since, until)
	if err != nil {
		t.Fatalf("fetchRepo: %v", err)
	}
	if got != nil {
		t.Fatalf("got %d commits, want nil for empty window", len(got))
	}
	if n := countRemote(); n != 0 {
		t.Errorf("empty window triggered %d git-remote invocation(s); fetchRepo must skip repoRemoteURL", n)
	}

	// Control: a non-empty window must look up the remote (proves the probe works).
	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	got, err = fetchRepo(context.Background(), repo, day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("fetchRepo control: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("control window returned no commits; cannot validate remote probe")
	}
	if n := countRemote(); n == 0 {
		t.Fatal("control window did not invoke git remote; probe is broken")
	}
}

// TestFetchRepo_noRemoteLeavesRemoteURLEmpty verifies purely local repos leave
// RemoteURL empty when the window is non-empty. The happy-path remote test
// always adds origin, so this edge was uncovered.
func TestFetchRepo_noRemoteLeavesRemoteURLEmpty(t *testing.T) {
	repo := setupTempRepo(t)

	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	got, err := fetchRepo(context.Background(), repo, day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("fetchRepo: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("got no commits, want at least the init commit")
	}
	for i, c := range got {
		if c.RemoteURL != "" {
			t.Errorf("commit[%d].RemoteURL = %q, want \"\" for repo with no remotes", i, c.RemoteURL)
		}
	}
}

// TestRepoRemoteURL_noRemote verifies repoRemoteURL returns "" when the repo
// has no remotes configured.
func TestRepoRemoteURL_noRemote(t *testing.T) {
	repo := setupTempRepo(t)
	if got := repoRemoteURL(context.Background(), repo); got != "" {
		t.Errorf("repoRemoteURL = %q, want \"\"", got)
	}
}

// TestRepoRemoteURL_prefersOrigin verifies that when multiple remotes exist,
// origin wins even if it was not listed first.
func TestRepoRemoteURL_prefersOrigin(t *testing.T) {
	repo := setupTempRepo(t)
	const otherURL = "https://example.com/aaa.git"
	const originURL = "https://example.com/origin.git"
	// "aaa" sorts before "origin" in `git remote` output, so without the
	// origin preference the other URL would win.
	mustRun(t, "git", "-C", repo, "remote", "add", "aaa", otherURL)
	mustRun(t, "git", "-C", repo, "remote", "add", "origin", originURL)

	if got := repoRemoteURL(context.Background(), repo); got != originURL {
		t.Errorf("repoRemoteURL = %q, want origin %q", got, originURL)
	}
}

// TestRepoRemoteURL_firstRemoteWhenNoOrigin verifies the fallback when origin
// is absent: the first name from `git remote` is used.
func TestRepoRemoteURL_firstRemoteWhenNoOrigin(t *testing.T) {
	repo := setupTempRepo(t)
	const firstURL = "https://example.com/aaa.git"
	const otherURL = "https://example.com/zzz.git"
	// Names chosen so `git remote` lists aaa before zzz (lexicographic).
	mustRun(t, "git", "-C", repo, "remote", "add", "zzz", otherURL)
	mustRun(t, "git", "-C", repo, "remote", "add", "aaa", firstURL)

	if got := repoRemoteURL(context.Background(), repo); got != firstURL {
		t.Errorf("repoRemoteURL = %q, want first remote %q", got, firstURL)
	}
}

// installGitRemoteProbe puts a git shim first on PATH that logs each invocation
// whose argv contains "remote", then delegates to the real git. Returns a
// function that reports how many such invocations have been recorded so far.
func installGitRemoteProbe(t *testing.T) func() int {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not on PATH: %v", err)
	}
	realGit, err = filepath.Abs(realGit)
	if err != nil {
		t.Fatalf("abs git path: %v", err)
	}

	dir := t.TempDir()
	probe := filepath.Join(dir, "remote-calls.log")
	shimSrc := filepath.Join(dir, "main.go")
	shimSrcContent := fmt.Sprintf(`package main

import (
	"os"
	"os/exec"
)

func main() {
	for _, a := range os.Args[1:] {
		if a == "remote" {
			f, err := os.OpenFile(%q, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err == nil {
				_, _ = f.WriteString("remote\n")
				_ = f.Close()
			}
			break
		}
	}
	cmd := exec.Command(%q, os.Args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		os.Exit(1)
	}
}
`, probe, realGit)
	if err := os.WriteFile(shimSrc, []byte(shimSrcContent), 0o644); err != nil {
		t.Fatalf("write git shim source: %v", err)
	}

	shimBin := filepath.Join(dir, "git")
	if runtime.GOOS == "windows" {
		shimBin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", shimBin, shimSrc).CombinedOutput(); err != nil {
		t.Fatalf("build git shim: %v\n%s", err, out)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return func() int {
		b, err := os.ReadFile(probe)
		if err != nil {
			if os.IsNotExist(err) {
				return 0
			}
			t.Fatalf("read remote probe: %v", err)
		}
		n := 0
		for _, line := range strings.Split(string(b), "\n") {
			if line == "remote" {
				n++
			}
		}
		return n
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
