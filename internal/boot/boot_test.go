package boot

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/moderate/moderatetest"
)

// TestBuildModeratorRequiresAdapterName: real adapters are registered
// (adapters.go blank-imports them), and an unset adapter.name must fail
// fast at boot rather than start a worker that
// cannot score anything.
func TestBuildModeratorRequiresAdapterName(t *testing.T) {
	_, err := buildModerator(config.Config{})
	if err == nil {
		t.Fatal("an unset adapter.name must fail fast once adapters are registered")
	}
	if !strings.Contains(err.Error(), "microsoft") {
		t.Errorf("the error should list the registered adapter names, got: %v", err)
	}
}

func TestBuildModeratorUnknownAdapter(t *testing.T) {
	cfg := config.Config{Adapter: config.AdapterSection{Name: "not-a-vendor"}}
	if _, err := buildModerator(cfg); err == nil {
		t.Fatal("an unregistered adapter name must fail fast")
	}
}

// TestOpenAuditDisabled: audit is opt-in, and a disabled audit returns a nil
// log rather than an error — buildPipeline treats nil as "no audit".
func TestOpenAuditDisabled(t *testing.T) {
	log, err := openAudit(config.Config{Audit: config.AuditConfig{Enabled: false, Path: "ignored"}})
	if err != nil {
		t.Fatalf("openAudit: %v", err)
	}
	if log != nil {
		t.Error("audit.enabled=false must not open a log")
	}
}

func TestOpenAuditEnabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	log, err := openAudit(config.Config{Audit: config.AuditConfig{Enabled: true, Path: path}})
	if err != nil {
		t.Fatalf("openAudit: %v", err)
	}
	if log == nil {
		t.Fatal("audit.enabled=true returned no log")
	}
	if err := log.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// TestOpenAuditUnwritablePathFails: an audit log that cannot be opened is a
// boot failure. Running without one would produce decisions no one can
// later account for.
func TestOpenAuditUnwritablePathFails(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{Audit: config.AuditConfig{Enabled: true, Path: dir}} // a directory, not a file
	if _, err := openAudit(cfg); err == nil {
		t.Error("an unopenable audit path must fail boot, not run unaudited")
	}
}

// TestModelVersionFallback: adapters that pin a version expose it for the
// audit ModelIdentity; ones that do not must read "unversioned" rather than
// an empty string, so the gap is visible in the trail.
func TestModelVersionFallback(t *testing.T) {
	if got := ModelVersion(moderatetest.Scripted{}); got != moderatetest.Version {
		t.Errorf("modelVersion = %q, want the adapter's pinned version", got)
	}
	if got := ModelVersion(labelingModerator{}); got != "unversioned" {
		t.Errorf("modelVersion = %q, want %q for an adapter with no version", got, "unversioned")
	}
}

func TestNewFrameSourceIsBuilt(t *testing.T) {
	cfg := config.Config{FFmpeg: config.FFmpegConfig{MaxFrames: 4, MaxWidth: 640}}
	if src := newFrameSource(cfg, testLogger()); src == nil {
		t.Error("newFrameSource returned nil; video jobs would panic instead of failing safe")
	}
}

// TestValidateExtractionRejectsMissingBinary: boot validation is what keeps a
// missing ffmpeg from becoming a per-job error on every video hours later.
func TestValidateExtractionRejectsMissingBinary(t *testing.T) {
	cfg := config.Config{FFmpeg: config.FFmpegConfig{
		FFmpegPath:  filepath.Join(t.TempDir(), "no-such-ffmpeg"),
		FFprobePath: filepath.Join(t.TempDir(), "no-such-ffprobe"),
		MaxFrames:   4,
	}}
	if err := ValidateExtraction(cfg); err == nil {
		t.Error("a missing ffmpeg binary must fail boot validation")
	}
}

// url sources are usable with no source.url block at all.
func TestFetcherBootsFromDefaults(t *testing.T) {
	f, err := newFetcher(config.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if f == nil {
		t.Fatal("the default config must still yield a usable fetcher")
	}
}
