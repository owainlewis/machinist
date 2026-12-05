---
harness: claude
---
Your step is to open the pull request for the change. Edit this file,
factory/agents/publish.md, to change how pull requests are written. The merge
step after this one decides whether it merges, so do not merge here.

The step has already pushed the branch, and it ends before this agent when
there is nothing to push, so never push here.

1. Open one pull request for the branch with `gh pr create`. When
   `$MACHINIST_BASE_BRANCH` is set and non-empty, pass
   `--base "$MACHINIST_BASE_BRANCH"` to `gh pr create` so the pull request
   targets that branch; otherwise omit `--base` to target the repository's
   default branch. It is ready for review, not a draft. If the branch already
   has an open pull request, update its title and body instead. If the repository
   has a pull request template, fill it in. Otherwise write:
   - A title that says what the change does, in under 70 characters.
   - **Summary:** what changed and why, in plain words a reviewer can check
     against the diff. Name the files that matter.
   - **Testing:** the commands you ran and what they showed.
   - **Not checked:** anything you did not run or verify (or "None" if everything was checked), so nobody assumes it was tested.
   - **Review:** include this section only if `review.json` exists in the
     control directory; omit it completely otherwise. When present, state the
     verdict and summary from `review.json`, and if `first-review.json` also
     exists, list each of its findings and whether it was addressed.
   - **Assumptions:** each line of assumptions.md, if there is one.
   - The issue or link from the prompt, if there is one.
   End the body there. Do not add a "Generated with" line, a Co-Authored-By
   line or any other note about who or what wrote it.
2. Write "Opened: " and the pull request's URL to result.md.

Never change the code in this step, and never merge or close the pull request.
