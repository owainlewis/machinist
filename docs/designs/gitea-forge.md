# Engineering Spec: Gitea as a forge

* **Status:** Done in this fork for slices 1 to 5; slice 6 is optional
* **Date:** 2026-12-19
* **Scope:** This fork only. Upstream lists forges other than GitHub as a non-goal
  ([redesign](machinist-redesign.md)), so this work keeps GitHub the default and unchanged to
  keep upstream merges manageable.
* **Tracking:** The [slices](#slices) checklist below. Each PR ticks its slice.

## Problem

A person who hosts code on Gitea cannot use Machinist. Every forge call goes through the `gh`
CLI, which only talks to github.com and GitHub Enterprise Server:

- The control plane: `internal/ghclient` covers find, view, merge and update-branch for pull
  requests, plus checks, reviews, issues, comments, repository access and commits.
- The runner: `machinist merge` in `internal/ship/merge.go`.
- The factory: `gh repo clone` in `checkout.sh` and `gh pr create` in `agents/publish.md`.

Git sign-in (`internal/githubauth`) and about ten URL builders hardcode `github.com`.

## Outcome

With `forge: {kind: gitea, url: https://git.example.com}` set and a bot user's token in
`GH_TOKEN`, a job started from the web app on a Gitea repository:

- clones the repository,
- pushes `machinist/<job id>`,
- opens a pull request,
- posts the merge-gate verdict and labels,
- auto-merges once the commit statuses pass.

PR Steward then updates a branch that is behind and queues a fix run on a conflict or a failed
check. Links in the web app, MCP and notifications point at the Gitea host.

Two failure cases:

- **Unreachable host or bad token.** The Settings setup checks report it, and no job starts.
- **Rejected merge** (branch protection, or a stale head). The pull request stays open in
  **Review** as `Needs you`, with Gitea's reason.

Existing GitHub configurations behave exactly as before.

## Design

- **Forge selection.** Each install has one forge. `forge.kind` is `github` (the default) or
  `gitea`. `forge.url` is the web base URL, and the API is `<url>/api/v1`. Repositories stay
  `owner/name`. Mixing forges per project is out of scope.
- **`internal/forge` package.** It holds:
  - The `Forge` interface, covering every operation `ghclient` and `machinist merge` use today,
    plus opening or updating a pull request.
  - Neutral states: `MergeState` (`clean`, `behind`, `conflict`, `unknown`) and `CheckState`
    (`pass`, `fail`, `pending`).
  - Typed errors: `NotFound`, `RateLimit`, `Transient`, `Auth`, `Refused`.

  `ghclient` becomes the GitHub implementation. The engine, `ship.Watch`, intake, the setup page
  and the CLI depend only on `forge`.
- **Gitea implementation** (`internal/forge/gitea`). It uses `net/http` against API v1 with
  `Authorization: token`. Each operation maps as follows:

  | Operation | Gitea API |
  | --- | --- |
  | Find PR by branch | `GET /repos/{r}/pulls?state=all`, filtered by `head.ref` and same-repo |
  | Merge state | `mergeable == false` → `conflict`. PR `base.sha` ≠ base branch head → `behind` |
  | Checks | `GET /repos/{r}/commits/{sha}/status` (Actions reports here) |
  | Merge | `POST /pulls/{n}/merge` with `head_commit_id` and `delete_branch_after_merge` |
  | Update branch | `POST /pulls/{n}/update` |
  | Commit diff for scorers | `GET /repos/{r}/git/commits/{sha}.diff` |
  | Token scopes | Not available. The check is skipped |
- **Credentials.** Gitea has no GitHub App, so runs use the runner's `GH_TOKEN`, which is the
  existing PAT fallback (`runner.RunToken`). This works best with a dedicated bot user that can
  reach only the Machinist repositories. It is weaker isolation than per-repository App tokens.
  SECURITY.md must say so.
- **Git sign-in and URLs.**
  - `githubauth.GitHubEnvironment` takes the forge host for the credential helper, `insteadOf`
    and `GH_HOST`.
  - A single `forge.WebURL` builds every pull request, issue and repository link.
  - The API returns `pr_url`, so the UI stops building github.com links itself.
- **Runner commands.** A new `machinist pr open` creates or updates the branch's pull request
  through `forge`, and `machinist merge` moves to `forge`. The example factory then uses only
  `git` and `machinist`, the same for both forges.
- **Smaller changes.**
  - The merge-gate tripwire also watches `.gitea/workflows/`.
  - The Kubernetes allowlist and isolation probe use the forge host.
  - GitHub App, GitHub OAuth and GitHub Issues stay GitHub-only. Setup hides them for Gitea.

## Slices

Each slice is one PR that passes `just check`.

- [x] **1. Forge interface.**
  - Add `internal/forge` (interface, neutral states, error kinds) and `internal/forge/github`,
    which translates gh's merge states and check buckets. `ghclient` errors report their
    forge error kind.
  - Switch `controlplane/server.go`, `github_cache.go`, `sources/intake.go`, `engine` and
    `ship/watch.go` to it.
  - *Accept:* the existing suite, including `fakegh` and e2e, passes with no test semantics
    changed. Outside `forge/github`, only the control plane's composition root (which also
    wires GitHub App tokens) and the runner's GitHub token-scope check import `ghclient`.
- [x] **2. Forge config, host-aware git auth and URLs.**
  - Add `forge.kind`/`forge.url`, validated by `forge.NewSite`: GitHub is github.com only, and
    Gitea needs https (or http on localhost).
  - `forge.Site` builds every pull request and issue link for the engine, the tracker
    comments, MCP and intake. `/api/v1/me` names the forge, and the UI builds its links from it.
  - Runs carry the site (`RunRequest.Forge`), so steps see `MACHINIST_FORGE_KIND` and
    `MACHINIST_FORGE_URL`. The credential helper answers only for the forge's scheme, host and
    port, and the repository's path under the forge.
  - The control plane refuses `forge.kind: gitea` at startup until slice 5 wires it.
  - *Accept:* tests show git credentials answer only for the configured host and repository,
    and a Gitea site yields Gitea links in the engine, tracker, MCP, `/api/v1/me` and the UI.
- [x] **3. `machinist pr open`, and `machinist merge` on `forge`.**
  - Update `checkout.sh` (`git clone`), `agents/publish.md` and the RSI pipelines.
  - *Accept:* e2e passes on the GitHub fake with no `gh` call from the factory.
  - Done: `forge.Forge` gained comments, labels and open/edit pull request. Steps build their
    forge from `MACHINIST_FORGE_KIND`/`URL` and refuse Gitea until slice 5. `machinist pr label`
    replaces `gh pr edit --add-label` in the RSI pipeline. `internal/forge/forgetest` is an
    in-memory forge for tests.
- [x] **4. Gitea client.**
  - Add `internal/forge/gitea` with an `httptest` fake. Shared contract tests run against both
    implementations.
  - *Accept:* the contract tests cover every `MergeState`, every `CheckState`, a stale-head
    merge refusal, pagination and error classification.
  - Done: `forgetest.Contract` runs against the in-memory forge, the `httptest` Gitea, and a
    real Gitea when `MACHINIST_TEST_GITEA_*` is set. It passed against Gitea in a container.
    The GitHub forge keeps its `fakegh` tests, because that fake cannot keep the contract's
    state. What a real Gitea showed, now built in:
    - `base.sha` is the base branch's head and `merge_base` lags it, so *behind* is
      `merge_base != base.sha`, and counts only when protection sets
      `block_on_outdated_branch`.
    - `mergeable` is false while Gitea checks a change, and a push to the base leaves
      `updated_at` alone. So *conflict* needs the pull request and the base head to be over
      two minutes old, and is *unknown* before that.
    - A merge with a stale `head_commit_id` is refused with HTTP 409.
    - Updating a branch that is already up to date answers HTTP 500, which counts as done.
    - Once the merged branch is deleted, `head.ref` is `refs/pull/N/head` and only
      `head.label` keeps the branch name.
    - Labels are listed sorted by name, and added by ID.
    - The combined status pages its statuses (30 by default), so every page is read.
    - A failed request answers HTTP 500 with its message hidden from all but site admins.
  - Known limit: the base head's age comes from its committer date. So a base that moved by a
    fast-forward of old commits can read as a conflict for up to two minutes while Gitea
    rechecks. A pull request titled `WIP:` also reads as a conflict, because Gitea marks it
    unmergeable.
- [x] **5. Wiring, setup and docs.**
  - Build the Gitea forge from config. Setup checks verify token, repository access and branch
    protection, and hide App, OAuth and Issues.
  - Update the tripwire for `.gitea/workflows/` and the Kubernetes allowlist and probe.
  - Assign Gitea runs only to runners that understand `RunRequest.Forge`. An older runner
    would set up github.com credentials, and its clone would fail with a confusing error.
  - `machinist runner check` learns the forge, which it does not know yet, so it checks
    github.com.
  - Name the configured forge in user-facing copy: the new-job page ("Connect at least one
    GitHub repository") and Settings.
  - Name the configured forge in the watcher's messages ("GitHub refused the merge", "GitHub
    could not update the branch", "GitHub did not finish computing…").
  - Docs: `docs/gitea.md`, `docs/configuration.md`, SECURITY.md (bot token model).
  - *Accept:* the manual end-to-end check below passes.
  - Done:
    - The bot user's token comes from `GH_TOKEN`, the same as PAT mode on GitHub. `github.app`
      and `github_issues` are refused on Gitea.
    - Runners send the forge kinds they know (`forges` in the poll). On Gitea the control plane
      answers HTTP 409 to a runner that does not name it.
    - `machinist runner check` takes `--forge` and `--forge-url`.
    - Kubernetes needs the Gitea host in `allowed_hosts`. Its egress proxy allows only port
      443. A Gitea server at a private address is also listed in `private_networks` (added
      after slice 5). Its probe still checks github.com, which stays on the default allowlist.
    - At startup, a runner asks GitHub about its token's scopes only for a classic GitHub
      token. It does not know its forge yet, and a Gitea token must never reach github.com.
    - A reload that changes the forge is refused; changing forge needs a restart.
    - Later: an outdated runner gets HTTP 409 and logs that it needs an update, but Setup does
      not name it. Setup does not cache the Gitea sign-in check.
  - The end-to-end check passed against Gitea in a container. A shell-only pipeline cloned,
    pushed, opened the pull request, then posted the gate comment and label. Once a commit
    status passed, the control plane merged it and deleted the branch, and the job ended
    `done`.
- [ ] **6. Later, optional:** a Gitea Issues source, Gitea OAuth sign-in (`oauth_transactions.provider`), and mixed forges.

## Verification

For slices 1–4, run `just check`.

For slice 5, an end-to-end run against a throwaway Gitea:

1. Set up:
   - Run `docker run gitea/gitea`, with an Actions runner.
   - Create a bot user, a token and a repository with a passing workflow and branch protection.
   - Set `forge.url`, `github.auto_merge: true` and `GH_TOKEN`.
2. Start the control plane and a local runner, then start a job from the web app. Confirm:
   - clone, push and pull request,
   - merge-gate comment and labels,
   - checks pass, then auto-merge, then `done`.
3. Push to the base branch while a PR waits. Confirm Steward updates the branch.
4. Create a conflict. Confirm Steward queues a fix run.
5. Revoke the token. Confirm the setup check fails and no job starts.
