// Package boot assembles everything a vismod process needs before it can
// score a job, in the one order that is safe, and releases it again.
//
// It exists because `vismod scan` and `vismod serve` need the same stack —
// adapter, label check, audit log, sinks, fetcher, pipeline — and the
// ORDER of that assembly is where the fail-safe posture lives: a boot
// check that runs after a wrapper is a check that silently stopped
// checking. Two hand-written copies of the sequence can drift; one cannot.
//
// Adapters are linked into the binary from this package (adapters.go), so
// any caller that can Open a stack has the same set of vendors available.
package boot

import (
	"fmt"
	"io"
	"log/slog"

	"github.com/vismod/vismod/internal/audit"
	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/observe"
	"github.com/vismod/vismod/internal/pipeline"
	"github.com/vismod/vismod/pkg/moderation"
)

// Options is what varies between the callers of Open.
type Options struct {
	// Stdout receives the envelopes of every `type: stdout` sink.
	Stdout io.Writer
	Log    *slog.Logger
	// Metrics instruments the moderator, the sinks and the fetcher. Nil is
	// the one-shot CLI: nothing scrapes it, so nothing is counted.
	Metrics *observe.Metrics
	// Decorate wraps the ONE Moderator this process builds (invariant 8).
	// It is handed the adapter itself: after the provider-label check, so a
	// wrapper cannot disarm it, and before instrumentation and the pipeline,
	// so the wrapper sees every call that is billed. Nil means no wrapping.
	// An error refuses to boot.
	Decorate func(moderation.Moderator) (moderation.Moderator, error)
}

// Stack is an assembled, validated pipeline and the resources behind it.
type Stack struct {
	// Moderator is what the pipeline calls: the adapter plus any decorator
	// and instrumentation.
	Moderator moderation.Moderator
	Pipeline  *pipeline.Pipeline

	log        *slog.Logger
	auditLog   *audit.Log
	closeSinks func() error
}

// Open performs the assembly. Every failure is a boot failure: the caller
// gets an error, no Stack, and nothing left open.
//
// Extraction is NOT validated here, because an image-only scan does not
// need ffmpeg. A caller that may see video calls ValidateExtraction first.
func Open(cfg config.Config, opts Options) (_ *Stack, err error) {
	s := &Stack{log: opts.Log}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()

	if s.Moderator, err = buildModerator(cfg); err != nil {
		return nil, err
	}
	// After buildModerator: the declaration lives on the adapter, so this
	// cannot run in config.Load. Before instrumentation AND before any
	// caller-supplied decorator: the instrumentation wrapper forwards
	// ModelVersion() but NOT ProviderLabels(), and a decorator is free to
	// forward neither, so asserting it here keeps the check independent of
	// what a wrapper happens to forward. A boot check that reads an optional
	// interface off a wrapper is a check that silently stops checking.
	if err = validateProviderLabelBoot(cfg, s.Moderator); err != nil {
		return nil, fmt.Errorf("boot validation: %w", err)
	}
	if opts.Decorate != nil {
		// Assigned only on success: a refused decorator must leave the
		// adapter in place for Close to release.
		decorated, derr := opts.Decorate(s.Moderator)
		if derr != nil {
			return nil, derr
		}
		s.Moderator = decorated
	}
	if opts.Metrics != nil {
		s.Moderator = observe.InstrumentModerator(s.Moderator, opts.Metrics)
	}

	if s.auditLog, err = openAudit(cfg); err != nil {
		return nil, err
	}
	sink, closeSinks, err := buildSinks(cfg, opts.Stdout, opts.Metrics, opts.Log)
	if err != nil {
		return nil, err
	}
	s.closeSinks = closeSinks
	fetcher, err := newFetcher(cfg)
	if err != nil {
		return nil, err
	}

	s.Pipeline = buildPipeline(cfg, s.Moderator, sink, s.auditLog, fetcher, opts.Log)
	s.Pipeline.FrameSource = newFrameSource(cfg, opts.Log)
	s.Pipeline.OnFetch = fetchRecorder(opts.Metrics)
	return s, nil
}

// Close releases everything Open acquired. The audit log and the sinks are
// the two that can lose the tail of the record, so their failures are
// logged rather than swallowed.
func (s *Stack) Close() {
	if s.Moderator != nil {
		_ = s.Moderator.Close()
	}
	if s.auditLog != nil {
		// A failed close on the audit log means the last decision may not
		// have reached disk, and an audit trail that silently loses its
		// tail is worse than one that admits the gap.
		if err := s.auditLog.Close(); err != nil {
			s.log.Error("closing audit log failed", "err", err)
		}
	}
	if s.closeSinks != nil {
		if err := s.closeSinks(); err != nil {
			s.log.Error("closing result sinks failed", "err", err)
		}
	}
}
