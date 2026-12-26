// Package moderatetest is test support: a credential-free adapter and the
// config that selects it. Importing it REGISTERS that adapter, so nothing
// outside a _test.go file may import it — a scripted model in the shipped
// binary would be a model that answers "allow" without looking.
package moderatetest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/moderate"
	"github.com/vismod/vismod/pkg/moderation"
)

const (
	// Name is the registry name Scripted is selected by.
	Name = "cli-test"
	// Version is the ModelVersion Scripted reports.
	Version = "cli-test-v1"
)

// Scripted is an adapter, registered as Name,  whose verdict is decided by the
// CONTENT of the input file, so one registration covers allow, block and
// provider-failure inputs in the same scan — which is what the exit-code
// precedence rules need (2 outranks 1 outranks 0).
type Scripted struct{}

func (Scripted) Name() string         { return Name }
func (Scripted) ModelVersion() string { return Version }
func (Scripted) Close() error         { return nil }

func (Scripted) Capabilities() moderation.Caps {
	return moderation.Caps{
		MaxImageBytes: 32 << 20,
		Categories:    []moderation.Category{moderation.CategoryViolence},
	}
}

func (Scripted) AnalyzeImage(_ context.Context, img moderation.Image) (moderation.NormalizedResult, error) {
	body := string(img.Bytes)
	if strings.HasPrefix(body, "ERROR") {
		return moderation.NormalizedResult{}, errors.New("scripted provider failure")
	}
	score := 0.01
	if strings.HasPrefix(body, "BLOCK") {
		score = 0.99 // above the 0.8 default block_at
	}
	return moderation.NormalizedResult{
		Provider: Name,
		Frames: []moderation.FrameResult{{
			Status: moderation.FrameOK,
			Categories: []moderation.CategoryResult{{
				Category:      moderation.CategoryViolence,
				ProviderLabel: "cli-test/violence",
				Score:         &score,
				ScoreOrigin:   moderation.OriginProbability,
			}},
		}},
	}, nil
}

func init() {
	moderate.Register(Name, func(moderate.AdapterConfig) (moderation.Moderator, error) {
		return Scripted{}, nil
	})
}

// Config is a credential-free setup: the scripted adapter, audit
// off, stdout sink. Callers enable audit or change the adapter as needed.
func Config() config.Config {
	c := config.Defaults()
	c.Adapter = config.AdapterSection{Name: Name}
	c.Audit = config.AuditConfig{Enabled: false}
	c.LogLevel = "error"
	return c
}

// WriteInput creates an input file whose first bytes drive the scripted
// adapter's verdict. The extension decides image vs video, so keep it .jpg
// to stay off the ffmpeg path.
func WriteInput(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatalf("write input: %v", err)
	}
	return p
}
