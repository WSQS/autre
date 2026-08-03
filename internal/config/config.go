// Package config loads autre's configuration from ~/.autre/config.toml.
//
// config.toml is the single source of truth for user identity and the sources
// autre should look at. There are no defaults and no implicit fallbacks to
// git config or environment variables: if the file or a required field is
// missing, Load returns a clear error.
//
// The config is grouped by functional domain (today: only [source]). Each
// source has its own subsection so sources are independent and can be added
// without touching the others.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

// Config is the decoded contents of ~/.autre/config.toml.
type Config struct {
	// Source groups configuration for all data sources.
	Source SourceConfig `toml:"source"`
}

// SourceConfig holds configuration for every data source autre knows about.
// Each source has its own subsection; sources are independent and can be
// added without touching the others.
type SourceConfig struct {
	// Git configures the local git source.
	Git GitConfig `toml:"git"`
	// Gh   GithubConfig `toml:"github"` // future: GitHub Events source
	// Glab GitlabConfig `toml:"gitlab"` // future: GitLab Events source
}

// GitConfig is the configuration for the local git source.
type GitConfig struct {
	// Repos is the list of absolute paths to git repositories autre should
	// inspect. Required. No scanning/discovery is performed — the user lists
	// exactly the repos they want autre to see. Relative paths are not
	// supported; they resolve relative to autre's cwd, which is unstable.
	Repos []string `toml:"repos"`

	// AuthorEmails is the set of email addresses treated as "the user" when
	// filtering commits. Required. A commit whose author email matches any
	// entry here is counted as the user's activity.
	AuthorEmails []string `toml:"author_emails"`
}

// Load reads and validates the config file at ~/.autre/config.toml.
//
// It ensures the ~/.autre/ directory exists (creating it if missing) before
// reading. A missing file, a missing required section, or an empty required
// field all produce an error that tells the user exactly what to fix.
func Load() (*Config, error) {
	dir, err := autreDir()
	if err != nil {
		return nil, err
	}
	// Ensure the runtime directory exists. autre may not write anything into
	// it yet, but creating it on first run honors the "config/data lives here"
	// decision and gives later features a stable home. 0o700 = owner-only; the
	// perm is ignored on Windows but respected on unix, and is safe everywhere.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}

	path := filepath.Join(dir, "config.toml")
	cfg, err := loadFile(path)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

// loadFile reads, decodes, and validates a single config file path.
func loadFile(path string) (*Config, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, missingFileError(path)
	} else if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}

	var cfg Config
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}

	if len(cfg.Source.Git.Repos) == 0 {
		return nil, missingFieldError(path, "source.git.repos")
	}
	if len(cfg.Source.Git.AuthorEmails) == 0 {
		return nil, missingFieldError(path, "source.git.author_emails")
	}
	return &cfg, nil
}

// autreDir returns the absolute path to ~/.autre/.
func autreDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".autre"), nil
}

func missingFileError(path string) error {
	return fmt.Errorf(`config file not found at %s

Create it, for example:

  mkdir -p ~/.autre
  cat > %s <<'EOF'
[source.git]
repos = [
  "/absolute/path/to/repo-1",
  "/absolute/path/to/repo-2",
]
author_emails = ["you@example.com"]
EOF

Both [source.git] fields are required; autre has no defaults.`, path, path)
}

func missingFieldError(path, field string) error {
	return fmt.Errorf(`config %s is missing required field %q

Add it to %s. Example:

  %s = [...]`, path, field, path, field)
}
