// Package source gathers raw activity events from local sources.
//
// The primary object on this line is the repository: every event is bound to
// a repository path. The git source reads commits from a fixed list of local
// repos and attaches the repo's remote URL so downstream layers can hand it
// off to an agent without making further git calls.
package source

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Commit is a single git commit seen as an activity event.
//
// Only the fields needed by the digest layer are surfaced. Repo and RemoteURL
// are denormalized onto every commit for convenience — every commit from the
// same repo shares them — so the digest can group by Repo without a second
// lookup. The adapter pulls more from git log (notably %ae for filtering) but
// does not expose it.
type Commit struct {
	// Repo is the absolute path of the repository the commit belongs to.
	Repo string `json:"repo"`
	// RemoteURL is the primary fetch URL of the repo, or empty for purely
	// local repos. Denormalized here so the digest layer is a pure aggregate
	// with no IO. An agent uses this as the target for gh/glab drill-down.
	RemoteURL string `json:"remote_url,omitempty"`
	// Hash is the full commit hash.
	Hash string `json:"hash"`
	// AuthorEmail identifies who wrote the commit; used for filtering.
	AuthorEmail string `json:"-"`
	// AuthorAt is when the work happened (author date, NOT commit date).
	// Author date reflects when the work was done, not when it was committed
	// or pushed — that is the signal reflection cares about.
	AuthorAt time.Time `json:"author_at"`
	// Subject is the first line of the commit message.
	Subject string `json:"subject"`
}

// GitSource reads commits from a fixed list of local repositories, keeping
// only commits whose author email is in the allow-list.
type GitSource struct {
	// Repos is the absolute path of each repo to scan.
	Repos []string
	// AuthorEmails is the allow-list; a commit is kept iff its author email
	// matches one entry here.
	AuthorEmails []string
}

// NewGitSource constructs a GitSource from raw config values. Paths are made
// absolute so downstream output is stable regardless of autre's cwd.
func NewGitSource(repos, authorEmails []string) *GitSource {
	abs := make([]string, 0, len(repos))
	for _, r := range repos {
		if a, err := filepath.Abs(r); err == nil {
			abs = append(abs, a)
		} else {
			abs = append(abs, r) // fall back to the raw path; the scan will fail loudly
		}
	}
	return &GitSource{Repos: abs, AuthorEmails: authorEmails}
}

// FetchCommits returns commits authored by the configured user across all
// repos, with author time in [since, until). A commit is included iff:
//   - its repo is a valid git repository,
//   - its author email is in AuthorEmails, and
//   - its author time is in [since, until).
//
// since is inclusive, until is exclusive — so "today" = [00:00 today,
// 00:00 tomorrow). A zero until means "no upper bound".
//
// Errors from individual repos are returned in the per-repo map rather than
// aborting the whole fetch: one missing repo should not hide the rest.
// Commits from other authors are dropped silently — they are cloned
// third-party work, not the user's activity.
func (s *GitSource) FetchCommits(ctx context.Context, since, until time.Time) ([]Commit, map[string]error, error) {
	allow := make(map[string]struct{}, len(s.AuthorEmails))
	for _, e := range s.AuthorEmails {
		allow[e] = struct{}{}
	}

	var all []Commit
	perRepoErrs := make(map[string]error)

	for _, repo := range s.Repos {
		commits, err := s.fetchRepo(ctx, repo, since, until)
		if err != nil {
			perRepoErrs[repo] = err
			continue
		}
		for _, c := range commits {
			if _, ok := allow[c.AuthorEmail]; ok {
				all = append(all, c)
			}
		}
	}
	return all, perRepoErrs, nil
}

// fetchRepo runs git log once for one repo and parses the result.
//
// git log is invoked with a custom --format that emits one record per commit
// using a unit separator (\x1f) between fields, and `-z` to separate records
// with NUL. We pass -z rather than embedding %x00 in the format because a
// literal NUL cannot travel through Windows CreateProcess argv; -z makes git
// itself write the NUL into stdout, which is safe on every platform.
func (s *GitSource) fetchRepo(ctx context.Context, repo string, since, until time.Time) ([]Commit, error) {
	if err := ensureRepo(repo); err != nil {
		return nil, err
	}

	// Field order matches the parseCommits indices below:
	//   %H   full commit hash
	//   %ae  author email (raw, mailmap disabled)
	//   %aI  author date, strict ISO 8601 (e.g. 2026-08-02T14:33:33+08:00)
	//   %s   subject (first line of the commit message)
	const format = "%H\x1f%ae\x1f%aI\x1f%s"

	args := []string{
		"-c", "log.mailmap=false", // do not resolve identities via .mailmap; config email must match raw
		"log",
		"--all",       // every branch, including remote-tracking and local-only
		"--no-merges", // merge commits carry no authored work
		"-z",          // NUL-separated records, written by git into stdout
		"--format=" + format,
	}
	if !since.IsZero() {
		args = append(args, "--since="+gitDate(since))
	}
	if !until.IsZero() {
		args = append(args, "--until="+gitDate(until))
	}

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("git log in %s: %s", repo, strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("git log in %s: %w", repo, err)
	}

	// remoteURL is a property of the repo, not of the commit stream — fetch
	// it once here and denormalize onto every parsed commit.
	remoteURL := repoRemoteURL(ctx, repo)
	return parseCommits(out, repo, remoteURL), nil
}

// ensureRepo verifies that path is inside a git work tree.
func ensureRepo(path string) error {
	cmd := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	cmd.Dir = path
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("not a git repository: %s", path)
	}
	return nil
}

// repoRemoteURL returns the repo's primary fetch URL, or "" if it has none.
//
// "Primary" = the first URL from `git remote -v`, preferring origin if present.
// For purely local repos the result is empty, which signals to the agent that
// gh/glab drill-down is not possible for this repo.
func repoRemoteURL(ctx context.Context, repo string) string {
	listCmd := exec.CommandContext(ctx, "git", "-C", repo, "remote")
	out, err := listCmd.Output()
	if err != nil {
		return ""
	}
	remotes := strings.Fields(strings.TrimSpace(string(out)))
	if len(remotes) == 0 {
		return ""
	}
	primary := remotes[0]
	for _, r := range remotes {
		if r == "origin" {
			primary = r
			break
		}
	}
	urlCmd := exec.CommandContext(ctx, "git", "-C", repo, "remote", "get-url", primary)
	urlOut, err := urlCmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(urlOut))
}

// gitDate formats t the way git --since/--until expect: "YYYY-MM-DD HH:MM:SS"
// in the time's own location. Git parses this against the repo's timezone,
// which for local clones matches the machine.
func gitDate(t time.Time) string {
	return t.Format("2006-01-02 15:04:05")
}

// parseCommits decodes the output of fetchRepo into Commit values.
//
// Records are split on NUL (-z), fields on the unit separator (\x1f).
// Malformed records are skipped — git's own format is the contract, so a bad
// record means truncated output rather than something we can recover.
func parseCommits(out []byte, repo, remoteURL string) []Commit {
	text := strings.TrimRight(string(out), "\x00")
	if text == "" {
		return nil
	}
	records := strings.Split(text, "\x00")
	commits := make([]Commit, 0, len(records))
	for _, rec := range records {
		fields := strings.Split(rec, "\x1f")
		if len(fields) != 4 {
			continue
		}
		ts, err := time.Parse(time.RFC3339, fields[2])
		if err != nil {
			continue
		}
		commits = append(commits, Commit{
			Repo:        repo,
			RemoteURL:   remoteURL,
			Hash:        fields[0],
			AuthorEmail: fields[1],
			AuthorAt:    ts,
			Subject:     fields[3],
		})
	}
	return commits
}
