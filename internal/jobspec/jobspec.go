// Package jobspec holds the rules for what a submitter may ask of ONE job.
//
// `vismod scan` and the POST /jobs intake accept the same per-job
// overrides, and the bounds on them are a safety property rather than
// input hygiene (see validateDedupThreshold). Both go through
// Overrides.Validate so neither entrance can end up the laxer one.
package jobspec

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/queue"
)

var videoExts = map[string]bool{
	".mp4": true, ".mov": true, ".mkv": true, ".webm": true,
	".avi": true, ".m4v": true, ".mpg": true, ".mpeg": true, ".ts": true,
}

// MediaTypeFor infers "video" or "image" from a path's extension. It decides
// whether a job goes through frame extraction at all.
func MediaTypeFor(path string) string {
	if videoExts[strings.ToLower(filepath.Ext(path))] {
		return "video"
	}
	return "image"
}

// Overrides are the optional per-job settings. The zero value inherits the
// configuration for everything.
type Overrides struct {
	// Workflows selects the extraction workflows; frames are their union.
	// Empty means the configured default.
	Workflows []string
	// DedupThreshold overrides frames.dedup: nil inherits, -1 disables,
	// 0..frames.dedup.hamming_threshold enables at that distance.
	DedupThreshold *int
	// Metadata is opaque caller JSON echoed back on the result envelope.
	Metadata json.RawMessage
}

// Validate checks o against cfg and returns the overrides to put on the
// job, with Metadata in its compacted, size-checked form. The pipeline
// checks again at execution, because a job can reach a shared queue without
// passing through either caller of this.
func (o Overrides) Validate(cfg config.Config) (Overrides, error) {
	if err := validateWorkflowSelection(cfg, o.Workflows); err != nil {
		return Overrides{}, err
	}
	if err := validateDedupThreshold(o.DedupThreshold, cfg.Frames.Dedup.HammingThreshold); err != nil {
		return Overrides{}, err
	}
	meta, err := queue.ValidateMetadata(o.Metadata)
	if err != nil {
		return Overrides{}, err
	}
	o.Metadata = meta
	return o, nil
}

// Apply puts validated overrides on j. Both submission paths go through it,
// so a new override cannot be accepted by one and then silently dropped.
func (o Overrides) Apply(j *queue.Job) {
	j.Workflows, j.DedupThreshold, j.Metadata = o.Workflows, o.DedupThreshold, o.Metadata
}

// validateDedupThreshold bounds a per-job dedup override against the
// operator's configured ceiling: nil inherits the config; -1 disables;
// 0..ceiling enables at that Hamming distance.
//
// The upper bound is the CONFIGURED threshold, not the dHash width. A
// caller may tighten dedup or switch it off, never loosen it: any pair of
// 64-bit dHashes is within distance 64, so a wide-open override would
// collapse an entire video into its first frame and let that one frame
// decide the verdict. The pipeline re-clamps at execution.
func validateDedupThreshold(v *int, ceiling int) error {
	if v == nil {
		return nil
	}
	if *v < -1 || *v > ceiling {
		return fmt.Errorf("dedup_threshold must be -1 (disable) or 0..%d (frames.dedup.hamming_threshold), got %d", ceiling, *v)
	}
	return nil
}

// validateWorkflowSelection checks a per-job workflow selection against
// the configured (and guardrail-validated) workflow set.
func validateWorkflowSelection(cfg config.Config, names []string) error {
	for _, name := range names {
		if _, ok := cfg.FFmpeg.Workflows[name]; !ok {
			known := make([]string, 0, len(cfg.FFmpeg.Workflows))
			for k := range cfg.FFmpeg.Workflows {
				known = append(known, k)
			}
			sort.Strings(known)
			return fmt.Errorf("unknown workflow %q (configured: %v)", name, known)
		}
	}
	return nil
}
