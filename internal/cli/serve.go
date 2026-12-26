package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/vismod/vismod/internal/serve"
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the long-running moderation worker",
	Long: `serve consumes the configured job queue with a fixed worker pool,
exposes /metrics, /healthz and /readyz on metrics_addr, and (for the
memory driver) a local HTTP intake on intake_addr (POST /jobs).

Scale-out model: each replica runs a fixed pool of queue.workers
goroutines; horizontal scale comes from adding replicas driven by the
vismod_queue_depth metric (KEDA/HPA). Multi-replica requires
queue.driver=redis.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runServe(cmd.Context())
	},
}

func init() { rootCmd.AddCommand(serveCmd) }

// runServe boots the worker and runs it until a signal arrives.
func runServe(parent context.Context) error {
	// The signal handler is this command's job, not serve.Serve's: an in-process
	// caller owns its own process's signals, and a library call that claimed
	// SIGINT behind its back would fight whoever else installed one.
	//
	// It is installed BEFORE the boot Serve performs, so a SIGTERM arriving
	// during a slow boot drains rather than killing the process mid-wiring.
	// Boot itself does not take a context, so a signal cannot interrupt a
	// boot that is already hung; it takes effect as soon as boot returns.
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return serve.Serve(ctx, cfg)
}
