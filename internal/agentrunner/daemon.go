package agentrunner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

const (
	callTimeout              = defaultRequestTimeout
	completeTimeout          = completeRequestTimeout
	defaultRetryInterval     = 2 * time.Second
	defaultRetryMaxBackoff   = 30 * time.Second
	defaultRetryTimeout      = 5 * time.Minute
	defaultEventRetryTimeout = 30 * time.Second
)

// Daemon polls the control plane and runs what it is given, one run per slot.
type Daemon struct {
	config            config.Runner
	client            *Client
	executor          Executor
	log               io.Writer
	pollInterval      time.Duration
	heartbeatInterval time.Duration
	leaseDuration     time.Duration
	leaseSafetyMargin time.Duration
	eventInterval     time.Duration
	retryInterval     time.Duration
	retryMaxBackoff   time.Duration
	retryTimeout      time.Duration
	retryMaxAttempts  int
	completeTimeout   time.Duration
	// maxBackoff caps the wait between polls while the control plane
	// rejects the runner's token.
	maxBackoff time.Duration
	// rejected is set while the control plane rejects the runner's token, so
	// the slots explain it once rather than on every poll.
	rejected atomic.Bool
	// installed is the harnesses a local runner found on PATH at start, or
	// nil when it did not look.
	installed []string
}

type harnessProber interface {
	ProbeHarnesses(ctx context.Context) ([]string, error)
}

type orphanSweeper interface {
	SweepOrphans(ctx context.Context, log io.Writer) ([]string, error)
}

func NewDaemon(runnerConfig config.Runner, executor Executor, log io.Writer) (*Daemon, error) {
	token, err := runnerConfig.Token()
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = io.Discard
	}
	if kube, ok := executor.(*Kubernetes); ok {
		executor = kube.forDaemon(runnerConfig.ControlPlane, token)
	}
	daemon := &Daemon{
		config:            runnerConfig,
		client:            NewClient(runnerConfig.ControlPlane, token),
		executor:          executor,
		log:               log,
		pollInterval:      2 * time.Second,
		heartbeatInterval: 30 * time.Second,
		eventInterval:     time.Second,
		retryInterval:     defaultRetryInterval,
		retryMaxBackoff:   defaultRetryMaxBackoff,
		retryTimeout:      defaultRetryTimeout,
		completeTimeout:   completeTimeout,
		maxBackoff:        time.Minute,
	}
	// Steps on a local runner run the harnesses found on this PATH. A Docker
	// runner uses configured docker.harnesses or probes its image. A Kubernetes
	// runner's steps run in its cluster image, which it cannot see.
	switch {
	case runnerConfig.Kind() == "local":
		daemon.installed = harness.Installed(exec.LookPath)
	case runnerConfig.Docker != nil && len(runnerConfig.Docker.Harnesses) > 0:
		daemon.installed = append([]string(nil), runnerConfig.Docker.Harnesses...)
	default:
		if prober, ok := executor.(harnessProber); ok {
			found, probeErr := prober.ProbeHarnesses(context.Background())
			if probeErr != nil {
				fmt.Fprintf(log, "machinist: warning: could not probe harnesses: %v\n", probeErr)
			} else {
				daemon.installed = found
			}
		}
	}
	return daemon, nil
}

// InstalledHarnesses returns the harnesses discovered at startup and whether
// discovery ran. It returns (nil, false) for runners such as Kubernetes that
// cannot inspect their step environment.
func (d *Daemon) InstalledHarnesses() ([]string, bool) {
	if d.installed == nil {
		return nil, false
	}
	return append([]string(nil), d.installed...), true
}

// Run serves every slot until ctx ends. A slot polls only when it is free, so
// the number of slots is the concurrency limit.
func (d *Daemon) Run(ctx context.Context) error {
	if d.config.Kind() == "local" {
		// Only a local runner has step processes on this host to recover. Holding
		// the lock for the whole run keeps a second runner off this directory.
		unlock, err := d.lockDataDirectory()
		if err != nil {
			return err
		}
		defer unlock()
		if ctx.Err() == nil {
			d.recoverLostRuns(ctx)
		}
	}
	if ctx.Err() == nil {
		if sweeper, ok := d.executor.(orphanSweeper); ok {
			runIDs, err := sweeper.SweepOrphans(ctx, d.log)
			if err != nil && ctx.Err() == nil {
				fmt.Fprintf(d.log, "machinist: warning: could not sweep orphaned sandboxes: %v\n", err)
			}
			for _, runID := range runIDs {
				if ctx.Err() != nil {
					return nil
				}
				if d.reportLostRun(ctx, runID) {
					d.removeRunDirectory(runID)
				}
			}
		}
	}
	var slots sync.WaitGroup
	for range d.config.Slots {
		slots.Go(func() { d.serveSlot(ctx) })
	}
	slots.Wait()
	return nil
}

func (d *Daemon) serveSlot(ctx context.Context) {
	wait := d.pollInterval
	for ctx.Err() == nil {
		var request runner.RunRequest
		poll := protocol.PollRequest{
			Harnesses: append(d.config.Harnesses(), d.installed...),
			Labels:    d.config.Labels,
			Probed:    d.installed != nil,
			Kind:      d.config.Kind(),
			Slots:     d.config.Slots,
		}
		err := d.client.Post(ctx, "/api/v1/runners/poll", poll, &request)
		if rejectedToken(err) {
			if ctx.Err() == nil && !d.rejected.Swap(true) {
				fmt.Fprintf(d.log, "machinist: the control plane at %s rejected this runner's token (HTTP 401). It may be a different Machinist on that address, or the token was revoked. Polling less often until it is accepted.\n", d.client.base)
			}
			wait = max(wait*2, d.pollInterval)
			if d.maxBackoff > 0 {
				wait = min(wait, d.maxBackoff)
			}
			sleep(ctx, wait)
			continue
		}
		wait = d.pollInterval
		if err == nil && d.rejected.Swap(false) {
			fmt.Fprintf(d.log, "machinist: the control plane at %s accepted this runner's token again.\n", d.client.base)
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(d.log, "machinist: runner poll: %v\n", err)
		}
		if err != nil || request.RunID == "" {
			sleep(ctx, d.pollInterval)
			continue
		}
		d.handle(ctx, request)
	}
}

// rejectedToken reports whether the control plane refused the runner's token.
func rejectedToken(err error) bool {
	var response *ResponseError
	return errors.As(err, &response) && response.Status == http.StatusUnauthorized
}

func sleep(ctx context.Context, duration time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(duration):
	}
}

// handle runs one request. Reporting outlives ctx, so a stopping runner still
// tells the control plane what happened.
func (d *Daemon) handle(ctx context.Context, request runner.RunRequest) {
	runContext, stopRun := context.WithCancel(ctx)
	defer stopRun()
	leaseContext, stopLease := context.WithCancel(context.WithoutCancel(ctx))
	heartbeats := make(chan struct{})
	go func() {
		defer close(heartbeats)
		d.keepLease(leaseContext, request.RunID, stopRun)
	}()
	stopEvents := d.streamRunEvents(leaseContext, request.RunID)

	if request.GitHubToken != "" {
		request.RefreshToken = func(ctx context.Context) (string, error) {
			var reply protocol.GitHubToken
			err := d.client.Post(ctx, "/api/v1/runs/"+request.RunID+"/github-token", struct{}{}, &reply)
			if stopped(err) {
				stopRun()
				return "", runner.ErrRunStopped
			}
			if err != nil && !retryable(err) {
				stopRun()
			}
			return reply.Token, err
		}
	}
	result := d.executor.Execute(runContext, request)

	stopEvents()
	err := d.report(ctx, request.RunID, result)
	stopLease()
	<-heartbeats
	if err != nil && !stopped(err) {
		fmt.Fprintf(d.log, "machinist: warning: keeping run %s because reporting completion failed: %v\n", request.RunID, err)
		return
	}
	d.removeRunDirectory(request.RunID)
}

func (d *Daemon) removeRunDirectory(runID string) {
	if err := os.RemoveAll(d.runDirectory(runID)); err != nil {
		fmt.Fprintf(d.log, "machinist: remove run %s: %v\n", runID, err)
	}
}

// reportLostRun is called only after recovery has confirmed the run stopped.
func (d *Daemon) reportLostRun(ctx context.Context, runID string) bool {
	err := d.report(ctx, runID, runner.RunResult{State: runner.StateCancelled, Error: "the runner restarted and lost this run"})
	return err == nil || stopped(err)
}

func stopped(err error) bool {
	var response *ResponseError
	return errors.As(err, &response) && response.Stopped()
}

// keepLease fences the run before the control plane can reassign it. Count
// from the start of a successful request so response latency never buys time.
func (d *Daemon) keepLease(ctx context.Context, runID string, stopRun context.CancelFunc) {
	duration, margin := d.leaseDuration, d.leaseSafetyMargin
	if duration == 0 {
		duration = 10 * time.Minute // engine.LeaseDuration
	}
	if margin == 0 {
		margin = time.Minute
	}
	window := duration - margin
	deadline := time.Now().Add(window)
	ticker := time.NewTicker(d.heartbeatInterval)
	defer ticker.Stop()
	// Stop execution independently of the HTTP transport. Even a stalled
	// heartbeat must not delay cancellation until it returns.
	beats, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(time.Until(deadline), func() {
		stopRun()
		cancel()
	})
	defer timer.Stop()
	for beats.Err() == nil && time.Now().Before(deadline) {
		select {
		case <-beats.Done():
			continue
		case <-ticker.C:
		}
		var beat protocol.HeartbeatResponse
		sent := time.Now()
		err := d.client.Post(beats, "/api/v1/runs/"+runID+"/heartbeat", struct{}{}, &beat)
		if beats.Err() != nil {
			break
		}
		if stopped(err) || beat.Cancel {
			stopRun()
			return
		}
		if err != nil {
			fmt.Fprintf(d.log, "machinist: heartbeat run %s: %v\n", runID, err)
			continue
		}
		if !time.Now().Before(deadline) || !timer.Stop() {
			break
		}
		deadline = sent.Add(window)
		timer.Reset(time.Until(deadline))
	}
	if ctx.Err() == nil {
		// If the timer already fired, its callback owns cancellation.
		if timer.Stop() {
			stopRun()
		}
		fmt.Fprintf(d.log, "machinist: stopping run %s after %s without a confirmed lease renewal\n", runID, window)
	}
}

// report sends a run's result to the control plane and returns the error that
// ended the attempt, if any. Callers that delete the run's files must check it.
func (d *Daemon) report(ctx context.Context, runID string, result runner.RunResult) error {
	eventBudget := min(d.retryBudget(), defaultEventRetryTimeout)
	if err := d.retry(ctx, callTimeout, eventBudget, func(call context.Context) error {
		return d.flushRunEvents(call, runID)
	}); err != nil {
		fmt.Fprintf(d.log, "machinist: send events for run %s: %v\n", runID, err)
	}
	completion := protocol.Completion{
		State:       string(result.State),
		Report:      result.Report,
		Error:       result.Error,
		Stages:      result.Stages,
		Patch:       result.Patch,
		Ship:        result.Ship,
		FailedStep:  result.FailedStep,
		GateStep:    result.GateStep,
		GateDetails: result.GateDetails,
		Checkpoint:  result.Checkpoint,
		Triggers:    result.Triggers,
	}
	completion.Tokens, completion.Cost = protocol.Totals(result.Stages)
	attemptTimeout := d.completionTimeout()
	if err := d.retry(ctx, attemptTimeout, d.retryBudget(), func(call context.Context) error {
		return d.client.PostWithTimeout(call, attemptTimeout, "/api/v1/runs/"+runID+"/complete", completion, nil)
	}); err != nil {
		fmt.Fprintf(d.log, "machinist: report run %s: %v\n", runID, err)
		return err
	}
	return nil
}

func (d *Daemon) completionTimeout() time.Duration {
	if d.completeTimeout > 0 {
		return d.completeTimeout
	}
	return completeTimeout
}

func (d *Daemon) retryInitialInterval() time.Duration {
	if d.retryInterval > 0 {
		return d.retryInterval
	}
	return defaultRetryInterval
}

func (d *Daemon) retryBackoffCap() time.Duration {
	if d.retryMaxBackoff > 0 {
		return d.retryMaxBackoff
	}
	return defaultRetryMaxBackoff
}

func (d *Daemon) retryBudget() time.Duration {
	if d.retryTimeout > 0 {
		return d.retryTimeout
	}
	return defaultRetryTimeout
}

// retry repeats work while the control plane is unreachable, using exponential
// backoff with jitter within totalBudget (and optional retryMaxAttempts). Once
// ctx has ended it makes at most one attempt and gives up so the lease can
// expire and the runner slot is freed.
func (d *Daemon) retry(ctx context.Context, attemptTimeout, totalBudget time.Duration, work func(context.Context) error) error {
	deadline := time.Now().Add(totalBudget)
	backoff := d.retryInitialInterval()
	maxBackoff := max(d.retryBackoffCap(), backoff)
	for attempt := 1; ; attempt++ {
		timeout := attemptTimeout
		if remaining := time.Until(deadline); remaining > 0 && remaining < timeout {
			timeout = remaining
		}
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		err := work(call)
		cancel()
		if err == nil || !retryable(err) || ctx.Err() != nil {
			return err
		}
		if d.retryMaxAttempts > 0 && attempt >= d.retryMaxAttempts {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		wait := jitteredBackoff(backoff)
		if wait >= remaining {
			return err
		}
		sleep(ctx, wait)
		if time.Until(deadline) <= 0 {
			return err
		}
		if backoff <= maxBackoff/2 {
			backoff *= 2
		} else {
			backoff = maxBackoff
		}
	}
}

// jitteredBackoff returns a duration in [backoff/2, backoff] to spread retries
// without collapsing delays to zero.
func jitteredBackoff(backoff time.Duration) time.Duration {
	if backoff <= 1 {
		return backoff
	}
	half := backoff / 2
	return half + time.Duration(rand.Int64N(int64(backoff-half)+1))
}

func retryable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var response *ResponseError
	if errors.As(err, &response) {
		return response.Retryable()
	}
	var network *url.Error
	return errors.As(err, &network)
}
