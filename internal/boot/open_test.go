package boot

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/moderate"
	"github.com/vismod/vismod/internal/moderate/moderatetest"
	"github.com/vismod/vismod/pkg/moderation"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// closeCounter records that Open released the adapter it built.
type closeCounter struct{ moderatetest.Scripted }

var adapterCloses atomic.Int64

func (closeCounter) Close() error {
	adapterCloses.Add(1)
	return nil
}

func init() {
	moderate.Register("boot-test-closes", func(moderate.AdapterConfig) (moderation.Moderator, error) {
		return closeCounter{}, nil
	})
}

// TestOpenReleasesEverythingOnFailure fails the assembly at each step past
// the adapter that can fail (the fetcher cannot today) and asserts the resources opened BEFORE that step are
// released. A leaked audit handle is the one that bites: the operator fixes
// the config, retries in-process, and two writers now share one hash chain.
//
// The audit log is checked by removing it, which Windows refuses while a
// handle is open; elsewhere the adapter's close count carries the test.
func TestOpenReleasesEverythingOnFailure(t *testing.T) {
	refused := errors.New("refused")
	cases := []struct {
		name string
		mut  func(*config.Config, *Options)
	}{
		{"provider labels", func(c *config.Config, _ *Options) { c.Adapter.Name = "boot-test-labels" }},
		{"decorator", func(_ *config.Config, o *Options) {
			o.Decorate = func(moderation.Moderator) (moderation.Moderator, error) { return nil, refused }
		}},
		{"audit", func(c *config.Config, _ *Options) { c.Audit.Path = t.TempDir() }},
		{"sinks", func(c *config.Config, _ *Options) { c.Output.Sinks = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := moderatetest.Config()
			c.Adapter.Name = "boot-test-closes"
			auditPath := filepath.Join(t.TempDir(), "audit.log")
			c.Audit = config.AuditConfig{Enabled: true, Path: auditPath}
			opts := Options{Stdout: io.Discard, Log: testLogger()}
			tc.mut(&c, &opts)

			before := adapterCloses.Load()
			s, err := Open(c, opts)
			if err == nil {
				s.Close()
				t.Fatal("Open succeeded on a config it must refuse")
			}
			if s != nil {
				t.Error("Open returned both a stack and an error")
			}
			if got := adapterCloses.Load() - before; got != 1 {
				t.Errorf("adapter closed %d times, want 1", got)
			}
			if err := os.Remove(auditPath); err != nil && !os.IsNotExist(err) {
				t.Errorf("the audit log is still open after a failed boot: %v", err)
			}
		})
	}
}

// labelDeclarer can emit a label no config here has an entry for.
type labelDeclarer struct{ closeCounter }

func (labelDeclarer) ProviderLabels() []string { return []string{"boot-test/unconfigured"} }

func init() {
	moderate.Register("boot-test-labels", func(moderate.AdapterConfig) (moderation.Moderator, error) {
		return labelDeclarer{}, nil
	})
}

// TestCloseReportsLostTails: a file that fails to close may have lost its
// last record, and Close has no error to return, so the log is the only trail.
func TestCloseReportsLostTails(t *testing.T) {
	var logged countingHandler
	c := moderatetest.Config()
	c.Audit = config.AuditConfig{Enabled: true, Path: filepath.Join(t.TempDir(), "audit.log")}
	c.Output.Sinks = []config.SinkConfig{{Type: "file", Path: filepath.Join(t.TempDir(), "out.jsonl")}}
	s, err := Open(c, Options{Stdout: io.Discard, Log: slog.New(&logged)})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	s.Close()
	if n := logged.errors.Load(); n != 0 {
		t.Fatalf("a clean close logged %d errors", n)
	}
	// Closing the already-closed files is the portable way to make both
	// closes fail.
	s.Close()
	if n := logged.errors.Load(); n != 2 {
		t.Errorf("logged %d errors for two failed closes, want 2: a lost tail must not be silent", n)
	}
}

// countingHandler counts error-level records.
type countingHandler struct{ errors atomic.Int64 }

func (h *countingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countingHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *countingHandler) WithGroup(string) slog.Handler            { return h }
func (h *countingHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		h.errors.Add(1)
	}
	return nil
}
