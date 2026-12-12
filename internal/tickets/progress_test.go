package tickets

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/protocol"
)

func outputEvent(sequence int64, stream string, data []byte) json.RawMessage {
	body, _ := json.Marshal(protocol.RunEvent{
		Sequence: sequence,
		Type:     "process.output",
		Stream:   stream,
		Encoding: "base64",
		Data:     base64.StdEncoding.EncodeToString(data),
	})
	return body
}

func stepStartedEvent(sequence int64, name, at string) json.RawMessage {
	body, _ := json.Marshal(protocol.RunEvent{
		Sequence: sequence,
		Type:     "step.started",
		Message:  "name=" + name,
		Time:     at,
	})
	return body
}

func assertPostgresSafeText(t *testing.T, label, value string) {
	t.Helper()
	if !utf8.ValidString(value) {
		t.Fatalf("%s is not valid UTF-8: %x", label, []byte(value))
	}
	if strings.IndexByte(value, 0) >= 0 {
		t.Fatalf("%s contains NUL byte: %q", label, value)
	}
}

func assertStoredRunProgressSafe(t *testing.T, store *Store, runID string) (step, startedAt, action, partial string) {
	t.Helper()
	var started sql.NullString
	err := store.q().QueryRowContext(
		t.Context(),
		`SELECT step, step_started_at, action, partial FROM run_progress WHERE run=?`,
		runID,
	).Scan(&step, &started, &action, &partial)
	if err != nil {
		t.Fatalf("query run_progress: %v", err)
	}
	startedAt = started.String
	assertPostgresSafeText(t, "run_progress.step", step)
	assertPostgresSafeText(t, "run_progress.step_started_at", startedAt)
	assertPostgresSafeText(t, "run_progress.action", action)
	assertPostgresSafeText(t, "run_progress.partial", partial)
	return step, startedAt, action, partial
}

func TestIngestRunEventsSplitUTF8ActionAcrossBatches(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	claim := claimRun(t, store, createTicket(t, store, "progress:split-utf8"))
	runID := claim.Run.ID

	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		stepStartedEvent(1, "work", "2026-11-10T09:00:00Z"),
	}); err != nil {
		t.Fatalf("step.started: %v", err)
	}

	// Split the 3-byte action prefix ▸ (0xe2 0x96 0xb8) across separate batches.
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(2, "stdout", []byte{0xe2, 0x96}),
	}); err != nil {
		t.Fatalf("batch 1 (split ▸ prefix): %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)

	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(3, "stdout", []byte{0xb8, ' ', 'R', 'u', 'n', ' ', 'c', 'a', 'f', 0xc3}),
	}); err != nil {
		t.Fatalf("batch 2 (complete ▸, split é): %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)

	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(4, "stdout", []byte{0xa9, ' ', 0xe2, 0x80}),
	}); err != nil {
		t.Fatalf("batch 3 (complete é, split —): %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)

	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(5, "stdout", []byte{0x94, ' ', 0xf0, 0x9f}),
	}); err != nil {
		t.Fatalf("batch 4 (complete —, split 4-byte emoji): %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)

	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(6, "stdout", []byte{0x9a, 0x80, '\n'}),
	}); err != nil {
		t.Fatalf("batch 5 (complete emoji and newline): %v", err)
	}
	_, _, _, partial := assertStoredRunProgressSafe(t, store, runID)
	if partial != "" {
		t.Fatalf("partial after newline = %q, want empty", partial)
	}

	got, err := store.RunProgress(ctx, runID)
	if err != nil {
		t.Fatalf("RunProgress: %v", err)
	}
	wantAction := "Run café — 🚀"
	if got.Step != "work" || got.Action != wantAction {
		t.Fatalf("RunProgress = %+v, want Step=%q Action=%q", got, "work", wantAction)
	}

	// Split ▸ one byte per batch across 3 batches.
	for i, b := range []byte{0xe2, 0x96, 0xb8} {
		if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
			outputEvent(int64(7+i), "stdout", []byte{b}),
		}); err != nil {
			t.Fatalf("1-byte batch %d: %v", i, err)
		}
		assertStoredRunProgressSafe(t, store, runID)
	}
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(10, "stdout", []byte(" Edit internal/tickets/progress.go\n")),
	}); err != nil {
		t.Fatalf("finish 1-byte split action: %v", err)
	}
	got, err = store.RunProgress(ctx, runID)
	if err != nil {
		t.Fatalf("RunProgress after 1-byte split: %v", err)
	}
	if got.Action != "Edit internal/tickets/progress.go" {
		t.Fatalf("Action = %q, want %q", got.Action, "Edit internal/tickets/progress.go")
	}
}

func TestIngestRunEventsNULAndInvalidUTF8Safety(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	claim := claimRun(t, store, createTicket(t, store, "progress:nul-invalid-utf8"))
	runID := claim.Run.ID

	// step.started containing NUL bytes in step name and timestamp must succeed and sanitize.
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		stepStartedEvent(1, "build\x00step", "2026-11-10T09:00:00Z\x00"),
	}); err != nil {
		t.Fatalf("step.started with NUL: %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)
	got, err := store.RunProgress(ctx, runID)
	if err != nil {
		t.Fatalf("RunProgress after step.started: %v", err)
	}
	assertPostgresSafeText(t, "RunProgress.Step", got.Step)
	assertPostgresSafeText(t, "RunProgress.Action", got.Action)
	if got.Step != "buildstep" {
		t.Fatalf("Step = %q, want %q", got.Step, "buildstep")
	}

	// Valid action followed by NUL-tainted action and binary/invalid UTF-8 partial.
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(2, "stdout", []byte("▸ Read go.mod\n")),
	}); err != nil {
		t.Fatalf("valid action: %v", err)
	}
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(3, "stdout", []byte("▸ Run cmd\x00arg\npartial\x00\xff\xfe")),
	}); err != nil {
		t.Fatalf("NUL action + invalid UTF-8 partial: %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)

	got, err = store.RunProgress(ctx, runID)
	if err != nil {
		t.Fatalf("RunProgress after NUL action: %v", err)
	}
	assertPostgresSafeText(t, "RunProgress.Step", got.Step)
	assertPostgresSafeText(t, "RunProgress.Action", got.Action)
	if got.Action != "Read go.mod" {
		t.Fatalf("Action = %q, want prior valid action %q", got.Action, "Read go.mod")
	}

	// Complete the binary partial line, add an invalid-UTF-8 action line, and follow with a valid action.
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(4, "stdout", []byte("\x00more\x80\n▸ Bad \xff\xfe action\n▸ Run go test ./...\n")),
	}); err != nil {
		t.Fatalf("completed binary lines + valid action: %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)
	got, err = store.RunProgress(ctx, runID)
	if err != nil {
		t.Fatalf("RunProgress after recovery: %v", err)
	}
	if got.Action != "Run go test ./..." {
		t.Fatalf("Action = %q, want %q", got.Action, "Run go test ./...")
	}

	// Ensure a standalone NUL action on a fresh step never produces a NUL byte in RunProgress.
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		stepStartedEvent(5, "verify", "2026-11-10T09:05:00Z"),
		outputEvent(6, "stdout", []byte("▸ Run cmd\x00arg\npartial\x00\xff\xfe")),
	}); err != nil {
		t.Fatalf("fresh step NUL repro: %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)
	got, err = store.RunProgress(ctx, runID)
	if err != nil {
		t.Fatalf("RunProgress fresh step NUL repro: %v", err)
	}
	assertPostgresSafeText(t, "RunProgress.Step", got.Step)
	assertPostgresSafeText(t, "RunProgress.Action", got.Action)
	if got.Action != "" {
		t.Fatalf("Action = %q, want empty", got.Action)
	}
}

func TestIngestRunEventsPartialAndActionBounds(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	claim := claimRun(t, store, createTicket(t, store, "progress:bounds"))
	runID := claim.Run.ID

	// Oversized partial (including binary bytes) must reset partial rather than grow unboundedly.
	oversized := make([]byte, maxPartial+128)
	for i := range oversized {
		oversized[i] = byte(i % 256)
		if oversized[i] == '\n' {
			oversized[i] = 'x'
		}
	}
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(1, "stdout", oversized),
	}); err != nil {
		t.Fatalf("oversized binary partial: %v", err)
	}
	_, _, _, partial := assertStoredRunProgressSafe(t, store, runID)
	if partial != "" {
		t.Fatalf("oversized partial persisted %d bytes, want empty", len(partial))
	}

	// Partial at exact maxPartial boundary is kept and bounded.
	exact := make([]byte, maxPartial)
	for i := range exact {
		exact[i] = 'a'
	}
	exact[maxPartial-1] = 0xff
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(2, "stdout", exact),
	}); err != nil {
		t.Fatalf("exact maxPartial binary: %v", err)
	}
	_, _, _, partial = assertStoredRunProgressSafe(t, store, runID)
	if partial == "" {
		t.Fatal("exact maxPartial unexpectedly cleared")
	}

	// One more byte without newline pushes it over maxPartial and clears it.
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(3, "stdout", []byte("b")),
	}); err != nil {
		t.Fatalf("overflow maxPartial by 1 byte: %v", err)
	}
	_, _, _, partial = assertStoredRunProgressSafe(t, store, runID)
	if partial != "" {
		t.Fatalf("overflowed partial persisted %d bytes, want empty", len(partial))
	}

	// Long multi-byte UTF-8 action line is bounded to maxAction runes and stays valid UTF-8.
	longAction := "▸ " + strings.Repeat("é", maxAction+50) + "\n"
	if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
		outputEvent(4, "stdout", []byte(longAction)),
	}); err != nil {
		t.Fatalf("long UTF-8 action: %v", err)
	}
	assertStoredRunProgressSafe(t, store, runID)
	got, err := store.RunProgress(ctx, runID)
	if err != nil {
		t.Fatalf("RunProgress long action: %v", err)
	}
	assertPostgresSafeText(t, "long action", got.Action)
	if runeCount := utf8.RuneCountInString(got.Action); runeCount != maxAction {
		t.Fatalf("Action rune count = %d, want %d", runeCount, maxAction)
	}
	if !strings.HasSuffix(got.Action, "…") {
		t.Fatalf("Action = %q, want ellipsis suffix", got.Action)
	}
}

func TestIngestRunEventsLegacyRunProgressCompatibility(t *testing.T) {
	ctx := t.Context()

	t.Run("in-flight plain-text partial from prior version continues seamlessly", func(t *testing.T) {
		store := openStore(t)
		claim := claimRun(t, store, createTicket(t, store, "progress:legacy-partial"))
		runID := claim.Run.ID
		// Simulate a row written before this change with plain-text partial.
		if _, err := store.q().ExecContext(
			ctx,
			`INSERT INTO run_progress(run,step,step_started_at,action,partial) VALUES(?,?,?,?,?)`,
			runID, "work", "2026-11-10T09:00:00Z", "Read go.mod", "▸ Edit internal/",
		); err != nil {
			t.Fatalf("seed legacy run_progress: %v", err)
		}

		if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
			outputEvent(1, "stdout", []byte("tickets/progress.go\n")),
		}); err != nil {
			t.Fatalf("IngestRunEvents after legacy partial: %v", err)
		}
		assertStoredRunProgressSafe(t, store, runID)
		got, err := store.RunProgress(ctx, runID)
		if err != nil {
			t.Fatalf("RunProgress: %v", err)
		}
		if got.Step != "work" || got.Action != "Edit internal/tickets/progress.go" {
			t.Fatalf("RunProgress = %+v, want Step=%q Action=%q", got, "work", "Edit internal/tickets/progress.go")
		}
	})

	t.Run("legacy base64 text remains literal", func(t *testing.T) {
		const legacy = "base64:SGVsbG8="
		if got := string(decodePartial(legacy)); got != legacy {
			t.Fatalf("legacy partial decoded as %q, want %q", got, legacy)
		}
	})

	t.Run("literal base64 prefix on stdout does not confuse partial decoding", func(t *testing.T) {
		store := openStore(t)
		claim := claimRun(t, store, createTicket(t, store, "progress:literal-b64"))
		runID := claim.Run.ID
		// Batch 1 outputs a line starting with "base64:" (no newline).
		// Batch 2 appends "▸ Fake\n" on the same line, which must NOT be treated as a new line starting with ▸.
		if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
			outputEvent(1, "stdout", []byte("base64:")),
		}); err != nil {
			t.Fatalf("batch 1: %v", err)
		}
		if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
			outputEvent(2, "stdout", []byte("▸ Fake action\n")),
		}); err != nil {
			t.Fatalf("batch 2: %v", err)
		}
		got, err := store.RunProgress(ctx, runID)
		if err != nil {
			t.Fatalf("RunProgress: %v", err)
		}
		if got.Action != "" {
			t.Fatalf("Action = %q, want empty (▸ was not at start of line)", got.Action)
		}
	})

	t.Run("pre-existing sqlite row with raw NUL and invalid UTF-8 is sanitized on read and rewrite", func(t *testing.T) {
		// Only SQLite can contain this legacy row. Exercise it on every CI job.
		store, err := Open(filepath.Join(t.TempDir(), "legacy.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		ticket := createTicket(t, store, "progress:legacy-sqlite-corrupt")
		claim := claimRun(t, store, ticket)
		runID := claim.Run.ID
		if _, err := store.q().ExecContext(
			ctx,
			`INSERT INTO run_progress(run,step,step_started_at,action,partial) VALUES(?,?,?,?,?)`,
			runID, "work\x00\xff", "2026-11-10T09:00:00Z", "Run cmd\x00\xfe", "raw\x00\xff",
		); err != nil {
			t.Fatalf("seed corrupt sqlite row: %v", err)
		}

		got, err := store.RunProgress(ctx, runID)
		if err != nil {
			t.Fatalf("RunProgress: %v", err)
		}
		assertPostgresSafeText(t, "RunProgress.Step", got.Step)
		assertPostgresSafeText(t, "RunProgress.Action", got.Action)

		step, err := store.CurrentStep(ctx, ticket.ID)
		if err != nil {
			t.Fatalf("CurrentStep: %v", err)
		}
		assertPostgresSafeText(t, "CurrentStep", step)
		steps, err := store.CurrentStepsByTicketIDs(ctx, []string{ticket.ID})
		if err != nil {
			t.Fatal(err)
		}
		if steps[ticket.ID] != step {
			t.Fatalf("batch step = %q, want CurrentStep %q", steps[ticket.ID], step)
		}

		if err := store.RecordRunner(ctx, "runner-1", "local", []string{"claude"}, nil, 1, false); err != nil {
			t.Fatalf("RecordRunner: %v", err)
		}
		runners, _, err := store.Fleet(ctx)
		if err != nil {
			t.Fatalf("Fleet: %v", err)
		}
		if len(runners) != 1 || len(runners[0].Jobs) != 1 {
			t.Fatalf("unexpected fleet: %+v", runners)
		}
		assertPostgresSafeText(t, "Fleet job.Step", runners[0].Jobs[0].Step)
		assertPostgresSafeText(t, "Fleet job.Action", runners[0].Jobs[0].Action)

		// Subsequent output event rewrites the row with PostgreSQL-safe values.
		if _, err := store.IngestRunEvents(ctx, runID, []json.RawMessage{
			outputEvent(1, "stdout", []byte("still-partial\x00\xfe")),
		}); err != nil {
			t.Fatalf("IngestRunEvents after legacy corrupt row: %v", err)
		}
		assertStoredRunProgressSafe(t, store, runID)
	})
}

func TestProgressNoteSanitizesInvalidUTF8InStepStarted(t *testing.T) {
	var p progress
	p.note(protocol.RunEvent{
		Type:    "step.started",
		Message: "name=build\x00\xffstep",
		Time:    "2026-11-10T09:00:00Z\x00\xfe",
	})
	assertPostgresSafeText(t, "progress.step", p.step)
	assertPostgresSafeText(t, "progress.stepStartedAt", p.stepStartedAt)
	if p.step != "build\ufffdstep" {
		t.Fatalf("step = %q, want %q", p.step, "build\ufffdstep")
	}
}
