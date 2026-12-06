package controlplane

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"

	"go.yaml.in/yaml/v3"
)

// The Pipelines tab edits pipeline files on disk. A pipelineSource covers
// every key the factory parser accepts, so a decode-encode round trip through
// it cannot drop a field: the factory itself rejects unknown keys.
type pipelineSource struct {
	Description string                         `yaml:"description,omitempty" json:"description,omitempty"`
	Extends     string                         `yaml:"extends,omitempty" json:"extends,omitempty"`
	Timeout     string                         `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	Harness     string                         `yaml:"harness,omitempty" json:"harness,omitempty"`
	Model       string                         `yaml:"model,omitempty" json:"model,omitempty"`
	RunsOn      []string                       `yaml:"runs_on,omitempty" json:"runs_on,omitempty"`
	Inputs      map[string]pipelineSourceInput `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	OnMerge     []pipelineSourceTrigger        `yaml:"on_merge,omitempty" json:"on_merge,omitempty"`
	Steps       []pipelineSourceStep           `yaml:"steps" json:"steps"`
}

type pipelineSourceInput struct {
	Description string  `yaml:"description,omitempty" json:"description,omitempty"`
	Default     *string `yaml:"default,omitempty" json:"default,omitempty"`
}

type pipelineSourceTrigger struct {
	Preset string            `yaml:"preset" json:"preset"`
	Vars   map[string]string `yaml:"vars,omitempty" json:"vars,omitempty"`
}

type pipelineSourceGate struct {
	Message string `yaml:"message,omitempty" json:"message,omitempty"`
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	Details string `yaml:"details,omitempty" json:"details,omitempty"`
}

type pipelineSourceStep struct {
	Name        string                 `yaml:"name" json:"name"`
	Before      string                 `yaml:"before,omitempty" json:"before,omitempty"`
	After       string                 `yaml:"after,omitempty" json:"after,omitempty"`
	Run         string                 `yaml:"run,omitempty" json:"run,omitempty"`
	Agent       string                 `yaml:"agent,omitempty" json:"agent,omitempty"`
	Gate        *pipelineSourceGate    `yaml:"gate,omitempty" json:"gate,omitempty"`
	Trigger     *pipelineSourceTrigger `yaml:"trigger,omitempty" json:"trigger,omitempty"`
	Timeout     string                 `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	IdleTimeout string                 `yaml:"idle_timeout,omitempty" json:"idle_timeout,omitempty"`
	Harness     string                 `yaml:"harness,omitempty" json:"harness,omitempty"`
	Model       string                 `yaml:"model,omitempty" json:"model,omitempty"`
}

// pipelineNamePattern is stricter than the factory (which takes the file name
// as-is) because the API also uses it as a URL path segment.
var pipelineNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// pipelineFile finds the file a pipeline is defined in, pipelines/ first like
// the loader does. It returns "" when the pipeline does not exist on disk.
func pipelineFile(factoryDir, name string) string {
	for _, subdir := range []string{"pipelines", "presets"} {
		path := filepath.Join(factoryDir, subdir, name+".yaml")
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

func marshalPipelineSource(source pipelineSource) ([]byte, error) {
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(source); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writePipelineFile writes body and live-reloads the control plane. When the
// reload rejects the file, the previous state is restored so a bad edit never
// leaves the factory directory broken.
func (s *Server) writePipelineFile(r *http.Request, name, previousPath string, previous []byte, body []byte, created bool) error {
	factoryDir := s.state().config.Server.Factory
	path := pipelineFile(factoryDir, name)
	if path == "" && !created {
		return fmt.Errorf("pipeline %q does not exist", name)
	}
	if path == "" {
		path = filepath.Join(factoryDir, "pipelines", name+".yaml")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return err
	}
	if _, err := s.Reload(r.Context()); err != nil {
		// Undo the write and reload again so the running plane matches disk.
		if restoreErr := restorePipelineFile(path, previous, created); restoreErr != nil {
			return fmt.Errorf("%w (and restoring the previous file failed: %v)", err, restoreErr)
		}
		if _, reloadErr := s.Reload(r.Context()); reloadErr != nil {
			return fmt.Errorf("%w (and the control plane no longer loads: %v)", err, reloadErr)
		}
		return err
	}
	return nil
}

func restorePipelineFile(path string, previous []byte, created bool) error {
	if created || previous == nil {
		return os.Remove(path)
	}
	return os.WriteFile(path, previous, 0o600)
}

func pipelineRequestError(err error) (int, error) {
	var osErr *os.PathError
	if errors.As(err, &osErr) {
		return http.StatusInternalServerError, err
	}
	return http.StatusBadRequest, err
}

func (s *Server) getPipelineSource(w http.ResponseWriter, r *http.Request, tokenName string) {
	name := r.PathValue("name")
	path := pipelineFile(s.state().config.Server.Factory, name)
	if path == "" {
		writeError(w, http.StatusNotFound, fmt.Errorf("pipeline %q does not exist", name))
		return
	}
	body, err := os.ReadFile(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var source pipelineSource
	if err := yaml.Unmarshal(body, &source); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("pipeline %q is not readable: %w", name, err))
		return
	}
	if source.Steps == nil {
		source.Steps = []pipelineSourceStep{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "pipeline": source})
}

func (s *Server) createPipeline(w http.ResponseWriter, r *http.Request, tokenName string) {
	var req struct {
		Name     string         `json:"name"`
		Pipeline pipelineSource `json:"pipeline"`
	}
	if !decodeJSON(w, r, maxRequestBytes, &req) {
		return
	}
	if !pipelineNamePattern.MatchString(req.Name) {
		writeError(w, http.StatusBadRequest, errors.New("pipeline names use lowercase letters, digits and hyphens, and start with a letter or digit"))
		return
	}
	if len(req.Pipeline.Steps) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("a pipeline needs at least one step"))
		return
	}
	factoryDir := s.state().config.Server.Factory
	if pipelineFile(factoryDir, req.Name) != "" {
		writeError(w, http.StatusConflict, fmt.Errorf("pipeline %q already exists", req.Name))
		return
	}
	body, err := marshalPipelineSource(req.Pipeline)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.writePipelineFile(r, req.Name, "", nil, body, true); err != nil {
		status, wrapped := pipelineRequestError(err)
		writeError(w, status, wrapped)
		return
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "pipeline.created", actorID, actorName, req.Name, "succeeded")
	writeJSON(w, http.StatusCreated, map[string]any{"name": req.Name})
}

func (s *Server) updatePipeline(w http.ResponseWriter, r *http.Request, tokenName string) {
	name := r.PathValue("name")
	factoryDir := s.state().config.Server.Factory
	path := pipelineFile(factoryDir, name)
	if path == "" {
		writeError(w, http.StatusNotFound, fmt.Errorf("pipeline %q does not exist", name))
		return
	}
	previous, err := os.ReadFile(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var req struct {
		Pipeline pipelineSource `json:"pipeline"`
	}
	if !decodeJSON(w, r, maxRequestBytes, &req) {
		return
	}
	if len(req.Pipeline.Steps) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("a pipeline needs at least one step"))
		return
	}
	body, err := marshalPipelineSource(req.Pipeline)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.writePipelineFile(r, name, path, previous, body, false); err != nil {
		status, wrapped := pipelineRequestError(err)
		writeError(w, status, wrapped)
		return
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "pipeline.updated", actorID, actorName, name, "succeeded")
	writeJSON(w, http.StatusOK, map[string]any{"name": name})
}

func (s *Server) deletePipeline(w http.ResponseWriter, r *http.Request, tokenName string) {
	name := r.PathValue("name")
	factoryDir := s.state().config.Server.Factory
	path := pipelineFile(factoryDir, name)
	if path == "" {
		writeError(w, http.StatusNotFound, fmt.Errorf("pipeline %q does not exist", name))
		return
	}
	previous, err := os.ReadFile(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := os.Remove(path); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if _, err := s.Reload(r.Context()); err != nil {
		// The pipeline is still referenced (default pipeline, automation or
		// trigger), so put the file back and report why the delete failed.
		if restoreErr := restorePipelineFile(path, previous, false); restoreErr != nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("restoring the pipeline file failed: %w", restoreErr))
			return
		}
		if _, reloadErr := s.Reload(r.Context()); reloadErr != nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("the control plane no longer loads: %w", reloadErr))
			return
		}
		writeError(w, http.StatusBadRequest, err)
		return
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "pipeline.deleted", actorID, actorName, name, "succeeded")
	w.WriteHeader(http.StatusNoContent)
}
