// Package digest turns a flat list of source events into the structured
// per-repo summary that autre emits.
//
// The digest's primary object is the repository: it groups events by repo and
// emits one entry per repo that saw activity in the time window. This matches
// the "default view = repo granularity" decision — finer detail is left to the
// agent to fetch on demand via Read/Bash/gh, using the (name, local_path,
// remote_url) handoff fields.
package digest

import (
	"context"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/WSQS/autre/internal/source"
)

// RepoActivity aggregates one repo's activity within the query window.
type RepoActivity struct {
	// Name is the repository directory's basename. Stable across machines and
	// easy for a human to scan in digest output.
	Name string `json:"name"`
	// LocalPath is the absolute path to the repository root on this machine.
	// An agent uses this as the target for Read/Bash/git drill-down.
	LocalPath string `json:"local_path"`
	// RemoteURL is the first fetch URL of the repo's default remote, or empty
	// for purely local repos. An agent uses this as the target for gh/glab
	// drill-down. Worktrees are deliberately not listed here — the agent can
	// discover them via `git -C <local_path> worktree list`.
	RemoteURL string `json:"remote_url,omitempty"`
	// CommitCount is the number of commits from the configured user in the window.
	CommitCount int `json:"commit_count"`
	// LastCommitAt is the author time of the most recent commit in the window,
	// or zero if there were none.
	LastCommitAt time.Time `json:"last_commit_at"`
	// SampleSubjects are up to MaxSampleSubjects recent commit subjects, newest
	// first, to give the agent just enough context to decide whether to drill
	// down. Not exhaustive — full detail comes from drilling into the repo.
	SampleSubjects []string `json:"sample_subjects,omitempty"`
}

// MaxSampleSubjects caps how many commit subjects are inlined per repo.
const MaxSampleSubjects = 5

// Report is the top-level digest shape emitted by `autre today` and friends.
type Report struct {
	// Date is the local calendar date the report covers (for `today`, the day
	// that is in progress).
	Date string `json:"date"`
	// Since / Until echo the query window in RFC3339, local time. Until is
	// exclusive.
	Since string `json:"since"`
	Until string `json:"until"`
	// Complete is false while the window has not ended (e.g. "today" before
	// midnight). Once Until is in the past, Complete is true.
	Complete bool `json:"is_complete"`
	// Source is a short tag identifying the source(s) that fed this report.
	Source string `json:"source"`
	// Repos lists repos with activity in the window, sorted by most recent
	// activity first. Repos with zero activity are omitted.
	Repos []RepoActivity `json:"repos"`
}

// Build aggregates commits into a Report.
//
// perRepoErrs (errors from individual repos during fetch) are not surfaced in
// the report body — they are returned to the caller for logging. The report
// reflects what could be read; one broken repo should not fail the whole call.
func Build(ctx context.Context, commits []source.Commit, since, until time.Time, perRepoErrs map[string]error) (*Report, error) {
	byRepo := make(map[string][]source.Commit)
	for _, c := range commits {
		byRepo[c.Repo] = append(byRepo[c.Repo], c)
	}

	repos := make([]RepoActivity, 0, len(byRepo))
	for repoPath, repoCommits := range byRepo {
		// Newest first by author time.
		sort.Slice(repoCommits, func(i, j int) bool {
			return repoCommits[i].AuthorAt.After(repoCommits[j].AuthorAt)
		})
		ra := RepoActivity{
			Name:         filepath.Base(repoPath),
			LocalPath:    repoPath,
			CommitCount:  len(repoCommits),
			LastCommitAt: repoCommits[0].AuthorAt,
		}
		for i := 0; i < len(repoCommits) && i < MaxSampleSubjects; i++ {
			ra.SampleSubjects = append(ra.SampleSubjects, repoCommits[i].Subject)
		}
		// remote_url is fetched once per repo here rather than in the source
		// adapter because it is a property of "the repo as a handoff target"
		// (a digest concern) rather than of the commit stream itself.
		ra.RemoteURL = repoRemoteURL(ctx, repoPath)
		repos = append(repos, ra)
	}

	// Most recently active repo first.
	sort.Slice(repos, func(i, j int) bool {
		return repos[i].LastCommitAt.After(repos[j].LastCommitAt)
	})

	now := time.Now()
	complete := !until.IsZero() && now.After(until)

	return &Report{
		Date:     since.Format("2006-01-02"),
		Since:    since.Format(time.RFC3339),
		Until:    until.Format(time.RFC3339),
		Complete: complete,
		Source:   "git",
		Repos:    repos,
	}, nil
}

// repoRemoteURL returns the repo's primary fetch URL, or "" if it has none.
//
// "Primary" = the first URL from `git remote -v`, which is usually `origin`.
// For purely local repos the result is empty, which signals to the agent that
// gh/glab drill-down is not possible for this repo.
func repoRemoteURL(ctx context.Context, repo string) string {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "remote")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	remotes := strings.Fields(strings.TrimSpace(string(out)))
	if len(remotes) == 0 {
		return ""
	}
	// Look up the fetch URL of the first remote. Prefer origin if present.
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
