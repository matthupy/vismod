package cli

import (
	"context"
	"testing"
	"time"

	"github.com/vismod/vismod/internal/config"
)

// serveConfig puts every listener on an ephemeral loopback port.
func serveConfig() config.Config {
	c := scanConfig()
	c.MetricsAddr = "127.0.0.1:0"
	c.IntakeAddr = "127.0.0.1:0"
	c.Queue.DrainTimeout = 3 * time.Second
	return c
}

// TestRunServeFailsFastOnBadConfig covers the cobra-facing wrapper: it must
// read the package-level config, boot from it, and return the boot error
// rather than starting a worker.
func TestRunServeFailsFastOnBadConfig(t *testing.T) {
	c := serveConfig()
	c.Adapter.Name = "not-a-vendor"
	withConfig(t, c)
	if err := runServe(context.Background()); err == nil {
		t.Fatal("runServe started with an unregistered adapter")
	}
}

// TestRunServeDrainsOnCancel: the signal path. runServe wraps the parent
// context with signal.NotifyContext, so cancelling the parent must still
// reach the drain — a lost cancellation would leave SIGTERM unhandled and
// the pod would be killed mid-job.
func TestRunServeDrainsOnCancel(t *testing.T) {
	withConfig(t, serveConfig())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServe(ctx) }()

	time.Sleep(200 * time.Millisecond) // let the worker pool come up
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runServe = %v, want a clean drain", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("runServe ignored parent cancellation")
	}
}
