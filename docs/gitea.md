# Gitea

Machinist can work on repositories hosted on a Gitea server instead of GitHub. One install
works on one forge: every repository in `github.repositories` and in Settings → Projects is on
that Gitea server.

This is a feature of this fork. The plan and what is left is in
[Gitea as a forge](designs/gitea-forge.md).

## What works

A job started from the web app, MCP, the API or an automation, on a Gitea repository:

- clones the repository, and pushes `machinist/<job id>`,
- opens a pull request with `machinist pr open`,
- posts the merge-gate verdict and its label,
- merges once every commit status on the head passed, when `github.auto_merge` is on.

PR Steward updates a branch that has fallen behind, when the base branch's protection blocks
outdated branches. It also queues a fix run when the pull request conflicts or a check failed.
Links in the web app, MCP and notifications point at the Gitea server.

What does not work on Gitea:

- **GitHub Apps.** Gitea has none, so runs use the bot user's token. Machinist refuses to start
  with `github.app` set.
- **GitHub Issues.** Machinist cannot start jobs from Gitea issues yet, and refuses to start
  with `github_issues` set. Linear works.
- **Signing in with GitHub** still signs people in to Machinist, but has nothing to do with
  Gitea. Token sign-in works the same.

## Set it up

1. Create a bot user on the Gitea server, such as `machinist-bot`. Give it write access to
   each repository, and nothing else.
2. Sign in as the bot and create an access token under Settings → Applications. It needs these
   scopes: `repository` read and write, `issue` read and write, and `user` read.
3. Set the forge and the bot's login in `config.yaml`:

   ```yaml
   forge:
     kind: gitea
     url: https://git.example.com   # with a path, if Gitea is served under one
   github:
     handle: machinist-bot
     repositories: [owner/name]
   ```

   `forge.url` must use `https`. Plain `http` is allowed only for `localhost`.
4. Put the token in `GH_TOKEN` in the control plane's environment and in every runner's,
   or in the Kubernetes runner's Secret. Machinist uses `GH_TOKEN` for every forge.
5. Start the control plane and a runner. Settings → Overview shows **Gitea: Connected to …
   as machinist-bot**. Prove that a runner reaches a repository with:

   ```sh
   machinist runner check --forge gitea --forge-url https://git.example.com --repo owner/name
   ```

6. Protect each repository's default branch so a pull request cannot merge before its checks
   pass. Turn on **Block merge on outdated branch** if a branch must be up to date to merge.

Runners must be this version or later. The control plane gives no work to an older runner,
because it would clone from github.com and send the token there. Such a runner logs that it
needs an update.

## Checks

Machinist waits on the commit statuses of the pull request's head, which is where Gitea
Actions and other CI report. A status of `warning` counts as failed, as it does in Gitea's
branch protection. With no status at all after a few minutes, there is nothing to wait for,
and the pull request merges.

The merge gate's tripwire holds a pull request that changes `.gitea/workflows/` or
`.github/workflows/` for a person to review.

## Kubernetes runners

The egress proxy allows only listed hosts, and only HTTPS on port 443. Add the Gitea server's
host to `allowed_hosts` in the Kubernetes runner's config. If it has a private address, such
as a server on your LAN, also list that address in `private_networks`:

```yaml
kubernetes:
  allowed_hosts: [gitea.example.lan]
  private_networks: [10.0.0.5/32]
```

Then run `machinist kubernetes install` again. Every job can then reach whatever that address
serves on port 443. If it is a shared reverse proxy, that includes every other site behind it,
whatever name the job asks for, so give Gitea an address of its own where you can.

- The address must be outside the cluster. A LoadBalancer address in the same cluster is
  translated to a pod's address before the NetworkPolicy sees it, so the proxy can't connect.
- The cluster's DNS must resolve the name to that address.
- A server on another port, such as `:3000`, needs HTTPS on 443 in front of it, or a local or
  Docker runner.

See [Runners](runners.md).

## Security

The bot's token reaches every repository the bot can write to, for as long as the token
lives. A prompt injection in one repository can push to any of them. Keep the bot's access to
the repositories Machinist works on, and run one install per trust domain. See
[Security](../SECURITY.md#trust-model).
