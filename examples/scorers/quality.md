---
name: Request fit
harness: codex
sampling_rate: 25
passing_score: 2
labels:
  - {value: missed, score: 0}
  - {value: partial, score: 1}
  - {value: met, score: 2}
---
Compare the original request with the completed diff.
Choose missed for a forbidden change or a wholly missed request,
met for full coverage with regression tests, otherwise partial.
Explain the choice in one plain-text sentence.
