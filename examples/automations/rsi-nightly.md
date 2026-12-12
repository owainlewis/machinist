---
schedule: "0 3 * * 1-5"
timezone: UTC
repo: owainlewis/machinist
pipeline: rsi-observe
---
Run one bounded Recursive Self-Improvement (RSI) tick for `owainlewis/machinist` following `RSI.md` (Mode 1: Machinist automation), `PRINCIPLES.md`, `VISION.md`, and `SECURITY.md`.

1. Stay on the checked-out branch (`$MACHINIST_BRANCH`). Do not create or switch branches, do not push, do not open a pull request, and do not merge; downstream pipeline steps (`review`, `revise`, `publish`, `label-rsi`, `merge-gate`, `merge`) handle review, PR creation, `RSI` labeling, and observe-mode merge-gate checks.
2. Verify baseline checks pass before editing: run `just check` if `just` is installed, otherwise run `python3 -m unittest discover -s scripts -p 'test_*.py'`, `python3 -m unittest discover -s deploy/kubernetes -p 'test_*.py'`, `python3 -m unittest discover -s deploy/cloudrun -p 'test_*.py'`, `(cd .github/site && npm ci && npm test && npm run build)`, `(cd internal/controlplane/web && npm ci && npm test && npm run build)`, `test -z "$(gofmt -l .)"`, `go vet ./...`, `go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...`, `go test -race ./...`, and `go build ./...`.
3. Inspect recent `RSI` PRs (`gh pr list --label RSI --state all --limit 10` if `gh` is available) and choose the next underrepresented pillar from the improvement areas in `.agents/skills/self-improvement/SKILL.md`. Skip browser-requiring Web UI changes when running on a headless runner without a browser.
4. Pick **one** concrete high- or medium-impact improvement that passes all five criteria of the self-improvement skill’s Selection section. If nothing clears the gate, leave the branch clean with zero commits and write your audit summary to `$MACHINIST_DIR/result.md`.
5. Measure before editing whenever touching performance or test coverage; keep performance edits only when after-benchmarks improve.
6. Implement the minimal clean fix plus hermetic tests, re-run the checks from step 2 until green, and commit cleanly on `$MACHINIST_BRANCH` with a Conventional Commit message.
7. Never weaken tests or checks, never introduce breaking schema/CLI/API changes, and never deploy to production.
