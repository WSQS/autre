// autre is a CLI that lets any agent query what the user did today.
//
// Stage 1 ships `today` and `yesterday`, backed by the local git source.
// See README.md and the design map (issue #1) for scope and intent.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"time"

	"github.com/WSQS/autre/internal/config"
	"github.com/WSQS/autre/internal/digest"
	"github.com/WSQS/autre/internal/source"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		// Errors go to stderr; stdout stays reserved for the JSON payload an
		// agent parses. Exit code 1 = something went wrong.
		fmt.Fprintln(os.Stderr, "autre:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage(os.Stderr)
		return fmt.Errorf("no command given")
	}

	switch args[0] {
	case "today":
		return runDigest(args[1:], "today", 0)
	case "yesterday":
		return runDigest(args[1:], "yesterday", -1)
	case "-h", "--help", "help":
		usage(os.Stdout)
		return nil
	case "version":
		fmt.Println(versionString())
		return nil
	default:
		usage(os.Stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// versionOverride is set at build time via -ldflags on release builds, e.g.
//
//	go build -ldflags "-X main.versionOverride=v0.1.0" -o autre ./cmd/autre
//
// When empty (the default for local `go build`), versionString falls back to
// the module info embedded automatically by the Go toolchain.
var versionOverride string

// versionString reports the current autre version.
//
// Release builds inject a semver string via -ldflags. For local development
// builds, the Go toolchain embeds module/vcs info that runtime/debug can read
// at runtime — this lets `autre version` say something useful (including the
// VCS revision) even with no -ldflags.
func versionString() string {
	if versionOverride != "" {
		return versionOverride
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		// info.Main.Version is "(devel)" for local builds, a tagged version
		// for `go install`-built binaries.
		if v := info.Main.Version; v != "" {
			return v
		}
	}
	return "(unknown)"
}

// runDigest implements `autre today` / `autre yesterday`. dayOffset shifts the
// default local calendar day (0 = today, -1 = yesterday).
func runDigest(args []string, cmd string, dayOffset int) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	// --since / --until are reserved for future natural-language parsing; for
	// stage 1 they accept RFC3339 only and default to "today's local window".
	sinceFlag := fs.String("since", "", "window start (RFC3339); defaults to local 00:00 today")
	untilFlag := fs.String("until", "", "window end (RFC3339, exclusive); defaults to local 00:00 tomorrow")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	now := time.Now()
	since, until, err := resolveWindow(*sinceFlag, *untilFlag, now, dayOffset)
	if err != nil {
		return err
	}

	ctx := context.Background()
	commits, perRepoErrs, err := source.FetchGitCommits(ctx, cfg.Source.Git, since, until)
	if err != nil {
		return err
	}
	// Surface per-repo fetch errors on stderr but do not fail the whole run.
	for repo, e := range perRepoErrs {
		fmt.Fprintln(os.Stderr, "autre: warning: skipping repo:", repo, ":", e)
	}

	report := digest.Build(commits, since, until)

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

// resolveWindow turns the --since/--until flags into a [since, until) pair.
//
// Defaults: since = local 00:00 of (today + dayOffset), until = since + 1 day.
func resolveWindow(sinceStr, untilStr string, now time.Time, dayOffset int) (time.Time, time.Time, error) {
	loc := now.Location()

	var since, until time.Time
	var err error
	if sinceStr != "" {
		since, err = time.ParseInLocation(time.RFC3339, sinceStr, loc)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("--since: %w", err)
		}
	} else {
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		since = today.AddDate(0, 0, dayOffset)
	}

	if untilStr != "" {
		until, err = time.ParseInLocation(time.RFC3339, untilStr, loc)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("--until: %w", err)
		}
	} else {
		until = since.AddDate(0, 0, 1) // 00:00 tomorrow
	}

	if !until.After(since) {
		return time.Time{}, time.Time{}, fmt.Errorf("--until %s is not after --since %s", until, since)
	}
	return since, until, nil
}

func usage(w *os.File) {
	fmt.Fprint(w, `autre — let any agent query what you did today.

Usage:
  autre today [--since RFC3339] [--until RFC3339]
  autre yesterday [--since RFC3339] [--until RFC3339]

Commands:
  today     emit a JSON digest of today's git activity (default: local 00:00 → 00:00 tomorrow)
  yesterday emit a JSON digest of yesterday's git activity (local 00:00 → 00:00 today)
  version   print the autre version
  help      show this help

Config:
  autre reads ~/.autre/config.toml. Both [source.git] fields are required;
  there are no defaults. Example:

    [source.git]
    repos          = ["/absolute/path/to/repo-1", "/absolute/path/to/repo-2"]
    author_emails  = ["you@example.com"]

Stage 1 scope:
  - local git source only (gh/glab events come later)
  - JSON output to stdout; --human output is a follow-up
  - RFC3339 time windows only; natural-language "--since 2pm" is a follow-up
`)
}
