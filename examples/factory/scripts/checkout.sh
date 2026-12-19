#!/bin/sh
# Clone the job's repository into the workspace and switch to the job's branch.
# A job that is run again after a lost runner goes on from what it pushed.
set -e
# Machinist always sets MACHINIST_FORGE_URL, and signs git in to that forge.
forge="${MACHINIST_FORGE_URL:-https://github.com}"
delay="${MACHINIST_CLONE_RETRY_DELAY:-2}"
attempt=1
while true; do
  status=0
  git clone --quiet "$forge/$MACHINIST_REPO.git" . || status=$?
  if [ "$status" -eq 0 ]; then
    break
  fi
  if [ "$attempt" -ge 3 ]; then
    exit "$status"
  fi
  echo "checkout: clone failed (attempt $attempt of 3); retrying in ${delay}s" >&2
  sleep "$delay"
  find . -maxdepth 1 ! -name . -exec rm -rf -- {} +
  attempt=$((attempt + 1))
  delay=$((delay * 2))
done
if [ -n "${MACHINIST_BASE_BRANCH:-}" ]; then
  if ! git fetch --quiet origin "+refs/heads/$MACHINIST_BASE_BRANCH:refs/remotes/origin/$MACHINIST_BASE_BRANCH"; then
    echo "checkout: target base branch '$MACHINIST_BASE_BRANCH' does not exist on origin" >&2
    exit 1
  fi
fi
if git switch "$MACHINIST_BRANCH" 2> /dev/null; then
  exit 0
fi
if [ -n "${MACHINIST_BASE_BRANCH:-}" ]; then
  git switch --no-track -c "$MACHINIST_BRANCH" "origin/$MACHINIST_BASE_BRANCH"
else
  git switch -c "$MACHINIST_BRANCH"
fi
