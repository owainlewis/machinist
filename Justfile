set shell := ["bash", "-euo", "pipefail", "-c"]

frontend:
    cd internal/controlplane/web && npm ci && npm run build

build: frontend
    mkdir -p bin
    go build -o bin/machinist ./cmd/machinist

# Start the local control plane.
control-plane: build
    ./bin/machinist init "${MACHINIST_DIR:-../machinist-dev}" > /dev/null
    cd "${MACHINIST_DIR:-../machinist-dev}" && "$OLDPWD/bin/machinist" start

# Start a local runner.
runner: build
    cd "${MACHINIST_DIR:-../machinist-dev}" && "$OLDPWD/bin/machinist" runner start

# Start the local control plane and a runner together.
local: build
    #!/usr/bin/env bash
    set -euo pipefail

    cleanup() {
        trap - EXIT INT TERM
        while IFS= read -r child_pid; do
            kill "$child_pid" 2>/dev/null || true
        done < <(jobs -pr)
        wait 2>/dev/null || true
    }
    trap cleanup EXIT
    trap 'exit 130' INT TERM

    # Machinist runs from its config directory. init keeps files that exist.
    directory=${MACHINIST_DIR:-../machinist-dev}
    machinist="$PWD/bin/machinist"
    "$machinist" init "$directory" >/dev/null
    cd "$directory"
    "$machinist" start &
    control_plane_pid=$!
    "$machinist" runner start &
    runner_pid=$!

    status=0
    while true; do
        if ! kill -0 "$control_plane_pid" 2>/dev/null; then
            wait "$control_plane_pid" || status=$?
            break
        fi
        if ! kill -0 "$runner_pid" 2>/dev/null; then
            wait "$runner_pid" || status=$?
            break
        fi
        sleep 1
    done
    exit "$status"

test:
    go test -race ./...

# Focused synthetic merge-gate journey; not a replacement for just check.
verify-merge-journey:
    go test -count=1 -timeout 3m ./internal/e2e -run '^Test(RunOpensAPullRequestInOneGo|MergeGateCommentsAndHoldsHighRiskPullRequest|AFailedCheckFailsTheJob)$'
    cd internal/controlplane/web && node --test --test-name-pattern='Merge gate panel|Board cards and List rows|Failed quick filter' src/job-page.test.js src/jobs-page.test.js

staticcheck_version := "v0.8.2"

staticcheck:
    go run honnef.co/go/tools/cmd/staticcheck@{{staticcheck_version}} ./...

format-check:
    #!/usr/bin/env bash
    set -euo pipefail
    tmp="$(mktemp)"
    trap 'rm -f "$tmp"' EXIT
    git ls-files -z --cached --others --exclude-standard -- '*.go' > "$tmp"
    go_files=()
    while IFS= read -r -d '' file; do
        if [ -f "$file" ]; then
            go_files+=("$file")
        fi
    done < "$tmp"
    if [ "${#go_files[@]}" -gt 0 ]; then
        files="$(gofmt -l -- "${go_files[@]}")"
        if [ -n "$files" ]; then
            printf '%s\n' "$files"
            exit 1
        fi
    fi

# Add the notes for a new version to CHANGELOG.md, for the release-prep PR.
release-notes version:
    scripts/release-notes.sh {{version}}

check:
    python3 -m unittest discover -s scripts -p 'test_*.py'
    python3 -m unittest discover -s deploy/kubernetes -p 'test_*.py'
    python3 -m unittest discover -s deploy/cloudrun -p 'test_*.py'
    cd .github/site && npm ci && npm test && npm run build
    cd internal/controlplane/web && npm ci && npm test && npm run build
    just format-check
    go vet ./...
    just staticcheck
    go test -race ./...
    go build ./...
