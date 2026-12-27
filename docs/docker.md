# Run Machinist with Docker

`compose.yaml` runs the control plane and one runner as Linux containers. This is how to run
Machinist on Windows, where steps, process cleanup and file locks need Linux. It also works
with Docker Desktop on macOS. On Linux, first create the configuration directory and make it
writable by user ID 1000, which the containers run as.

You need [Docker Desktop](https://docs.docker.com/desktop/) running, Git, and a GitHub token
for the bot. The image holds the rest: Machinist, `gh`, Claude Code and Codex.

## Install with the script

On Windows, run this in PowerShell from the Machinist checkout. It asks for your repository,
GitHub login and token, then does every step below. Run it again to finish an install that
stopped; it keeps what is already set up.

```powershell
powershell -ExecutionPolicy Bypass -File scripts\install-windows.ps1
```

The script turns automatic merging off. Pass `-AutoMerge` to leave it on.

## Set it up by hand

Run every command from the Machinist checkout. They work in PowerShell and in a Unix shell.

1.  Build the image:

    ```sh
    docker compose build
    ```

2.  Write the configuration to `../my-machinist`. Use a repository and a GitHub login you
    control. To use another directory, set `MACHINIST_DIR` in `.env` first.

    ```sh
    docker compose run --rm setup --repo owner/name --handle your-login --login
    ```

    Leave out `--login` to use `ANTHROPIC_API_KEY` instead of a Claude login.

3.  Create `.env` beside `compose.yaml`. Git ignores it. See
    [GitHub token scopes](credentials.md#github-token-scopes) for the token to use.

    ```text
    GH_TOKEN=your-github-token
    # Only without --login:
    # ANTHROPIC_API_KEY=your-key
    ```

4.  Start both services:

    ```sh
    docker compose up -d
    ```

5.  With `--login`, sign Claude Code in once. The login stays in a Docker volume:

    ```sh
    docker compose exec runner claude auth login
    ```

6.  Check that the runner reaches the repository, then create a token for yourself:

    ```sh
    docker compose exec runner machinist runner check --repo owner/name
    docker compose exec control-plane machinist token create your-name
    ```

7.  Open <http://127.0.0.1:7331>, paste the token, and select **New job**.

## Day to day

| To | Run |
| --- | --- |
| Follow the logs | `docker compose logs -f` |
| Apply edits to `config.yaml` or `factory/` | `docker compose exec control-plane machinist reload` |
| Apply edits to `runner.yaml` | `docker compose restart runner` |
| Apply edits to `.env` | `docker compose up -d` |
| Update Machinist | `git pull`, then `docker compose up -d --build` |
| Stop | `docker compose down` |

`docker compose down -v` also deletes the volumes: the job history, tokens and Claude login.
Run `setup` again afterwards. It keeps the configuration files that exist.

A container gets only the variables listed under its `environment` in `compose.yaml`. Add any
other one you use there too, such as a name in `env` in `runner.yaml`.

## What each container can reach

The control plane is published on `127.0.0.1` only, and tokens are sent in the clear, so keep
it that way. For a team, use a [VM](vm-deployment.md) or [Cloud Run](cloud-run.md).

| Container | Has |
| --- | --- |
| `control-plane` | The configuration directory, and a volume with the database |
| `runner` | `runner.yaml` (read-only), and volumes with its token, workspaces and agent home |

The runner cannot read the database, so neither can an agent. Concurrent runs share the runner
container, as they share an OS user on any [local runner](runners.md#local-runner).

Keep state in the Docker volumes. SQLite is not safe on a directory shared with Windows.
