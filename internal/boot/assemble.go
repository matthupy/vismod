package boot

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/vismod/vismod/internal/audit"
	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/fetch"
	"github.com/vismod/vismod/internal/frames"
	"github.com/vismod/vismod/internal/moderate"
	"github.com/vismod/vismod/internal/observe"
	"github.com/vismod/vismod/internal/pipeline"
	"github.com/vismod/vismod/internal/result"
	"github.com/vismod/vismod/pkg/moderation"
)

// buildModerator resolves the single active Moderator from config. An unset
// or unknown adapter.name fails fast, listing the registered names. There
// is deliberately no fallback model: a stand-in that scored everything
// benign would be a silent allow (invariant 1).
func buildModerator(cfg config.Config) (moderation.Moderator, error) {
	return moderate.New(cfg.Adapter.Name, moderate.AdapterConfig{
		Options: cfg.Adapter.Options,
		Secret:  config.Secret(),
		// The RAW mode: Load resolves it away for the runtime map, but an
		// adapter whose scores are only meaningful under one mode has to
		// refuse the others at construction.
		ProviderThresholdMode: cfg.ProviderThresholds.Mode,
	})
}

// newFetcher builds the url-source fetcher. Construction IS boot
// validation: a bad allow-list fails here.
func newFetcher(cfg config.Config) (pipeline.SourceFetcher, error) {
	f, err := fetch.New(fetch.Config{
		AllowHosts:        cfg.Source.URL.AllowHosts,
		AllowPrivateHosts: cfg.Source.URL.AllowPrivateHosts,
		MaxBytes:          cfg.Source.URL.MaxBytes,
		Timeout:           cfg.Source.URL.Timeout,
		MaxAttempts:       cfg.Source.URL.MaxAttempts,
		AllowedMediaTypes: cfg.Source.URL.AllowedMediaTypes,
	})
	if err != nil {
		return nil, err
	}
	if f == nil {
		// fetch.New does not currently return a nil Fetcher, but if it ever
		// does again, returning the typed nil *Fetcher would produce a
		// non-nil interface holding a nil pointer, so pipeline's
		// `p.Fetcher == nil` would be false and url jobs would panic
		// instead of erroring. Do not simplify this away.
		return nil, nil
	}
	return f, nil
}

// fetchRecorder adapts the fetch metrics to pipeline.OnFetch, keeping
// Prometheus out of the pipeline package. reason is always a value from
// fetch.Reason's fixed label set, never an error string.
func fetchRecorder(m *observe.Metrics) func(time.Duration, int64, string) {
	if m == nil {
		return nil
	}
	return func(d time.Duration, n int64, reason string) {
		m.FetchSeconds.Observe(d.Seconds())
		if n > 0 {
			m.FetchBytesTotal.Add(float64(n))
		}
		if reason != "" {
			m.FetchFailuresTotal.WithLabelValues(reason).Inc()
		}
	}
}

// buildPipeline assembles the per-job pipeline around the active model.
func buildPipeline(cfg config.Config, mod moderation.Moderator, sink result.Sink, auditLog *audit.Log, f pipeline.SourceFetcher, log *slog.Logger) *pipeline.Pipeline {
	p := &pipeline.Pipeline{
		Moderator:   mod,
		Sink:        sink,
		Fetcher:     f,
		Thresholds:  cfg.Thresholds,
		Concurrency: cfg.Frames.Concurrency,
		ModelID: result.ModelIdentity{
			Adapter:      mod.Name(),
			ModelVersion: ModelVersion(mod),
			ConfigHash:   config.ConfigHash(mod.Name(), ModelVersion(mod), cfg.Thresholds),
		},
		Log: log,
	}
	if auditLog != nil {
		p.Audit = auditLog
		p.Events = auditLog
	}
	p.AllowEmptyVideoSkip = cfg.Failsafe.AllowEmptyVideoSkip
	p.Dedup = cfg.Frames.Dedup.Enabled
	p.DedupThreshold = cfg.Frames.Dedup.HammingThreshold
	p.MaxScanFrames = cfg.FFmpeg.MaxFrames
	return p
}

// newFrameSource builds the FFmpeg frame source (direct ffmpeg/ffprobe
// via os/exec, workflow-driven).
func newFrameSource(cfg config.Config, log *slog.Logger) frames.FrameSource {
	return frames.NewFFmpegSource(cfg.FFmpeg, log)
}

// ValidateExtraction is the §F.2 boot validation for the extraction path:
// binaries present + every workflow passes the security guardrails.
func ValidateExtraction(cfg config.Config) error {
	if err := frames.ValidateBinaries(cfg.FFmpeg); err != nil {
		return fmt.Errorf("boot validation: %w", err)
	}
	if err := frames.ValidateAll(cfg.FFmpeg); err != nil {
		return fmt.Errorf("boot validation: %w", err)
	}
	return nil
}

// providerLabeler lets an adapter declare the provider labels it can emit,
// without widening the public Moderator interface and without reusing
// Caps.Categories (which holds canonical categories, not provider labels).
type providerLabeler interface{ ProviderLabels() []string }

// validateProviderLabelBoot refuses to start when an adapter can emit a
// provider label that has no KEY under provider_thresholds.labels.
//
// Why this exists: in override mode there is no category or default rung
// left in the ResolveFor chain, so a label with no entry has no flag_at and
// no block_at — it can never flag and never block. A single typo, or a
// model taxonomy bump, therefore disarms a hazard with nothing logged and
// nothing failing. config.Load cannot check this: Load runs BEFORE the
// adapter exists (buildModerator builds the Moderator from the loaded
// config), so the check belongs here, after buildModerator.
//
// The check is on key presence, NOT value: an entry with both fields nil is
// a valid "deliberately unarmed", which is a decision the operator wrote
// down, and it still lands in the merged map so config_hash changes and the
// decision stays attributable.
func validateProviderLabelBoot(cfg config.Config, mod moderation.Moderator) error {
	labeler, ok := mod.(providerLabeler)
	if !ok {
		return nil
	}
	configured := make(map[string]bool, len(cfg.ProviderThresholds.Labels))
	for k := range cfg.ProviderThresholds.Labels {
		configured[strings.ToLower(k)] = true
	}
	// config.Load folds these into Labels, but read them directly too: this
	// check must not depend on that folding still happening.
	for _, k := range cfg.ProviderThresholds.UnarmedLabels {
		configured[strings.ToLower(strings.TrimSpace(k))] = true
	}
	var missing []string
	for _, label := range labeler.ProviderLabels() {
		if !configured[strings.ToLower(label)] {
			missing = append(missing, label)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return fmt.Errorf("adapter %q can emit provider label(s) %v with no entry under provider_thresholds.labels: in override mode such a label has no flag_at and no block_at, so it can never flag or block. Add a key per label (an entry with no fields set is a valid \"deliberately unarmed\")",
		mod.Name(), missing)
}

// ModelVersioner lets adapters expose their pinned API/model version for
// the audit ModelIdentity without widening the public Moderator interface.
type ModelVersioner interface{ ModelVersion() string }

// UnversionedModel is what ModelIdentity records when nothing in the chain
// declares a version. serve's decorator guard names it in the error it
// refuses to boot with, so the two must not drift apart.
const UnversionedModel = "unversioned"

// ModelVersion is the version ModelIdentity records for m.
func ModelVersion(m moderation.Moderator) string {
	if v, ok := m.(ModelVersioner); ok {
		return v.ModelVersion()
	}
	return UnversionedModel
}

func openAudit(cfg config.Config) (*audit.Log, error) {
	if !cfg.Audit.Enabled {
		return nil, nil
	}
	l, err := audit.Open(cfg.Audit.Path, nil)
	if err != nil {
		return nil, fmt.Errorf("audit log: %w", err)
	}
	return l, nil
}
