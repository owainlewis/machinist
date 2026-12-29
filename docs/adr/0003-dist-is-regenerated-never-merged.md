# 0003: Generated dist artifacts are re-derived, never merged

`internal/controlplane/web/dist/` is committed build output — content-hashed Vite bundles. On
every upstream sync it generates all the textual conflicts (rename/rename, rename/delete,
modify/delete) because both sides regenerate hashed filenames. Those conflicts are never
hand-resolved, and neither side's dist is taken verbatim: resolution is always to take
upstream's dist tree, then rebuild dist from the merged src and commit the rebuild, so the
committed bundles exactly match merged src.

## Considered Options

- **Hand-resolve markers in minified bundles** — unverifiable line by line; rejected.
- **Take one side's dist verbatim** — the built site silently loses the other side's UI changes
  (the fork's opencode UI, or upstream's); rejected.

WORKFLOW.md already mandates rebuilding dist whenever web src changes; this extends the same
principle to conflict resolution.
