package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vismod/vismod/internal/config"
)

// TestWorkflowsListMarksTheDefault: the listing is how an operator learns
// which extraction runs when a job names no workflow. An unmarked default
// makes every custom-workflow decision guesswork.
func TestWorkflowsListMarksTheDefault(t *testing.T) {
	c := scanConfig()
	c.FFmpeg.DefaultWorkflow = "keyframes"
	c.FFmpeg.Workflows = map[string]config.WorkflowConfig{
		"keyframes": {Description: "I-frames only"},
		"uniform":   {Description: "one frame per second"},
	}
	withConfig(t, c)

	var out bytes.Buffer
	workflowsListCmd.SetOut(&out)
	if err := workflowsListCmd.RunE(workflowsListCmd, nil); err != nil {
		t.Fatalf("workflows list: %v", err)
	}
	got := out.String()
	for _, want := range []string{"keyframes", "uniform", "I-frames only", "one frame per second"} {
		if !strings.Contains(got, want) {
			t.Errorf("listing omits %q:\n%s", want, got)
		}
	}
	for line := range strings.SplitSeq(strings.TrimSpace(got), "\n") {
		if strings.Contains(line, "keyframes") && !strings.HasPrefix(line, "*") {
			t.Errorf("the default workflow is not marked: %q", line)
		}
		if strings.Contains(line, "uniform") && strings.HasPrefix(line, "*") {
			t.Errorf("a non-default workflow is marked as default: %q", line)
		}
	}
}

func TestWorkflowsListWithNoneConfigured(t *testing.T) {
	c := scanConfig()
	c.FFmpeg.Workflows = nil
	withConfig(t, c)

	var out bytes.Buffer
	workflowsListCmd.SetOut(&out)
	if err := workflowsListCmd.RunE(workflowsListCmd, nil); err != nil {
		t.Fatalf("workflows list: %v", err)
	}
	if !strings.Contains(out.String(), "no workflows") {
		t.Errorf("an empty workflow set must say so, got: %q", out.String())
	}
}

// TestWorkflowsValidateReportsMissingBinaries: `workflows validate` is the
// gate operators run before shipping a custom workflow. It must fail when
// ffmpeg is absent rather than reporting the templates OK.
func TestWorkflowsValidateReportsMissingBinaries(t *testing.T) {
	c := scanConfig()
	c.FFmpeg.FFmpegPath = filepath.Join(t.TempDir(), "no-such-ffmpeg")
	c.FFmpeg.FFprobePath = filepath.Join(t.TempDir(), "no-such-ffprobe")
	withConfig(t, c)

	var out bytes.Buffer
	workflowsValidateCmd.SetOut(&out)
	if err := workflowsValidateCmd.RunE(workflowsValidateCmd, nil); err == nil {
		t.Fatal("validate passed with no ffmpeg present")
	}
}

// TestWorkflowsValidateRejectsAGuardrailViolation: the guardrails are the
// no-shell trust boundary (invariant 5). A workflow that escapes the
// pipeline-owned WorkDir must fail this command, not fail later per job.
func TestWorkflowsValidateRejectsAGuardrailViolation(t *testing.T) {
	c := scanConfig()
	c.FFmpeg.Workflows = map[string]config.WorkflowConfig{
		"escapes": {Description: "writes outside WorkDir", Args: []string{
			"-i", "{{.Input}}", "http://example.invalid/out.jpg",
		}},
	}
	withConfig(t, c)

	var out bytes.Buffer
	workflowsValidateCmd.SetOut(&out)
	if err := workflowsValidateCmd.RunE(workflowsValidateCmd, nil); err == nil {
		t.Fatal("validate accepted a workflow whose output leaves the WorkDir")
	}
}

// TestAdaptersListsRegisteredNames: the adapters listing is how an operator
// discovers what adapter.name accepts. It must name every registered
// adapter even when one cannot be constructed without credentials —
// hiding it would read as "that vendor is unsupported".
func TestAdaptersLists(t *testing.T) {
	withConfig(t, scanConfig())

	var out bytes.Buffer
	adaptersCmd.SetOut(&out)
	if err := adaptersCmd.RunE(adaptersCmd, nil); err != nil {
		t.Fatalf("adapters: %v", err)
	}
	got := out.String()
	for _, name := range []string{"microsoft", "google", "hive", "shieldgemma"} {
		if !strings.Contains(got, name) {
			t.Errorf("adapter %q missing from the listing:\n%s", name, got)
		}
	}
	// Adapters that need credentials cannot be constructed here; the
	// listing has to say why instead of dropping them.
	if !strings.Contains(got, "capabilities unavailable") {
		t.Errorf("no adapter reported an unavailable-capabilities reason; the listing may be hiding construction failures:\n%s", got)
	}
	// The scripted test adapter constructs cleanly, so its capabilities
	// line proves the success branch also renders.
	if !strings.Contains(got, "max_image_bytes") {
		t.Errorf("no adapter rendered its capabilities:\n%s", got)
	}
}
