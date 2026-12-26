// Package cli is the cobra command tree: flags, config loading, exit codes.
// It holds no assembly of its own — internal/boot builds the stack a command
// runs on, and internal/serve owns the long-running worker.
package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/vismod/vismod/internal/config"
)

var (
	cfgPath string
	cfg     config.Config
)

var rootCmd = &cobra.Command{
	Use:   "vismod",
	Short: "vismod — open-source visual content moderation pipeline",
	Long: `vismod scans images and video for harmful content using a pluggable
visual-moderation model, normalizes provider outputs into one common
scoring schema, and runs as a one-shot CLI or a long-running worker.`,
	SilenceUsage:  true,
	SilenceErrors: true,
	PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
		// version/healthcheck don't need config.
		switch cmd.Name() {
		case "version", "healthcheck":
			return nil
		}
		var err error
		cfg, err = config.Load(cfgPath)
		if err != nil {
			return err
		}
		return nil
	},
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&cfgPath, "config", "c", "", "path to config yaml (env VISMOD_* overlays it)")
}

// Execute runs the CLI.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}
}
