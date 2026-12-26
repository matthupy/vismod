package jobspec

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/queue"
)

// TestMediaTypeFor decides whether a job goes through frame extraction at
// all. A video classified as an image is scanned as a single still — one
// frame's worth of coverage on an asset that needed many.
func TestMediaTypeFor(t *testing.T) {
	video := []string{
		"a.mp4", "a.mov", "a.mkv", "a.webm", "a.avi",
		"a.m4v", "a.mpg", "a.mpeg", "a.ts",
		"A.MP4", "clip.MoV", // extension case must not decide this
		filepath.Join("some", "dir", "clip.mp4"),
	}
	for _, p := range video {
		if got := MediaTypeFor(p); got != "video" {
			t.Errorf("MediaTypeFor(%q) = %q, want video", p, got)
		}
	}

	image := []string{"a.jpg", "a.jpeg", "a.png", "a.webp", "a.gif", "noext", "", "a.mp4.jpg"}
	for _, p := range image {
		if got := MediaTypeFor(p); got != "image" {
			t.Errorf("MediaTypeFor(%q) = %q, want image", p, got)
		}
	}
}

// TestValidateDedupThreshold bounds the per-job override against the
// operator's configured ceiling. A caller may DISABLE dedup (-1) or TIGHTEN
// it, never loosen it: at the dHash width of 64 bits every pair of frames is
// within distance 64, so an unbounded override collapses an entire video into
// its first frame and the verdict is decided by whatever that frame shows.
func TestValidateDedupThreshold(t *testing.T) {
	ptr := func(v int) *int { return &v }
	const ceiling = 8

	for _, v := range []*int{nil, ptr(-1), ptr(0), ptr(1), ptr(7), ptr(ceiling)} {
		if err := validateDedupThreshold(v, ceiling); err != nil {
			t.Errorf("validateDedupThreshold(%v, %d) = %v, want nil", v, ceiling, err)
		}
	}
	// Above the ceiling is a loosening, and the old 0..64 bound let it through.
	for _, v := range []*int{ptr(-2), ptr(ceiling + 1), ptr(64), ptr(65), ptr(1000)} {
		if err := validateDedupThreshold(v, ceiling); err == nil {
			t.Errorf("validateDedupThreshold(%d, %d) accepted a loosening override", *v, ceiling)
		}
	}
}

// TestValidateDedupThresholdMentionsCeiling: the 400 an API caller gets must
// name the bound they exceeded, or "dedup_threshold rejected" reads as a
// vismod bug rather than as operator policy.
func TestValidateDedupThresholdMentionsCeiling(t *testing.T) {
	v := 40
	err := validateDedupThreshold(&v, 8)
	if err == nil {
		t.Fatal("validateDedupThreshold(40, 8) = nil, want an error")
	}
	if !strings.Contains(err.Error(), "8") {
		t.Errorf("error %q does not name the configured ceiling", err)
	}
}

// TestValidateWorkflowSelection: an unknown workflow name must be refused,
// and the error must list what IS configured — a typo'd workflow otherwise
// reads as "vismod is broken" rather than "you meant keyframes".
func TestValidateWorkflowSelection(t *testing.T) {
	cfg := config.Config{FFmpeg: config.FFmpegConfig{
		Workflows: map[string]config.WorkflowConfig{
			"keyframes": {}, "uniform": {}, "scene_change": {},
		},
	}}

	if err := validateWorkflowSelection(cfg, nil); err != nil {
		t.Errorf("empty selection (= configured default) must be valid: %v", err)
	}
	if err := validateWorkflowSelection(cfg, []string{"keyframes", "uniform"}); err != nil {
		t.Errorf("configured workflows rejected: %v", err)
	}

	err := validateWorkflowSelection(cfg, []string{"keyframes", "keyfrmes"})
	if err == nil {
		t.Fatal("an unknown workflow must be refused at validation")
	}
	if !strings.Contains(err.Error(), "keyfrmes") {
		t.Errorf("error should name the offending workflow: %v", err)
	}
	for _, known := range []string{"keyframes", "scene_change", "uniform"} {
		if !strings.Contains(err.Error(), known) {
			t.Errorf("error should list configured workflow %q: %v", known, err)
		}
	}
}

// TestOverridesValidate: both submission paths rely on this one call to
// apply every bound, so each override must be able to fail it on its own,
// and what comes back must be the form that is safe to put on a job.
func TestOverridesValidate(t *testing.T) {
	cfg := config.Defaults()
	ptr := func(v int) *int { return &v }

	bad := map[string]Overrides{
		"unknown workflow":    {Workflows: []string{"no-such-workflow"}},
		"loosened dedup":      {DedupThreshold: ptr(cfg.Frames.Dedup.HammingThreshold + 1)},
		"metadata not object": {Metadata: []byte(`"text"`)},
	}
	for name, o := range bad {
		if _, err := o.Validate(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	got, err := Overrides{
		Workflows:      []string{"keyframe"},
		DedupThreshold: ptr(-1),
		Metadata:       []byte(`{ "id" : 7 }`),
	}.Validate(cfg)
	if err != nil {
		t.Fatalf("valid overrides rejected: %v", err)
	}
	if string(got.Metadata) != `{"id":7}` {
		t.Errorf("metadata = %s, want the compacted form", got.Metadata)
	}
	if len(got.Workflows) != 1 || got.Workflows[0] != "keyframe" || got.DedupThreshold == nil || *got.DedupThreshold != -1 {
		t.Errorf("overrides changed in validation: %+v", got)
	}

	// Compared through reflection so that an override added later without a
	// matching line in Apply fails here.
	var j queue.Job
	got.Apply(&j)
	want, job := reflect.ValueOf(got), reflect.ValueOf(j)
	for i := range want.NumField() {
		name := want.Type().Field(i).Name
		if !reflect.DeepEqual(job.FieldByName(name).Interface(), want.Field(i).Interface()) {
			t.Errorf("Apply dropped %s", name)
		}
	}
}
