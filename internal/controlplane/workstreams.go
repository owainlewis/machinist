package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

func (s *Server) prepareWorkstreams(ctx context.Context, defs []config.Workstream) error {
	if s.store == nil {
		if len(defs) > 0 {
			return errors.New("workstreams require persistent storage")
		}
		return nil
	}
	return s.store.ConfigureWorkstreams(ctx, defs)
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
	defs := s.state().config.Workstreams
	if len(defs) == 0 {
		return
	}
	var workers sync.WaitGroup
	jobs := make(chan config.Workstream)
	for range min(4, len(defs)) {
		workers.Go(func() {
			for w := range jobs {
				if err := s.observeOne(ctx, w); err != nil && ctx.Err() == nil && !errors.Is(err, tickets.ErrStreamChanged) {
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
	defer cancel()
	items, err := s.observeQueue(read, w.Repo)
	failure := ""
	// Do not persist raw gh errors, provider responses or authentication details.
	switch {
	case ghclient.IsRateLimit(err):
		failure = "GitHub rate limit reached"
	case errors.Is(err, ghclient.ErrIncompleteQueue):
		failure = "Incomplete GitHub queue"
	case err != nil:
		failure = "GitHub queue unavailable"
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.store.FinishScan(ctx, w, token, items, failure)
}

func (s *Server) listWorkstreams(w http.ResponseWriter, r *http.Request, _ string) {
	defs := s.state().config.Workstreams
	result := make([]tickets.Workstream, 0, len(defs))
	for _, def := range defs {
		view, err := s.store.Workstream(r.Context(), def, false)
		if err != nil {
			writeTicketError(w, err)
			return
		}
		result = append(result, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{"workstreams": result})
}

func (s *Server) readWorkstream(w http.ResponseWriter, r *http.Request, _ string) {
	def, ok := s.streamDefinition(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	view, err := s.store.Workstream(r.Context(), def, true)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) controlWorkstream(w http.ResponseWriter, r *http.Request, actor string) {
	def, ok := s.streamDefinition(r.PathValue("name"))
	action := r.PathValue("action")
	if !ok || (action != "scan" && action != "resume" && action != "pause") {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Revision string `json:"revision"`
	}
	if !decodeJSON(w, r, maxRequestBytes, &body) {
		return
	}
	if body.Revision != def.Revision() {
		writeError(w, http.StatusConflict, tickets.ErrStreamChanged)
		return
	}
	err := s.store.ControlWorkstream(r.Context(), def, action)
	if errors.Is(err, tickets.ErrStreamChanged) {
		writeError(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeTicketError(w, err)
		return
	}
	id, name := s.actorInfo(r, actor)
	s.audit(r, "workstream."+action, id, name, def.Name, "succeeded")
	w.WriteHeader(http.StatusNoContent)
}
