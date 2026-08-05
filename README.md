# autre

A CLI that lets any agent query what the user did today.

`autre` is a passive query interface — the "other" (French *autre*) through
which a reflection agent perceives the user's recent activity without reducing
them to a data report. It does not push, it does not run daemons; it answers
when asked.

> Stage 1 is in progress. Only the local git source and the `today` /
> `yesterday` commands are implemented. See [the design map][map] and
> [implementation issue][impl] for scope and roadmap.

[map]: https://github.com/WSQS/autre/issues/1
[impl]: https://github.com/WSQS/autre/issues/9

## Install

```bash
go install github.com/WSQS/autre/cmd/autre@latest
```

Or build from source:

```bash
git clone https://github.com/WSQS/autre.git
cd autre
go build -o autre ./cmd/autre
```

## Configure

`autre` reads `~/.autre/config.toml`. Both fields are required — there are no
defaults and no implicit reads from `git config` or the environment.

```toml
[source.git]
repos = [
  "/absolute/path/to/repo-1",
  "/absolute/path/to/repo-2",
]
author_emails = ["you@example.com"]
```

- `[source.git]` — the local git source. Other sources (`[source.github]`,
  `[source.gitlab]`, ...) will be added later.
- `repos` — the exact repositories `autre` should inspect. No auto-discovery;
  list what you want it to see. Use absolute paths; relative paths resolve
  against autre's cwd, which is unstable.
- `author_emails` — emails treated as "you" when filtering commits. A commit
  whose author email matches any entry is counted as your activity.

If the file or a field is missing, `autre` errors with a message showing
exactly what to fix.

## Use

```bash
autre today
autre yesterday
```

Emits a JSON digest of today's git activity to stdout. Default window is local
`00:00 today` → `00:00 tomorrow`. `autre yesterday` uses the previous local
calendar day (`00:00 yesterday` → `00:00 today`).

```bash
autre today --since 2026-01-01T00:00:00+08:00 --until 2026-08-03T00:00:00+08:00
```

RFC3339 time windows are accepted. Natural-language parsing (`--since "2pm"`)
is a follow-up.

Example output (truncated):

```json
{
  "date": "2026-08-02",
  "since": "2026-08-02T00:00:00+08:00",
  "until": "2026-08-03T00:00:00+08:00",
  "source": "git",
  "repos": [
    {
      "name": "feishu-dispatcher",
      "local_path": "/abs/path/to/feishu-dispatcher",
      "remote_url": "https://github.com/WSQS/feishu-dispatcher.git",
      "commit_count": 3,
      "last_commit_at": "2026-08-02T14:33:33+08:00",
      "sample_subjects": ["feat: add retry"]
    }
  ]
}
```

Each repo carries the triplet `(name, local_path, remote_url)` so an agent can
drill down on its own using `Read` / `Bash` / `gh`. Worktrees are not listed —
the agent discovers them via `git -C <local_path> worktree list`.

## Stage 1 scope

**In:** local git source, `today` / `yesterday` commands, JSON output, TOML config.

**Out of scope (follow-up PRs):** gh / glab Events adapters, `--sessions` /
`--raw` / `failures` / `focus` / `standup` commands, digest persistence,
natural-language time, `--human` output, repo auto-discovery, mock test data.

## Design

The design lives on the issue tracker as a [wayfinder map][map]. Key decisions:

- **Language:** Go — fast startup, single binary, quick iteration.
- **Primary object:** the repository (for the git line; other sources will have
  their own primary objects when added).
- **Default view:** repo granularity + per-repo coarse activity, not an event
  dump — finer detail is left for the agent to fetch on demand.
- **Passive:** `autre` never pushes; all intelligence lives in the agent.

## License

[MIT](./LICENSE).
