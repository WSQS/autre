// autre is a CLI that lets any agent query what the user did today.
//
// Stage 1 ships `today` and `yesterday`, backed by the local git source.
// See README.md and the design map (issue #1) for scope and intent.
package main

import (
	"context"
	"encoding/json"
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

// runDigest implements `autre today` / `autre yesterday`. dayOffset selects the
// local calendar day (0 = today, -1 = yesterday). These commands take no
// flags — arbitrary windows are a follow-up.
func runDigest(args []string, cmd string, dayOffset int) error {
	if len(args) != 0 {
		return fmt.Errorf("%s takes no arguments", cmd)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	since, until := dayWindow(time.Now(), dayOffset)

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

// dayWindow returns [00:00, 00:00+1d) for the local calendar day
// (today + dayOffset).
func dayWindow(now time.Time, dayOffset int) (since, until time.Time) {
	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	since = today.AddDate(0, 0, dayOffset)
	until = since.AddDate(0, 0, 1)
	return since, until
}

func usage(w *os.File) {
	fmt.Fprint(w, `autre — let any agent query what you did today.

Usage:
  autre today
  autre yesterday

Commands:
  today     emit a JSON digest of today's git activity (local 00:00 → 00:00 tomorrow)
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
  - calendar-day commands only; arbitrary --since/--until windows are a follow-up
`)
}
