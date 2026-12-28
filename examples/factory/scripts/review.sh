#!/bin/sh
# Review the change. A review.json left by an earlier step is removed first,
# so only this review's verdict counts, and the step fails if it writes none.
set -e
rm -f "$MACHINIST_DIR/review.json"
# The commit under review, so only that commit is marked as reviewed.
git rev-parse HEAD > "$MACHINIST_DIR/reviewed-head"
machinist agent review
machinist verdict
