package tickets

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
)

func TestEventStepNameAndRunProgressQueries(t *testing.T) {
	cases := []struct {
		event protocol.RunEvent
		want  string
		ok    bool
	}{
		{protocol.RunEvent{Type: "step.started", Message: "name=code"}, "code", true},
		{protocol.RunEvent{Type: "step.started", Message: "name="}, "step", true},
		{protocol.RunEvent{Type: "step.started", Message: "other"}, "step", true},
		{protocol.RunEvent{Type: "stage.started", Message: "name=review kind=agent"}, "review", true},
		{protocol.RunEvent{Type: "stage.started", Message: "name= kind=agent"}, "stage", true},
		{protocol.RunEvent{Type: "stage.started", Message: "plain"}, "stage", true},
		{protocol.RunEvent{Type: "process.output", Message: "name=code"}, "", false},
	}
	for _, tc := range cases {
		got, ok := EventStepName(tc.event)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("EventStepName(%+v) = (%q, %v), want (%q, %v)", tc.event, got, ok, tc.want, tc.ok)
		}
	}

	ctx := t.Context()
	store := openStore(t)
	ticket := createTicket(t, store, "prog:1")
	if _, err := store.QueueRun(ctx, ticket.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimRun(ctx, "runner-1", []string{"claude"}, time.Now().Add(time.Hour), nil)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimRun: %v", err)
	}
	runID := claimed.Run.ID

	// No progress recorded yet returns zero value.
	empty, err := store.RunProgress(ctx, runID)
	if err != nil || empty.Step != "" || empty.StepStartedAt != nil || empty.Action != "" {
		t.Fatalf("empty RunProgress = (%+v, %v)", empty, err)
	}
	if step, err := store.RunStepAt(ctx, runID, 0); err != nil || step != "" {
		t.Fatalf("RunStepAt(0) = (%q, %v)", step, err)
	}

	longAction := harness.ActionPrefix + strings.Repeat("x", maxAction+20) + "\r\n"
	mustMarshal := func(e protocol.RunEvent) json.RawMessage {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	events := []json.RawMessage{
		mustMarshal(protocol.RunEvent{Sequence: 1, Type: "stage.started", Time: "2026-04-15T12:00:00Z", Message: "name=checkout kind=shell"}),
		mustMarshal(protocol.RunEvent{Sequence: 2, Type: "step.started", Time: "2026-04-15T12:00:05Z", Message: "name=code"}),
		mustMarshal(protocol.RunEvent{Sequence: 3, Type: "process.output", Encoding: "base64", Stream: "stdout", Data: base64.StdEncoding.EncodeToString([]byte(longAction))}),
		mustMarshal(protocol.RunEvent{Sequence: 4, Type: "process.output", Encoding: "base64", Stream: "stdout", Data: "!!!not-base64!!!"}),
		mustMarshal(protocol.RunEvent{Sequence: 5, Type: "step.started", Time: "2026-04-15T12:01:00Z", Message: "name=verify"}),
		mustMarshal(protocol.RunEvent{Sequence: 6, Type: "process.output", Encoding: "base64", Stream: "stdout", Data: base64.StdEncoding.EncodeToString([]byte(harness.ActionPrefix + "running tests\n"))}),
	}
	if _, err := store.IngestRunEvents(ctx, runID, events); err != nil {
		t.Fatalf("IngestRunEvents: %v", err)
	}

	gotProg, err := store.RunProgress(ctx, runID)
	if err != nil {
		t.Fatalf("RunProgress: %v", err)
	}
	if gotProg.Step != "verify" || gotProg.Action != "running tests" || gotProg.StepStartedAt == nil {
		t.Fatalf("RunProgress = %+v", gotProg)
	}

	// Verify action truncation via progress.note directly.
	var p progress
	p.note(protocol.RunEvent{Type: "process.output", Encoding: "base64", Stream: "stdout", Data: base64.StdEncoding.EncodeToString([]byte(longAction))})
	if len([]rune(p.action)) != maxAction || !strings.HasSuffix(p.action, "…") {
		t.Fatalf("truncated action len=%d value=%q", len([]rune(p.action)), p.action)
	}

	steps, err := store.RunStartedSteps(ctx, runID)
	if err != nil {
		t.Fatalf("RunStartedSteps: %v", err)
	}
	wantSteps := []string{"checkout", "code", "verify"}
	if strings.Join(steps, ",") != strings.Join(wantSteps, ",") {
		t.Fatalf("RunStartedSteps = %v, want %v", steps, wantSteps)
	}

	if got, err := store.RunStepAt(ctx, runID, 1); err != nil || got != "checkout" {
		t.Fatalf("RunStepAt(1) = (%q, %v), want checkout", got, err)
	}
	if got, err := store.RunStepAt(ctx, runID, 3); err != nil || got != "code" {
		t.Fatalf("RunStepAt(3) = (%q, %v), want code", got, err)
	}
	if got, err := store.RunStepAt(ctx, runID, 6); err != nil || got != "verify" {
		t.Fatalf("RunStepAt(6) = (%q, %v), want verify", got, err)
	}

	// Legacy rows inserted prior to event_type (event_type='') remain queryable.
	legacyRun := "run_legacy_events_0001"
	for _, row := range []struct {
		seq  int64
		body string
	}{
		{1, `{"sequence":1,"type":"step.started","message":"name=legacy-init"}`},
		{2, `{"sequence":2,"type":"process.output","encoding":"base64","data":"aGkK"}`},
		{3, `{"sequence":3,"type":"stage.started","message":"name=legacy-ship kind=shell"}`},
	} {
		if _, err := store.q().ExecContext(ctx, `INSERT INTO run_activity_events(run,sequence,body,event_type) VALUES(?,?,?,?)`, legacyRun, row.seq, row.body, ""); err != nil {
			t.Fatalf("insert legacy row: %v", err)
		}
	}
	legacySteps, err := store.RunStartedSteps(ctx, legacyRun)
	if err != nil || strings.Join(legacySteps, ",") != "legacy-init,legacy-ship" {
		t.Fatalf("legacy RunStartedSteps = (%v, %v)", legacySteps, err)
	}
	if got, err := store.RunStepAt(ctx, legacyRun, 2); err != nil || got != "legacy-init" {
		t.Fatalf("legacy RunStepAt(2) = (%q, %v)", got, err)
	}
}

func TestTrackerJobsAndMarkReported(t *testing.T) {
	ctx := t.Context()
	store := openStore(t)

	// Empty initially.
	if jobs, err := store.TrackerJobs(ctx, "linear"); err != nil || len(jobs) != 0 {
		t.Fatalf("empty TrackerJobs = (%v, %v)", jobs, err)
	}

	// Working ticket from linear.
	working, _, err := store.CreateTicket(ctx, NewTicket{
		Source:    "linear",
		SourceKey: "LIN-1",
		Repo:      "owner/repo",
		Title:     "Fix bug",
		Body:      "details",
		Agent:     "default",
		CreatedBy: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Done ticket without PR (needs ReportFinished).
	finished, _, err := store.CreateTicket(ctx, NewTicket{
		Source:    "linear",
		SourceKey: "LIN-2",
		Repo:      "owner/repo",
		Title:     "Audit",
		Body:      "details",
		Agent:     "default",
		CreatedBy: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Apply(ctx, finished.ID, StateWorking, Transition{State: StateDone}); err != nil {
		t.Fatal(err)
	}
	// Failed ticket (needs ReportFailed).
	failed, _, err := store.CreateTicket(ctx, NewTicket{
		Source:    "linear",
		SourceKey: "LIN-3",
		Repo:      "owner/repo",
		Title:     "Broken",
		Body:      "details",
		Agent:     "default",
		CreatedBy: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Apply(ctx, failed.ID, StateWorking, Transition{State: StateFailed}); err != nil {
		t.Fatal(err)
	}

	if err := store.MarkReported(ctx, working.ID, ReportStarted); err != nil {
		t.Fatal(err)
	}

	jobs, err := store.TrackerJobs(ctx, "linear")
	if err != nil {
		t.Fatalf("TrackerJobs: %v", err)
	}
	if len(jobs) != 3 {
		t.Fatalf("len(TrackerJobs) = %d, want 3: %+v", len(jobs), jobs)
	}
	byID := map[string]TrackerJob{}
	for _, j := range jobs {
		byID[j.TicketID] = j
	}
	if !byID[working.ID].Reported[ReportStarted] || byID[working.ID].SourceKey != "LIN-1" {
		t.Fatalf("working job = %+v", byID[working.ID])
	}

	// Marking finished and failed as reported removes them from TrackerJobs.
	if err := store.MarkReported(ctx, finished.ID, ReportFinished); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkReported(ctx, failed.ID, ReportFailed); err != nil {
		t.Fatal(err)
	}
	jobs, err = store.TrackerJobs(ctx, "linear")
	if err != nil {
		t.Fatalf("TrackerJobs after MarkReported: %v", err)
	}
	if len(jobs) != 1 || jobs[0].TicketID != working.ID {
		t.Fatalf("remaining TrackerJobs = %+v, want only working", jobs)
	}
}

func TestAuthStoreInvitesRoleMappingsAndSessionOwnerRevocation(t *testing.T) {
	if RoleToScope(UserRoleAdmin) != ScopeAll || RoleToScope(UserRoleMember) != ScopeRun || RoleToScope(UserRoleViewer) != ScopeRead || RoleToScope("other") != "" {
		t.Fatal("RoleToScope mapping mismatch")
	}
	if ScopeToUserRole(ScopeAll) != UserRoleAdmin || ScopeToUserRole(ScopeRun) != UserRoleMember || ScopeToUserRole(ScopeRead) != UserRoleViewer || ScopeToUserRole("unknown") != UserRoleViewer {
		t.Fatal("ScopeToUserRole mapping mismatch")
	}
	if sanitizeAvatarURL("https://avatars.githubusercontent.com/u/1") == "" {
		t.Fatal("expected valid https avatar URL to be accepted")
	}
	if sanitizeAvatarURL("javascript:alert(1)") != "" || sanitizeAvatarURL("http://example.com/a.png") != "" {
		t.Fatal("expected non-https avatar URLs to be rejected")
	}

	ctx := t.Context()
	store := openStore(t)
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return now })

	inv, secret, err := store.CreateInvite(ctx, UserRoleMember, "alice", "", "admin")
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	pending, err := store.ListPendingInvites(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != inv.ID {
		t.Fatalf("ListPendingInvites = (%+v, %v)", pending, err)
	}

	// ValidateInviteSecret: empty fails, valid succeeds.
	if _, err := store.ValidateInviteSecret(ctx, "   "); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ValidateInviteSecret(empty) = %v, want ErrNotFound", err)
	}
	gotInv, err := store.ValidateInviteSecret(ctx, secret)
	if err != nil || gotInv.ID != inv.ID {
		t.Fatalf("ValidateInviteSecret = (%+v, %v)", gotInv, err)
	}

	// RegenerateInvite invalidates old secret and issues a valid new one.
	now = now.Add(time.Hour)
	regenInv, newSecret, err := store.RegenerateInvite(ctx, inv.ID)
	if err != nil || newSecret == secret || regenInv.ID != inv.ID {
		t.Fatalf("RegenerateInvite = (%+v, same=%v, %v)", regenInv, newSecret == secret, err)
	}
	if _, err := store.ValidateInviteSecret(ctx, secret); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old invite secret still valid: %v", err)
	}
	if _, err := store.ValidateInviteSecret(ctx, newSecret); err != nil {
		t.Fatalf("new invite secret rejected: %v", err)
	}
	if _, _, err := store.RegenerateInvite(ctx, "inv_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RegenerateInvite(missing) = %v, want ErrNotFound", err)
	}

	// RevokeInvite revokes once, then returns ErrNotFound.
	if err := store.RevokeInvite(ctx, inv.ID); err != nil {
		t.Fatalf("RevokeInvite: %v", err)
	}
	if err := store.RevokeInvite(ctx, inv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second RevokeInvite = %v, want ErrNotFound", err)
	}
	if _, err := store.ValidateInviteSecret(ctx, newSecret); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked invite secret still valid: %v", err)
	}

	// Session revocation scoped to owner (user and token).
	tok, err := store.CreateToken(ctx, "alice-tok", RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := store.Authenticate(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	_, tokSess, err := store.CreateTokenSession(ctx, auth.ID, "ua", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeSessionForOwner(ctx, tokSess.ID, "", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RevokeSessionForOwner(empty) = %v, want ErrNotFound", err)
	}
	if err := store.RevokeSessionForOwner(ctx, tokSess.ID, "", "wrong-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RevokeSessionForOwner(wrong token) = %v, want ErrNotFound", err)
	}
	if err := store.RevokeSessionForOwner(ctx, tokSess.ID, "", auth.ID); err != nil {
		t.Fatalf("RevokeSessionForOwner(token) = %v", err)
	}

	res, err := store.ResolveGitHubLogin(ctx, GitHubProfile{ID: "42", Login: "owner", Name: "Owner"}, "github:owner", "")
	if err != nil {
		t.Fatal(err)
	}
	_, usrSess, err := store.CreateUserSession(ctx, res.User.ID, "ua", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeSessionForOwner(ctx, usrSess.ID, "wrong-user", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RevokeSessionForOwner(wrong user) = %v, want ErrNotFound", err)
	}
	if err := store.RevokeSessionForOwner(ctx, usrSess.ID, res.User.ID, ""); err != nil {
		t.Fatalf("RevokeSessionForOwner(user) = %v", err)
	}
}

func TestStoreCursorLastReportMarkPostedStillShippingAndSanitizeDSN(t *testing.T) {
	ctx := t.Context()
	store := openStore(t)

	// Cursor missing -> set -> update.
	if _, ok, err := store.Cursor(ctx, "github", "owner/repo"); err != nil || ok {
		t.Fatalf("missing Cursor = (ok=%v, err=%v)", ok, err)
	}
	t1 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	if err := store.SetCursor(ctx, "github", "owner/repo", t1); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.Cursor(ctx, "github", "owner/repo")
	if err != nil || !ok || !got.Equal(t1) {
		t.Fatalf("Cursor = (%v, %v, %v), want %v", got, ok, err, t1)
	}
	t2 := t1.Add(time.Minute)
	if err := store.SetCursor(ctx, "github", "owner/repo", t2); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := store.Cursor(ctx, "github", "owner/repo"); err != nil || !ok || !got.Equal(t2) {
		t.Fatalf("updated Cursor = (%v, %v, %v), want %v", got, ok, err, t2)
	}

	// LastReport, UnpostedMessages, and MarkPosted.
	ticket, _, err := store.CreateTicket(ctx, NewTicket{
		Source:      "github",
		SourceKey:   "misc:1",
		Repo:        "owner/repo",
		IssueNumber: 12,
		Title:       "Title",
		Body:        "Do the work",
		Agent:       "default",
		CreatedBy:   "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := store.LastReport(ctx, ticket.ID); err != nil || rep != "" {
		t.Fatalf("empty LastReport = (%q, %v)", rep, err)
	}
	if _, _, err := store.Apply(ctx, ticket.ID, StateWorking, Transition{
		State:    StatePRReady,
		PRNumber: 77,
		Shipping: "queued",
		Report:   "first report",
		Message:  "PR ready",
	}); err != nil {
		t.Fatal(err)
	}
	if rep, err := store.LastReport(ctx, ticket.ID); err != nil || rep != "first report" {
		t.Fatalf("LastReport = (%q, %v), want first report", rep, err)
	}
	msgs, err := store.UnpostedMessages(ctx)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("UnpostedMessages = (%+v, %v), want 2", msgs, err)
	}
	for _, msg := range msgs {
		if err := store.MarkPosted(ctx, msg.EntryID); err != nil {
			t.Fatal(err)
		}
	}
	if msgs, err := store.UnpostedMessages(ctx); err != nil || len(msgs) != 0 {
		t.Fatalf("UnpostedMessages after MarkPosted = (%+v, %v)", msgs, err)
	}

	// StillShipping: missing ticket -> false; current shipping ticket -> true; changed PRStateAt -> false.
	if ok, err := store.StillShipping(ctx, Ticket{ID: "t_missing"}); err != nil || ok {
		t.Fatalf("StillShipping(missing) = (%v, %v)", ok, err)
	}
	loaded, err := store.Ticket(ctx, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.StillShipping(ctx, loaded); err != nil || !ok {
		t.Fatalf("StillShipping(current) = (%v, %v), want true", ok, err)
	}
	stale := loaded
	otherTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	stale.PRStateAt = &otherTime
	if ok, err := store.StillShipping(ctx, stale); err != nil || ok {
		t.Fatalf("StillShipping(stale PRStateAt) = (%v, %v), want false", ok, err)
	}

	// sanitizeDSNError redacts raw DSN in error messages.
	if sanitizeDSNError(nil, "postgres://u:secret@host/db", "postgres://u:***@host/db") != nil {
		t.Fatal("sanitizeDSNError(nil) should return nil")
	}
	raw := "postgres://u:secret@host/db"
	red := "postgres://u:***@host/db"
	sanitized := sanitizeDSNError(errors.New("dial failed for "+raw), raw, red)
	if strings.Contains(sanitized.Error(), "secret") || !strings.Contains(sanitized.Error(), red) {
		t.Fatalf("sanitizeDSNError = %q", sanitized.Error())
	}
	plain := errors.New("connection refused")
	if sanitizeDSNError(plain, raw, red) != plain {
		t.Fatal("unrelated error should pass through unchanged")
	}
}

func TestParseTimeOrZeroAndLedgerMalformedTimestamps(t *testing.T) {
	valid := "2026-05-01T12:00:00Z"
	if got := parseTimeOrZero(valid); got.IsZero() || got.Year() != 2026 {
		t.Fatalf("parseTimeOrZero(valid) = %v", got)
	}
	if got := parseTimeOrZero("not-a-timestamp"); !got.IsZero() {
		t.Fatalf("parseTimeOrZero(invalid) = %v, want zero time", got)
	}
	if got := parseTimeOrZero(""); !got.IsZero() {
		t.Fatalf("parseTimeOrZero(empty) = %v, want zero time", got)
	}

	// Ledger elapsed calculation skips malformed started_at/ended_at instead of panicking.
	ctx := t.Context()
	store := openStore(t)
	ticket := createTicket(t, store, "ledger:malformed")
	if _, err := store.QueueRun(ctx, ticket.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimRun(ctx, "runner-1", []string{"claude"}, time.Now().Add(time.Hour), nil)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimRun: %v", err)
	}
	if _, err := store.q().ExecContext(ctx, `UPDATE runs SET started_at=?, ended_at=? WHERE id=?`, "corrupt-start", "corrupt-end", claimed.Run.ID); err != nil {
		t.Fatal(err)
	}
	figs, err := store.TicketFigures(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("TicketFigures with malformed run timestamps: %v", err)
	}
	if figs.Elapsed != 0 {
		t.Fatalf("Elapsed = %v, want 0", figs.Elapsed)
	}

	// Valid started_at with malformed non-null ended_at is also skipped (not counted as still running).
	if _, err := store.q().ExecContext(ctx, `UPDATE runs SET started_at=?, ended_at=? WHERE id=?`, "2026-05-01T12:00:00Z", "corrupt-end", claimed.Run.ID); err != nil {
		t.Fatal(err)
	}
	figs, err = store.TicketFigures(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("TicketFigures with malformed ended_at: %v", err)
	}
	if figs.Elapsed != 0 {
		t.Fatalf("Elapsed with malformed ended_at = %v, want 0", figs.Elapsed)
	}
}
