// Package digest turns a flat list of source events into the structured
// per-repo summary that autre emits.
//
// The digest's primary object is the repository: it groups events by repo and
// emits one entry per repo that saw activity in the time window. This matches
// the "default view = repo granularity" decision — finer detail is left to the
// agent to fetch on demand via Read/Bash/gh, using the (name, local_path,
// remote_url) handoff fields.
//
// Build is a pure aggregate: it takes commits already enriched with their
// repo's remote URL by the source layer, and groups them. It performs no IO.
package digest

import (
	"path/filepath"
	"sort"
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
	// RemoteURL is the primary fetch URL of the repo's default remote, or empty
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
// Five is enough to signal "what was being worked on" without bloating the
// digest; the agent fetches more by drilling into the repo.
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

// Build aggregates commits into a Report. It is a pure function: given the
// commits and the query window, it always produces the same report, with no
// IO. The caller is responsible for fetching commits and for surfacing any
// per-repo fetch errors (e.g. on stderr) — they are intentionally not part of
// the report body, since one broken repo should not pollute the digest.
func Build(commits []source.Commit, since, until, now time.Time) *Report {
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
			RemoteURL:    repoCommits[0].RemoteURL, // denormalized on source layer
			CommitCount:  len(repoCommits),
			LastCommitAt: repoCommits[0].AuthorAt,
		}
		for i := 0; i < len(repoCommits) && i < MaxSampleSubjects; i++ {
			ra.SampleSubjects = append(ra.SampleSubjects, repoCommits[i].Subject)
		}
		repos = append(repos, ra)
	}

	// Most recently active repo first.
	sort.Slice(repos, func(i, j int) bool {
		return repos[i].LastCommitAt.After(repos[j].LastCommitAt)
	})

	complete := !until.IsZero() && now.After(until)

	return &Report{
		Date:     since.Format("2006-01-02"),
		Since:    since.Format(time.RFC3339),
		Until:    until.Format(time.RFC3339),
		Complete: complete,
		Source:   "git",
		Repos:    repos,
	}
}
