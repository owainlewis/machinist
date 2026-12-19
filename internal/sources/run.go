package sources

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

const (
	maxTitleRunes = 80
	// repoVar is the built-in repository variable required on every run request.
	repoVar = "repo"
)

// ResolvePipelineAlias resolves a primary pipeline name against its legacy
// preset alias, returning an error if both are non-empty and disagree.
func ResolvePipelineAlias(pipeline, preset string) (string, error) {
	p := strings.TrimSpace(pipeline)
	leg := strings.TrimSpace(preset)
	if p != "" && leg != "" && p != leg {
		return "", fmt.Errorf("conflicting pipeline %q and preset %q; specify only pipeline", p, leg)
	}
	if p != "" {
		return p, nil
	}
	return leg, nil
}

// RunRequest starts a job. Any system can send one: a tracker, a schedule or curl.
type RunRequest struct {
	Key        string            `json:"key"`
	Pipeline   string            `json:"pipeline,omitempty"`
	Preset     string            `json:"preset,omitempty"`
	BaseBranch string            `json:"base_branch,omitempty"`
	Vars       map[string]string `json:"vars"`
	Prompt     string            `json:"prompt"`
	Harness    string            `json:"harness,omitempty"`
	Model      string            `json:"model,omitempty"`
	RunsOn     []string          `json:"runs_on,omitempty"`
	// DependsOn names the job this one waits for: a job ID or the key of a
	// run request. The job stays queued until that job is done and its pull
	// request merged, if it had one.
	DependsOn string `json:"depends_on,omitempty"`
	// Origin is where the request came from: tickets.OriginWeb for the web
	// app, and tickets.OriginAPI otherwise. The caller sets it, not the body.
	Origin string `json:"-"`
}

// Run returns the job for a request. A repeated key returns the first job, so
// a caller can retry safely. The bool reports whether this call created it.
func (i *Intake) Run(ctx context.Context, request RunRequest, by string) (tickets.Ticket, bool, error) {
	if request.Key == "" || len(request.Key) > maxRequestIDBytes {
		return tickets.Ticket{}, false, invalid("key is required and at most %d bytes", maxRequestIDBytes)
	}
	if err := protocol.ValidateBaseBranch(request.BaseBranch); err != nil {
		return tickets.Ticket{}, false, invalid("%v", err)
	}
	pipeline, err := ResolvePipelineAlias(request.Pipeline, request.Preset)
	if err != nil {
		return tickets.Ticket{}, false, invalid("%v", err)
	}
	harnessName := strings.TrimSpace(request.Harness)
	if err := factory.ValidateHarnessOverride(harnessName); err != nil {
		return tickets.Ticket{}, false, invalid("%v", err)
	}
	model := strings.TrimSpace(request.Model)
	runsOn, err := config.NormalizeLabels(request.RunsOn)
	if err != nil {
		return tickets.Ticket{}, false, invalid("runs_on: %v", err)
	}
	origin := request.Origin
	if origin == "" {
		origin = tickets.OriginAPI
	}
	dependsOn := ""
	if ref := strings.TrimSpace(request.DependsOn); ref != "" {
		id, err := i.dependency(ctx, ref, request.Key)
		if err != nil {
			return tickets.Ticket{}, false, err
		}
		dependsOn = id
	}
	return i.start(ctx, start{
		source:     "run",
		origin:     origin,
		key:        "run:" + request.Key,
		preset:     pipeline,
		repo:       request.Vars[repoVar],
		baseBranch: request.BaseBranch,
		vars:       request.Vars,
		prompt:     request.Prompt,
		harness:    harnessName,
		model:      model,
		runsOn:     runsOn,
		dependsOn:  dependsOn,
		by:         by,
	})
}

// dependency resolves a depends_on reference — a job ID or the key of a run
// request — to the ID of the job it names. A job cannot depend on itself.
func (i *Intake) dependency(ctx context.Context, ref, ownKey string) (string, error) {
	if ref == ownKey {
		return "", invalid("a job cannot depend on itself")
	}
	for _, key := range []string{ref, "run:" + ref} {
		if dep, err := i.Store.TicketBySourceKey(ctx, key); err == nil {
			return dep.ID, nil
		}
	}
	if dep, err := i.Store.Ticket(ctx, ref); err == nil {
		return dep.ID, nil
	}
	return "", invalid("depends_on %q does not name a job", ref)
}

// TriggerRequest starts a linked child job from a parent job's trigger step or
// on_merge rule. Key makes it idempotent across retries.
type TriggerRequest struct {
	Key            string
	Preset         string
	Repo           string
	Prompt         string
	Vars           map[string]string
	ParentTicketID string
	MergeSHA       string
	SourceURL      string
	By             string
}

// Trigger creates a linked child job idempotently with Source "trigger" and
// Origin tickets.OriginTrigger. The bool reports whether this call created it.
func (i *Intake) Trigger(ctx context.Context, request TriggerRequest) (tickets.Ticket, bool, error) {
	if request.Key == "" {
		return tickets.Ticket{}, false, invalid("key is required")
	}
	if request.Preset == "" {
		return tickets.Ticket{}, false, invalid("pipeline is required")
	}
	by := strings.TrimSpace(request.By)
	if by == "" {
		by = tickets.OriginTrigger
	}
	return i.start(ctx, start{
		source:         tickets.OriginTrigger,
		origin:         tickets.OriginTrigger,
		link:           request.SourceURL,
		key:            request.Key,
		preset:         request.Preset,
		repo:           request.Repo,
		prompt:         request.Prompt,
		vars:           request.Vars,
		parentTicketID: request.ParentTicketID,
		mergeSHA:       request.MergeSHA,
		by:             by,
	})
}

// start is a job from any source that names its preset, repository and prompt.
// origin is where it came from, such as web or linear, and link is the URL
// of the original issue or message, if there is one.
type start struct {
	source, origin, link, key, preset, repo, baseBranch, prompt, harness, model, by string
	parentTicketID, mergeSHA, dependsOn                                             string
	vars                                                                            map[string]string
	runsOn                                                                          []string
	// preResolved skips re-looking up the preset and resolving its vars when
	// the caller (such as Poller) has already validated against Intake.
	preResolved  bool
	resolvedVars map[string]string
}

func (i *Intake) start(ctx context.Context, job start) (tickets.Ticket, bool, error) {
	if existing, err := i.Store.TicketBySourceKey(ctx, job.key); err == nil {
		return existing, false, nil
	} else if !errors.Is(err, tickets.ErrNotFound) {
		return tickets.Ticket{}, false, err
	}
	var preset factory.Preset
	if !job.preResolved {
		// A one-off job names no preset and gets the default one.
		defaultPreset, presets := i.presetConfig()
		if job.preset == "" {
			job.preset = defaultPreset
		}
		if presets == nil {
			return tickets.Ticket{}, false, invalid("pipeline %q does not exist", job.preset)
		}
		var ok bool
		preset, ok = presets(job.preset)
		if !ok {
			return tickets.Ticket{}, false, invalid("pipeline %q does not exist", job.preset)
		}
	}
	repository, connected, err := i.repository(ctx, job.repo)
	if err != nil {
		return tickets.Ticket{}, false, err
	}
	if !connected {
		return tickets.Ticket{}, false, invalid("vars.repo %q is not connected", job.repo)
	}
	resolvedVars := job.resolvedVars
	if !job.preResolved {
		var inputVars map[string]string
		for name, value := range job.vars {
			if name == repoVar {
				continue
			}
			if inputVars == nil {
				inputVars = make(map[string]string, len(job.vars))
			}
			inputVars[name] = value
		}
		resolvedVars, err = preset.ResolveVars(inputVars)
		if err != nil {
			return tickets.Ticket{}, false, invalid("%v", err)
		}
	}
	prompt := strings.TrimSpace(job.prompt)
	if prompt == "" {
		return tickets.Ticket{}, false, invalid("prompt is required")
	}
	return i.Store.CreateTicket(ctx, tickets.NewTicket{
		Source:         job.source,
		Origin:         job.origin,
		SourceURL:      job.link,
		Repo:           repository,
		BaseBranch:     job.baseBranch,
		Title:          title(prompt),
		Body:           prompt,
		Agent:          job.preset,
		Harness:        job.harness,
		Model:          job.model,
		RunsOn:         job.runsOn,
		Vars:           resolvedVars,
		ParentTicketID: job.parentTicketID,
		MergeSHA:       job.mergeSHA,
		DependsOn:      job.dependsOn,
		CreatedBy:      job.by,
		SourceKey:      job.key,
	})
}

// title is the prompt's first line, cut to a length a list can show.
func title(prompt string) string {
	line, _, _ := strings.Cut(prompt, "\n")
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) <= maxTitleRunes {
		return line
	}
	runes := []rune(line)
	return strings.TrimSpace(string(runes[:maxTitleRunes-1])) + "…"
}
