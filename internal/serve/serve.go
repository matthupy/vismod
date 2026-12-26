// Package serve is the long-running moderation worker: the queue and its
// worker pool, the HTTP intake with its optional read side, and the metrics
// and operator-UI listeners. internal/boot supplies the stack each job runs
// through.
//
// Serve is the whole entry point, for `vismod serve` and for a caller
// running the worker in-process alike.
package serve

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vismod/vismod/internal/boot"
	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/observe"
	"github.com/vismod/vismod/internal/queue"
	"github.com/vismod/vismod/internal/result"
	"github.com/vismod/vismod/internal/ui"
	"github.com/vismod/vismod/pkg/moderation"
)

// Serve boots the worker stack and runs it until ctx is done, then drains.
//
// It is the entry point for a caller running the serve stack IN-PROCESS —
// the eval harness, whose capture and replay wrappers sit on the
// moderation.Moderator and therefore have nowhere to install themselves in a
// separately launched `vismod serve`. Such a caller boots with
// WithModeratorDecorator, submits over the intake HTTP surface, watches the
// depth metrics, and cancels ctx to drain.
//
// Serve installs NO signal handler. Cancelling ctx is the caller's business,
// and a library call that silently claimed SIGINT would fight the process
// that owns it; the cobra path keeps that responsibility (see internal/cli).
//
// A boot failure is wrapped as "boot: …" so a caller can tell a stack that
// never started from one that started and failed to drain — the two demand
// different answers, and for the eval harness they are the difference
// between a broken run and a scored one.
func Serve(ctx context.Context, cfg config.Config, opts ...ServerOption) error {
	s, err := newServer(cfg, opts...)
	if err != nil {
		return fmt.Errorf("boot: %w", err)
	}
	defer s.close()
	return s.run(ctx)
}

// server is the assembled worker: everything run needs, built and
// validated before anything is started or any port is bound.
//
// The split exists so boot wiring can be exercised without entering the
// blocking run loop — a 100-statement func that ends in <-ctx.Done() can
// only be tested end to end, and then only by the one path that happens
// to boot cleanly.
type server struct {
	cfg     config.Config
	log     *slog.Logger
	metrics *observe.Metrics
	bp      *observe.Backpressure
	health  *observe.Health
	stack   *boot.Stack
	queue   queue.Queue
	tracker *observe.JobTracker
	sw      *intakeSwitch
	// results is the read side's store, or nil when
	// intake.result_api.enabled is false. Nil is the disabled state
	// itself: no store is allocated for verdicts nobody can read.
	results *resultStore
}

// newServer performs all of boot: validation, adapter construction, sinks,
// audit log, pipeline, queue. Every failure here is a boot failure — the
// caller gets an error and nothing has been started.
//
// On any error the resources already opened are released, so a failed boot
// never leaks a file handle or a Redis connection.
func newServer(cfg config.Config, opts ...ServerOption) (*server, error) {
	var o serverOptions
	for _, opt := range opts {
		opt(&o)
	}
	log := observe.NewLogger(cfg.LogLevel)
	metrics := observe.NewMetrics()
	bp := observe.NewBackpressure(
		cfg.Backpressure.ConsecutiveErrors, cfg.Backpressure.ErrorRatePct,
		cfg.Backpressure.Window, cfg.Backpressure.RecoverySuccesses)
	health := observe.NewHealth(bp)

	// Fail fast (§F.2): ffmpeg/ffprobe present, every workflow passes the
	// guardrails, and the selected adapter's credentials resolve.
	if err := boot.ValidateExtraction(cfg); err != nil {
		return nil, err
	}
	bootOpts := boot.Options{Stdout: os.Stdout, Log: log, Metrics: metrics}
	if o.decoratorSet {
		bootOpts.Decorate = func(m moderation.Moderator) (moderation.Moderator, error) {
			return applyModeratorDecorator(m, o.decorateModerator)
		}
	}
	stack, err := boot.Open(cfg, bootOpts)
	if err != nil {
		return nil, err
	}
	q, err := newQueue(cfg, log)
	if err != nil {
		stack.Close()
		return nil, err
	}
	if cfg.Queue.Driver == "memory" {
		warn := "queue.driver=memory is NON-DURABLE, at-most-once, single-process; a crash loses queued and in-flight jobs — not for production intake (multi-replica requires driver=redis)"
		log.Warn(warn)
		health.AddWarning(warn)
	}
	if rq, ok := q.(*queue.Redisq); ok {
		// Readiness tracks Redis health: an outage flips /readyz to
		// not-ready so ingress stops routing, never black-holing jobs.
		health.AddProbe("redis", func() error {
			pctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			return rq.Ping(pctx)
		})
	}

	var results *resultStore
	if ra := cfg.Intake.ResultAPI; ra.Enabled {
		results = newResultStore(ra.MaxEntries, ra.TTL)
		log.Warn("intake result api is ENABLED: job verdicts, refs and caller metadata are readable over http on intake_addr",
			"auth", ra.Auth, "max_entries", ra.MaxEntries, "ttl", ra.TTL)
	}

	return &server{
		cfg: cfg, log: log, metrics: metrics, bp: bp, health: health,
		stack: stack, queue: q,
		tracker: observe.NewJobTracker(200), sw: &intakeSwitch{},
		results: results,
	}, nil
}

// close releases everything newServer opened except the queue, which run
// drains and closes itself so that it can report a drain failure.
func (s *server) close() { s.stack.Close() }

// run starts the worker pool, the metrics/intake/UI servers and the depth
// poller, then blocks until ctx is done and drains.
//
// Cancelling ctx is the ONLY exit: a drain failure is reported, never
// silently accepted, because jobs left in flight at exit were accepted and
// never answered.
func (s *server) run(ctx context.Context) error {
	cfg, log, metrics, q := s.cfg, s.log, s.metrics, s.queue

	if err := q.Start(ctx, s.handleJob); err != nil {
		return err
	}

	// Depth gauges poll loop (uniform across drivers; the autoscaling signal).
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				publishDepthGauges(ctx, q, metrics)
			}
		}
	}()

	sw := s.sw
	metricsSrv := observe.Serve(cfg.MetricsAddr, metrics, s.health, log)
	intakeSrv := serveIntake(cfg, q, s.bp, sw, log, withResultStore(s.results))

	var uiSrv *http.Server
	if cfg.UI.Enabled {
		uiSrv = ui.New(cfg, q, dlqOf(q), statesOf(q), activeOf(q), sw, s.tracker, log).Start()
	}

	if len(cfg.Source.URL.AllowHosts) == 0 {
		log.Warn("url media sources accept ANY host; a job can name any public destination. Set source.url.allow_hosts to narrow this")
	}
	if hosts := cfg.Source.URL.AllowPrivateHosts; len(hosts) > 0 {
		log.Warn("url media sources may reach NON-PUBLIC addresses for these hosts",
			"allow_private_hosts", strings.Join(hosts, ","))
	}

	log.Info("vismod serve started",
		"adapter", s.stack.Moderator.Name(), "queue_driver", cfg.Queue.Driver,
		"workers", cfg.Queue.Workers, "metrics_addr", cfg.MetricsAddr,
		"intake_addr", cfg.IntakeAddr)

	<-ctx.Done()
	log.Info("shutdown signal received; draining", "drain_timeout", cfg.Queue.DrainTimeout)

	// Stop intake first (no new jobs), then drain the queue gracefully.
	shCtx, cancel := context.WithTimeout(context.Background(), cfg.Queue.DrainTimeout+5*time.Second)
	defer cancel()
	if intakeSrv != nil {
		_ = intakeSrv.Shutdown(shCtx)
	}
	if uiSrv != nil {
		_ = uiSrv.Shutdown(shCtx)
	}
	drainErr := q.Close(shCtx)
	_ = metricsSrv.Shutdown(shCtx)
	if drainErr != nil {
		return fmt.Errorf("drain: %w", drainErr)
	}
	log.Info("drained cleanly")
	return nil
}

// handleJob is the queue handler: the pipeline plus everything that observes
// a job's outcome — metrics, backpressure, the UI job feed and the read side.
func (s *server) handleJob(ctx context.Context, j queue.Job) (queue.Disposition, error) {
	s.metrics.WorkersActive.Inc()
	defer s.metrics.WorkersActive.Dec()
	// This handler is the one place a job's outcome is known, so it is
	// where the read side observes state. Every call is a no-op on the
	// nil store the disabled API leaves behind.
	s.results.record(jobStatus{JobID: j.ID, State: stateProcessing})
	env, disp, err := s.stack.Pipeline.ProcessJob(ctx, j)
	if disp != queue.Retry { // retries aren't final outcomes
		rec := jobRecordFor(j, env, disp)
		s.metrics.JobsTotal.WithLabelValues(rec.Verdict).Inc()
		if env.Result != nil {
			s.metrics.FramesScannedTotal.Add(float64(rec.FramesScanned))
			s.metrics.JobFrames.WithLabelValues(rec.MediaType).Observe(float64(rec.FramesScanned))
		}
		s.tracker.Record(rec)
		recordTerminalStatus(s.results, j.ID, env, disp, err)
	}
	s.bp.Record(disp == queue.Ack)
	return disp, err
}

// jobRecordFor summarizes a finished job for the operator UI's feed.
func jobRecordFor(j queue.Job, env result.ResultEnvelope, disp queue.Disposition) observe.JobRecord {
	verdict := string(moderation.VerdictError)
	switch {
	case env.Result != nil && disp == queue.Ack:
		verdict = string(env.Result.Overall.Verdict)
	case env.Result == nil && disp == queue.Ack:
		verdict = "skip" // gated empty-video override: acked, no verdict
	}
	// The envelope's Source is the RECORDED one: for a url job that is the
	// redacted ref, never the presigned original sitting in j.Source.Ref.
	// Falling back to the job's own ref is safe only for non-url kinds.
	ref, mediaType := env.Source.Ref, env.Source.MediaType
	if ref == "" && j.Source.Kind != "url" {
		ref, mediaType = j.Source.Ref, j.Source.MediaType
	}
	rec := observe.JobRecord{
		ID:         string(j.ID),
		Ref:        ref,
		MediaType:  mediaType,
		Verdict:    verdict,
		FinishedAt: env.FinishedAt,
		DurationMS: env.FinishedAt.Sub(env.StartedAt).Milliseconds(),
	}
	if env.Result == nil {
		return rec
	}
	overall := env.Result.Overall
	if overall.TopCategory != nil {
		rec.TopCategory = string(*overall.TopCategory)
	}
	rec.MaxScore = overall.MaxScore
	rec.Confidence = overall.Confidence
	rec.FramesScanned = len(env.Result.Frames)
	for _, fr := range env.Result.Frames {
		if slices.ContainsFunc(fr.Categories, func(c moderation.CategoryResult) bool { return c.Flagged }) {
			rec.FramesFlagged++
		}
	}
	return rec
}
