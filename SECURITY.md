# Security

## Reporting

Do not open a public issue for an unpatched vulnerability. Email
[owain@owainlewis.com](mailto:owain@owainlewis.com) with the affected revision,
impact, reproduction steps, and any suggested mitigation. Do not include real
credentials or private repository data.

You should receive an acknowledgement within seven days. The maintainer will
coordinate remediation and disclosure after the report is understood.

## Supported versions

Machinist is under active development. Only the latest release and the latest
commit on `main` receive security fixes. Go 1.26.6 is the minimum supported
toolchain. Dependency and toolchain minimums may increase when a security fix
requires it.

## Trust model

**A step can do whatever the GitHub login allows.** Issue text, PR comments and repository
files can be written by outsiders, and that text can steer an agent in a step. Only signed-in users
start work, but that limits who starts work, not what an issue says. The real limits are
the login's permissions and branch protection. On a repository that accepts outside pull
requests, automatic merging needs branch protection with human review.

**Steps can read their credentials.** Every step can read `GH_TOKEN` and every variable
in the runner's `env`. Use dedicated service accounts with narrow scopes and provider spend limits. Every
`GH_TOKEN` should be fine-grained, limited to connected repositories, without admin rights,
and belong to the bot.

**One token reaches many repositories.** A prompt injection in one repository can reach any
other repository the token covers. Run one deployment per trust domain. A
[GitHub App](docs/github-app.md) removes this: each run's token reaches its own repository
alone, cannot change workflows or settings, and expires after an hour. The app's private key
stays on the control plane. On [Gitea](docs/gitea.md), which has no apps, every run gets the
bot user's long-lived token, so limit the bot to the repositories Machinist works on. The
control plane gives Gitea runs only to runners that say they can work on Gitea. Such a runner
sets git up for the Gitea server alone, and asks github.com about no token but a classic GitHub
token (`ghp_`).

**Machinist tokens are powerful.** A person's token can read run history and assign work that
tells an agent to reveal its runner's credentials. Treat it as equal to the GitHub login and the
model credential. A runner's token (`--runner`) can only take runs, which carry their GitHub
token, and report on its own runs. Give each person and runner their own, so it can be revoked
with `machinist token revoke`. Tokens are stored as hashes.

**Keep the control plane private.** Every route needs a token, except `/healthz`, sign-in,
and static assets. Tokens are sent in the clear unless the network or TLS protects them, and
nothing stops an operator exposing the address publicly. Keep it on a private network, or
set `tls_cert` and `tls_key`.

**Linear is read by polling.** Machinist calls Linear; Linear never calls Machinist, so
nothing about Linear needs a public route. The Linear app's client secret and its token stay
in the control plane's environment and memory, and the agent never gets them or any other way
to write to Linear. Only the Linear users in `linear.allowed_users` can start a job, and the
issue's text becomes its prompt.
See [Linear](docs/linear.md).

**Local runners.** Concurrent runs under one OS user can read each other's files and
environments, and the agent has open network access. Use a dedicated OS account. If a runner
shares an OS user with the control plane, an agent can read and change its database.

**Kubernetes runners.** Each run is a gVisor Job with no service account token. An init
container with no credentials proves the network is locked down before the Secret or the
run's GitHub token enters the Pod. The token goes only to the agent container, once it starts,
and is removed from the shared volume as soon as the run reads it. The egress proxy blocks all but listed hosts. It does not stop data leaving through
an allowed service, such as a push to another repository on `github.com`. It reaches only
public addresses, on port 443, unless the operator lists a narrow private range in
`private_networks`, such as a Gitea server on the LAN. Every job can then reach that range on
port 443, through the proxy alone.

**Post-completion scorers.** Scoring is off by default and runs on your trusted runner under this
same trust model when opted in. A scorer receives untrusted original request and diff text and runs
with writable ephemeral directories (or the OS user's real `$HOME` on local runners with
`login: true`), outbound network access (subject to any sandbox egress proxy), and the runner's
`env` model credentials. A prompt cannot enforce read-only behavior. Machinist collects the bounded
diff on the control plane and passes no `github_token` to scorer runs so GitHub App deployments
expose no repository token, but any host or Pod Secret credentials present on the runner remain in
the runner's trust boundary. Use trusted factories only, and leave scoring disabled if you need
stronger isolation.

## Local data

Machinist state defaults to `.machinist/` beside its config. Protect this directory and keep
it out of git, which `machinist init` does with `.gitignore`. It holds the job database,
run history and the runner token.
