# Contributing

Machinist uses Go for the CLI, control plane, and runners, plus React and Vite
for the embedded browser interface.

Before starting a change, search existing issues and keep the scope focused. Do
not include credentials, private repository data, or sensitive task content.
Report vulnerabilities through [SECURITY.md](SECURITY.md), not a public issue.

## Setup

Install:

- Go 1.26.6
- Node.js 22.22.2 or a compatible newer release, plus npm
- Git
- `just` for repository shortcuts
- the agent CLI needed for any real execution checks

Build Machinist and its embedded frontend:

```sh
just build
```

The binary is written to `bin/machinist`.

## Checks

Run the complete project check before opening a pull request:

```sh
just check
```

CI separately proves that Go formatting is current without changing files,
runs `go vet` and staticcheck, runs the Go suite with the race detector on Linux and macOS,
tests and builds the frontend, confirms the tracked frontend bundle is current,
and builds one `bin/machinist` executable.

The frontend bundle under `internal/controlplane/web/dist` is committed because
it is embedded into the Go binary. If frontend source changes, rebuild and
commit the generated assets:

```sh
cd internal/controlplane/web
npm ci
npm test
npm run build
```

### Optional Semgrep review

Install [uv](https://docs.astral.sh/uv/). The first run downloads the pinned
Semgrep CLI. Rules run locally with metrics disabled.

```sh
just semgrep-test
just semgrep
just semgrep --json
just semgrep --history
```

The review checks tracked Go files under `cmd` and `internal`, Go tests with a
separate set of rules, and JS/JSX sources in the control plane and site.
It skips JS tests and generated web bundles. Keep matching and nonmatching
examples beside each YAML file in `scripts/testdata/semgrep`. The Go examples
are syntax fixtures, so they do not need to compile.

Findings are advisory and separate from `just check`. For example, the timeout
rule flags conversion to milliseconds. Check whether a positive duration
below one millisecond can reach that conversion and what zero means to the
caller. A scan error or missing scan target fails the command.

Use `--history` in a full clone to look for past fixes. This can take several
minutes and needs temporary space for historical sources. It compares the
same rules on both sides of modified files in non-merge commits reachable
from HEAD. Added and deleted files are excluded. Each unique source version
is scanned once per group, without executing historical code. Keep these
rules path-independent because replay uses content hashes as filenames.

The report lists decreases in matches per file and rule. Inspect the patch
with `git show <commit> -- <path>` before counting a fix. Code moves, renames
inside a function, and deleted features can all reduce matches. Several
matches can also describe one problem. Use `--history --json` to save the
comparisons for review.

## Dependency updates

Dependabot checks Go and npm dependencies each week and GitHub Actions each
month. Review upstream release notes and keep each manifest and lockfile in sync.

Workflow actions must use a full commit SHA followed by a version comment, for
example `owner/action@0123456789abcdef0123456789abcdef01234567 # v1.2.3`.
Do not replace a pinned SHA with a mutable tag.

## Pull requests

- Keep changes focused.
- Include tests for changed behavior.
- Update `ARCHITECTURE.md` when current boundaries or contracts change.
- Use Conventional Commit messages.
- Explain what was verified, including browser checks for UI work.
- Do not commit credentials, local configuration, databases, or run artifacts.

Changes to `main` must go through a pull request and pass the required `check`, `Linux checks`, `macOS checks`, and `PostgreSQL 16 tests`
statuses. By participating, you agree to follow the
[Code of Conduct](CODE_OF_CONDUCT.md). Contributions use the project's
[MIT License](LICENSE).
