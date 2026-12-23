package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

func (s *Server) runSchedule(ctx context.Context) {
	defer func() {
		s.reloadMu.Lock()
		s.schedulerLease = nil
		s.reloadMu.Unlock()
	}()
	s.schedule.Run(ctx)
}

// The scheduler runs only while holding the leadership lease. Serialize its
// first reconciliation with reload, and retry transient errors on the next tick.
func (s *Server) startObservation(ctx context.Context) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	if s.schedulerLease != nil && s.schedulerLease.Err() == nil {
		return nil
	}
	if err := s.store.ConfigureWorkstreams(ctx, s.state().config.Workstreams); err != nil {
		return err
	}
	s.schedulerLease = ctx
	return nil
}

func (s *Server) stopScan(name string) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if cancel := s.scans[name]; cancel != nil {
		cancel()
	}
}

var errObservationAuth = errors.New("GitHub observation credentials unavailable")

func (s *Server) readQueue(ctx context.Context, w config.Workstream, claim string) ([]ghclient.QueueItem, error) {
	if err := s.store.CheckScan(ctx, w, claim); err != nil {
		return nil, err
	}
	if s.observeQueue != nil {
		return s.observeQueue(ctx, w.Repo)
	}
	var token string
	if configured := s.state().app; configured != nil {
		app, ok := configured.(interface {
			ObservationToken(context.Context, string) (string, error)
		})
		if !ok {
			return nil, errObservationAuth
		}
		var err error
		token, err = app.ObservationToken(ctx, w.Repo)
		if err != nil {
			if ghclient.IsRateLimit(err) {
				return nil, err
			}
			return nil, errObservationAuth
		}
	} else {
		token = strings.TrimSpace(os.Getenv(config.GitHubTokenEnv))
		if token == "" {
			token = strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
		}
	}
	if token == "" {
		return nil, errObservationAuth
	}
	client := ghclient.New().WithToken(func(ctx context.Context, repo string) (string, error) {
		if repo != w.Repo {
			return "", tickets.ErrStreamChanged
		}
		if err := s.store.CheckScan(ctx, w, claim); err != nil {
			return "", err
		}
		return token, nil
	})
	return client.OpenQueue(ctx, w.Repo)
}

func (s *Server) streamDefinition(name string) (config.Workstream, bool) {
	for _, w := range s.state().config.Workstreams {
		if w.Name == name {
			return w, true
		}
	}
	return config.Workstream{}, false
}

// The existing leader scheduler coalesces ticks. Limit simultaneous repository
// reads and let expired claims be reclaimed after a leader transition.
func (s *Server) observeDue(ctx context.Context) {
	if err := s.startObservation(ctx); err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(s.log, "machinist: configure workstreams: %v\n", err)
		}
		return
	}
	defs := s.state().config.Workstreams
	if len(defs) == 0 {
		return
	}
	var workers sync.WaitGroup
	jobs := make(chan config.Workstream)
	for range min(4, len(defs)) {
		workers.Go(func() {
			for w := range jobs {
				err := s.observeOne(ctx, w)
				if err == nil && w.Investigator != "" {
					err = s.store.AdmitInvestigations(ctx, w)
				}
				if err != nil && ctx.Err() == nil && !errors.Is(err, tickets.ErrStreamChanged) {
					fmt.Fprintf(s.log, "machinist: workstream %s: %v\n", w.Name, err)
				}
			}
		})
	}
	defer workers.Wait()
	defer close(jobs)
	for _, w := range defs {
		select {
		case <-ctx.Done():
			return
		case jobs <- w:
		}
	}
}

func (s *Server) observeOne(ctx context.Context, w config.Workstream) error {
	active, ok := s.streamDefinition(w.Name)
	if !ok || active != w {
		return tickets.ErrStreamChanged
	}
	token, err := s.store.ClaimScan(ctx, w)
	if err != nil || token == "" {
		return err
	}
	read, cancel := context.WithTimeout(ctx, tickets.ScanTimeout-10*time.Second)
	s.scanMu.Lock()
	if s.scans == nil {
		s.scans = make(map[string]context.CancelFunc)
	}
	s.scans[w.Name] = cancel
	s.scanMu.Unlock()
	defer func() { cancel(); s.scanMu.Lock(); delete(s.scans, w.Name); s.scanMu.Unlock() }()
	if active, ok := s.streamDefinition(w.Name); !ok || active != w {
		return tickets.ErrStreamChanged
	}
	items, err := s.readQueue(read, w, token)
	var acceptance *tickets.Proof
	if err == nil && w.Finite() {
		acceptance, err = s.checkAcceptance(read, w, token)
	}
	if err == nil && w.Mode == "maintain" && w.Delivery.Enabled() {
		err = s.reconcileDelivery(read, w, token)
	}
	if err == nil && w.Mode == "maintain" && w.Regression.Valid() {
		err = s.maintainRegression(read, w, token, items)
	}
	if err == nil && w.Mode == "maintain" {
		// The lease reserves ten seconds for finalization. Historical metrics
		// must not use that time or invalidate current queue evidence.
		check, stop := context.WithTimeout(read, 8*time.Second)
		if qualityErr := s.measureQuality(check, w, token); qualityErr != nil && read.Err() == nil {
			fmt.Fprintf(s.log, "machinist: workstream %s: historical evidence unavailable\n", w.Name)
		}
		stop()
	}
	if errors.Is(read.Err(), context.Canceled) || errors.Is(err, tickets.ErrStreamChanged) {
		return tickets.ErrStreamChanged
	}
	var ghErr *ghclient.Error
	errors.As(err, &ghErr)
	failure := ""
	// Do not persist raw gh errors, provider responses or authentication details.
	switch {
	case errors.Is(err, errObservationAuth) || (ghErr != nil && ghErr.Kind == ghclient.ErrorAuth):
		failure = "GitHub authentication failed. Check repository access and App permissions"
	case errors.Is(err, context.DeadlineExceeded) || (ghErr != nil && ghErr.Kind == ghclient.ErrorTimeout):
		failure = "GitHub read timed out. Check connectivity and queue size"
	case ghclient.IsRateLimit(err):
		failure = "GitHub rate limit reached"
	case errors.Is(err, errDeliveryUnavailable):
		failure = "GitHub delivery evidence temporarily unavailable"
	case errors.Is(err, tickets.ErrDeliveryHeld):
		failure = "Unable to confirm a pending pull request action"
	case errors.Is(err, errRegression) && w.Finite():
		failure = "Acceptance evidence unavailable. Check the workflow and GitHub App permissions"
	case errors.Is(err, errRegression):
		failure = "Regression evidence unavailable or action unconfirmed. Check workflow, App permissions and issue history"
	case errors.Is(err, ghclient.ErrIncompleteQueue):
		failure = "Incomplete GitHub queue"
	case err != nil:
		failure = "GitHub queue unavailable. Check gh and repository access"
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	if active, ok := s.streamDefinition(w.Name); !ok || active != w {
		return tickets.ErrStreamChanged
	}
	if err := s.store.FinishObservation(ctx, w, token, items, failure, acceptance); err != nil {
		return err
	}
	// A pause on another replica fences the scan without cancelling this
	// context. Report only failures that were accepted into scan history.
	if failure != "" {
		fmt.Fprintf(s.log, "machinist: workstream %s: %s. Will retry on schedule\n", w.Name, failure)
	}
	return nil
}

func (s *Server) listWorkstreams(w http.ResponseWriter, r *http.Request, _ string) {
	defs := s.state().config.Workstreams
	managed, err := s.store.ManagedStreams(r.Context(), "")
	if err != nil {
		writeTicketError(w, err)
		return
	}
	result := make([]any, 0, len(defs)+len(managed))
	for _, stream := range managed {
		result = append(result, stream)
	}
	for _, def := range defs {
		view, err := s.store.Workstream(r.Context(), def, false)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusServiceUnavailable, errors.New("waiting for the active scheduler to load workstreams"))
			return
		}
		if err != nil {
			writeTicketError(w, err)
			return
		}
		result = append(result, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{"workstreams": result, "management": true})
}

func (s *Server) readWorkstream(w http.ResponseWriter, r *http.Request, _ string) {
	if name := r.PathValue("name"); strings.HasPrefix(name, "ws.") {
		streams, err := s.store.ManagedStreams(r.Context(), name)
		if err != nil {
			writeTicketError(w, err)
			return
		}
		if len(streams) == 0 {
			writeTicketError(w, tickets.ErrNotFound)
			return
		}
		writeJSON(w, http.StatusOK, streams[0])
		return
	}
	def, ok := s.streamDefinition(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	view, err := s.store.Workstream(r.Context(), def, true)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusServiceUnavailable, errors.New("waiting for the active scheduler to load this workstream"))
		return
	}
	if err != nil {
		writeTicketError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) controlWorkstream(w http.ResponseWriter, r *http.Request, actor string) {
	if strings.HasPrefix(r.PathValue("name"), "ws.") {
		if r.PathValue("action") == "automations" {
			s.createAutomation(w, r, actor)
			return
		}
		s.manageWorkstream(w, r, actor)
		return
	}
	def, ok := s.streamDefinition(r.PathValue("name"))
	action := r.PathValue("action")
	if !ok || (action != "dismiss-filing" && action != "scan" && action != "resume" && action != "pause") {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Revision string `json:"revision"`
		Sequence *int64 `json:"sequence"`
	}
	if !decodeJSON(w, r, maxRequestBytes, &body) {
		return
	}
	if body.Sequence == nil || body.Revision != def.Revision() {
		writeError(w, http.StatusConflict, tickets.ErrStreamChanged)
		return
	}
	err := s.store.ControlWorkstream(r.Context(), def, action, *body.Sequence)
	if errors.Is(err, tickets.ErrStreamChanged) {
		writeError(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeTicketError(w, err)
		return
	}
	if action == "pause" {
		s.stopScan(def.Name)
	}
	id, name := s.actorInfo(r, actor)
	s.audit(r, "workstream."+action, id, name, def.Name, "succeeded")
	w.WriteHeader(http.StatusNoContent)
}

// A successful empty scan is not a completion condition. Require two
// distinct scheduled successes and a final read of the default branch.
func (s *Server) checkAcceptance(ctx context.Context, w config.Workstream, claim string) (*tickets.Proof, error) {
	app, ok := s.state().app.(regressionApp)
	if !ok || !w.Finite() {
		return nil, errObservationAuth
	}
	token, err := app.RegressionToken(ctx, w.Repo, false)
	if err != nil || token == "" {
		return nil, errObservationAuth
	}
	c := regressionClient{server: s, app: app, w: w, claim: claim, read: token}
	proof, passed, err := c.proof(ctx, "success")
	if err != nil || !passed {
		return nil, err
	}
	current, err := c.head(ctx)
	if err != nil {
		return nil, err
	}
	if proof.Branch != current.Branch || proof.SHA != current.SHA {
		return nil, errRegression
	}
	return &proof, nil
}

func (s *Server) manageWorkstream(w http.ResponseWriter, r *http.Request, actor string) {
	var body struct {
		Title       string   `json:"title"`
		Objective   string   `json:"objective"`
		Automations []string `json:"automations"`
		Sequence    int64    `json:"sequence"`
	}
	name, action := r.PathValue("name"), r.PathValue("action")
	switch {
	case name == "":
		action = "create"
	case !strings.HasPrefix(name, "ws."):
		writeError(w, http.StatusConflict, errors.New("edit this workstream in config.yaml"))
		return
	case r.Method == http.MethodPut:
		action = "edit"
	case r.Method == http.MethodDelete:
		action = "delete"
	case action != "pause" && action != "resume":
		http.NotFound(w, r)
		return
	}
	if !decodeJSON(w, r, maxRequestBytes, &body) {
		return
	}
	if action == "edit" || action == "create" {
		if body.Automations == nil {
			writeError(w, http.StatusBadRequest, errors.New("include the list of automation names"))
			return
		}
		for _, member := range body.Automations {
			if !factory.ValidName(member) || s.schedule.HasFileAutomation(member) {
				writeError(w, http.StatusBadRequest, errors.New("choose automations saved in the app"))
				return
			}
		}
	}
	id, err := s.store.SaveManagedStream(r.Context(), tickets.ManagedStream{Name: name, Title: body.Title, Objective: body.Objective, Automations: body.Automations, Sequence: body.Sequence}, action)
	if errors.Is(err, tickets.ErrManagedInput) {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err != nil {
		writeTicketError(w, err)
		return
	}
	user, actorName := s.actorInfo(r, actor)
	s.audit(r, "workstream."+action, user, actorName, id, "succeeded")
	if action == "create" {
		writeJSON(w, http.StatusCreated, map[string]string{"name": id})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
