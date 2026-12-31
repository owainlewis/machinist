package controlplane

import (
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

// Job states of the run API.
const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobWaiting   = "waiting"
	JobDone      = "done"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
)

// mergeReceipt exposes the same stored evidence in the run API and MCP.
type mergeReceipt struct {
	MergeSHA        string     `json:"merge_sha,omitempty"`
	ReviewedHeadSHA string     `json:"reviewed_head_sha,omitempty"`
	ReviewedBaseSHA string     `json:"reviewed_base_sha,omitempty"`
	MainCIURL       string     `json:"main_ci_url,omitempty"`
	MainVerifiedAt  *time.Time `json:"main_verified_at,omitempty"`
}

func receiptFor(ticket tickets.Ticket) mergeReceipt {
	return mergeReceipt{
		MergeSHA:        ticket.MergeSHA,
		ReviewedHeadSHA: ticket.ReviewedHeadSHA,
		ReviewedBaseSHA: ticket.ReviewedBaseSHA,
		MainCIURL:       ticket.MainCIURL,
		MainVerifiedAt:  ticket.MainVerifiedAt,
	}
}

// job is what the run API returns. It hides the ticket model behind it.
type job struct {
	mergeReceipt
	ID string `json:"id"`
	// Key is the key the job was started with. A job from another source shows
	// that source's key.
	Key string `json:"key"`
	// Source is where the job came from: web, api, schedule, or a tracker
	// such as linear. SourceURL links to the original issue or message.
	Source     string            `json:"source"`
	SourceURL  string            `json:"source_url,omitempty"`
	Pipeline   string            `json:"pipeline"`
	Preset     string            `json:"preset"`
	BaseBranch string            `json:"base_branch,omitempty"`
	Harness    string            `json:"harness,omitempty"`
	Model      string            `json:"model,omitempty"`
	Vars       map[string]string `json:"vars"`
	RunsOn     []string          `json:"runs_on,omitempty"`
	Title      string            `json:"title"`
	State      string            `json:"state"`
	// Gate holds the active approval gate while waiting, or the most recent
	// gate decision metadata once decided.
	Gate     *tickets.Gate  `json:"gate,omitempty"`
	ParentID string         `json:"parent_id,omitempty"`
	Children []childJobView `json:"children,omitempty"`
	PRNumber int            `json:"pr_number,omitempty"`
	// PRState is open, merged or closed, once the job has a pull request.
	PRState string `json:"pr_state,omitempty"`
	// MergeGateDecision, MergeGateRisk and MergeGateReason are the merge
	// gate's judgment, once the merge-gate step ran.
	MergeGateDecision string `json:"merge_gate_decision,omitempty"`
	MergeGateRisk     string `json:"merge_gate_risk,omitempty"`
	MergeGateReason   string `json:"merge_gate_reason,omitempty"`
	// CurrentStep is the preset step a running job is on, or empty.
	CurrentStep string `json:"current_step"`
	// Tokens and CostUSD add up what the job's ended runs reported. CostUSD is
	// null until a run reports a cost.
	Tokens    int64                       `json:"tokens"`
	CostUSD   *float64                    `json:"cost_usd"`
	Scores    []tickets.ScorerObservation `json:"scores,omitempty"`
	CreatedBy string                      `json:"created_by"`
	CreatedAt time.Time                   `json:"created_at"`
	UpdatedAt time.Time                   `json:"updated_at"`
}

// jobState is shared by the alpha run API and MCP.
func jobState(ticket tickets.Ticket, runs []tickets.Run) string {
	switch ticket.State {
	case tickets.StateWorking:
		for _, run := range runs {
			if run.Status == tickets.RunRunning {
				return JobRunning
			}
		}
		return JobQueued
	case tickets.StateWaiting:
		return JobWaiting
	case tickets.StatePRReady:
		if isWaitingForCI(ticket) {
			return mcpJobWaitingForCI
		}
		return mcpJobNeedsYou
	case tickets.StateVerifying:
		return tickets.StateVerifying
	case tickets.StateDone:
		return JobDone
	case tickets.StateCancelled:
		return JobCancelled
	default:
		return JobFailed
	}
}

func (s *Server) buildJob(ticket tickets.Ticket, runs []tickets.Run, key, currentStep string) job {
	if ticket.Source == "run" {
		key = strings.TrimPrefix(key, "run:")
	}
	vars := make(map[string]string, len(ticket.Vars)+1)
	maps.Copy(vars, ticket.Vars)
	vars["repo"] = ticket.Repo
	view := job{
		mergeReceipt:      receiptFor(ticket),
		ID:                ticket.ID,
		Key:               key,
		Source:            ticket.Origin,
		SourceURL:         ticket.SourceURL,
		Pipeline:          ticket.Agent,
		Preset:            ticket.Agent,
		BaseBranch:        ticket.BaseBranch,
		Harness:           ticket.Harness,
		Model:             ticket.Model,
		Vars:              vars,
		RunsOn:            effectiveRunsOnFrom(s.factoryForTicket(ticket), ticket),
		Title:             ticket.Title,
		State:             jobState(ticket, runs),
		CurrentStep:       currentStep,
		Gate:              ticket.Gate,
		ParentID:          ticket.ParentTicketID,
		PRNumber:          ticket.PRNumber,
		PRState:           ticket.PRState,
		MergeGateDecision: ticket.MergeGateDecision,
		MergeGateRisk:     ticket.MergeGateRisk,
		MergeGateReason:   ticket.MergeGateReason,
		CreatedBy:         ticket.CreatedBy,
		CreatedAt:         ticket.CreatedAt,
		UpdatedAt:         ticket.UpdatedAt,
	}
	for _, run := range runs {
		if run.Tokens != nil {
			view.Tokens += *run.Tokens
		}
		if run.Cost != nil {
			total := *run.Cost
			if view.CostUSD != nil {
				total += *view.CostUSD
			}
			view.CostUSD = &total
		}
	}
	return view
}

func (s *Server) job(r *http.Request, ticket tickets.Ticket) (job, error) {
	runs, err := s.store.Runs(r.Context(), ticket.ID)
	if err != nil {
		return job{}, err
	}
	key, err := s.store.RequestKey(r.Context(), ticket.ID)
	if err != nil {
		return job{}, err
	}
	var currentStep string
	if jobState(ticket, runs) == JobRunning {
		if currentStep, err = s.store.CurrentStep(r.Context(), ticket.ID); err != nil {
			return job{}, err
		}
	}
	return s.buildJob(ticket, runs, key, currentStep), nil
}

func (s *Server) writeJob(w http.ResponseWriter, r *http.Request, status int, ticket tickets.Ticket) {
	view, err := s.job(r, ticket)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	writeJSON(w, status, view)
}

func (s *Server) runJob(w http.ResponseWriter, r *http.Request, tokenName string) {
	var request sources.RunRequest
	if !decodeJSON(w, r, maxRequestBytes, &request) {
		return
	}
	request.Origin = requestOrigin(r)
	ticket, created, err := s.intake.Run(r.Context(), request, tokenName)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
		actorID, actorName := s.actorInfo(r, tokenName)
		s.audit(r, "job.started", actorID, actorName, ticket.ID, "succeeded")
	}
	s.writeJob(w, r, status, ticket)
}

// requestOrigin is web for a request signed in with the web app's session
// cookie, and api for one that sends its token in the Authorization header.
func requestOrigin(r *http.Request) string {
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return tickets.OriginAPI
	}
	return tickets.OriginWeb
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request, _ string) {
	ctx := r.Context()
	query := r.URL.Query()
	found, err := s.store.ListTickets(ctx, tickets.TicketFilter{Repo: query.Get("repo"), Source: query.Get("source")})
	if err != nil {
		writeTicketError(w, err)
		return
	}
	ids := make([]string, len(found))
	for i, ticket := range found {
		ids[i] = ticket.ID
	}
	runsByTicket, err := s.store.RunsByTicketIDs(ctx, ids)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	keysByTicket, err := s.store.RequestKeysByTicketIDs(ctx, ids)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	var runningIDs []string
	for _, ticket := range found {
		if jobState(ticket, runsByTicket[ticket.ID]) == JobRunning {
			runningIDs = append(runningIDs, ticket.ID)
		}
	}
	stepsByTicket, err := s.store.CurrentStepsByTicketIDs(ctx, runningIDs)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	jobs := make([]job, 0, len(found))
	for _, ticket := range found {
		jobs = append(jobs, s.buildJob(ticket, runsByTicket[ticket.ID], keysByTicket[ticket.ID], stepsByTicket[ticket.ID]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request, _ string) {
	ticket, err := s.store.Ticket(r.Context(), r.PathValue("id"))
	if err != nil {
		writeTicketError(w, err)
		return
	}
	view, err := s.job(r, ticket)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	if view.Children, err = s.childJobViews(r.Context(), ticket.ID, jobState); err != nil {
		writeTicketError(w, err)
		return
	}
	if scores, err := s.store.ScorerObservationsForTicket(r.Context(), ticket.ID); err == nil && len(scores) > 0 {
		view.Scores = scores
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) rerunJob(w http.ResponseWriter, r *http.Request, tokenName string) {
	ticket, ok := s.rerunTicketWithBody(w, r, r.PathValue("id"), tokenName)
	if !ok {
		return
	}
	if s.engine != nil {
		s.engine.UnpinBefore(ticket.ID, ticket.UpdatedAt)
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "job.rerun", actorID, actorName, ticket.ID, "succeeded")
	s.writeJob(w, r, http.StatusOK, ticket)
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request, tokenName string) {
	ticket, err := s.store.Cancel(r.Context(), r.PathValue("id"), tokenName)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	if s.engine != nil {
		s.engine.UnpinThrough(ticket.ID, ticket.UpdatedAt)
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "job.cancelled", actorID, actorName, ticket.ID, "succeeded")
	s.writeJob(w, r, http.StatusOK, ticket)
}

func (s *Server) approveJob(w http.ResponseWriter, r *http.Request, tokenName string) {
	reason, ok := decodeGateReason(w, r)
	if !ok {
		return
	}
	ticket, err := s.approveGate(r.Context(), r.PathValue("id"), tokenName, reason)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "gate.approved", actorID, actorName, ticket.ID, "succeeded")
	s.writeJob(w, r, http.StatusOK, ticket)
}

func (s *Server) denyJob(w http.ResponseWriter, r *http.Request, tokenName string) {
	reason, ok := decodeGateReason(w, r)
	if !ok {
		return
	}
	ticket, err := s.denyGate(r.Context(), r.PathValue("id"), tokenName, reason)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "gate.denied", actorID, actorName, ticket.ID, "succeeded")
	s.writeJob(w, r, http.StatusOK, ticket)
}

func (s *Server) deleteJob(w http.ResponseWriter, r *http.Request, tokenName string) {
	s.deleteTicket(w, r, tokenName)
}
