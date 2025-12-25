package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/eci-rescheduler/pkg/controller"
)

var (
	version   = "dev"
	gitCommit = "unknown"
	buildDate = "unknown"
)

func main() {
	opts := controller.Options{}

	rootCmd := &cobra.Command{
		Use:   "eci-rescheduler",
		Short: "ECI Rescheduler - Migrate pods from ECI back to ECS",
		Long: `ECI Rescheduler is a Kubernetes controller that automatically migrates
pods running on ECI (Elastic Container Instance) back to ECS (Elastic Compute Service)
when ECS resources become available.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctrl, err := controller.NewController(opts)
			if err != nil {
				return fmt.Errorf("failed to create controller: %w", err)
			}
			return ctrl.Run(opts)
		},
	}

	// 版本命令
	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("ECI Rescheduler\n")
			fmt.Printf("  Version:    %s\n", version)
			fmt.Printf("  Git Commit: %s\n", gitCommit)
			fmt.Printf("  Build Date: %s\n", buildDate)
		},
	}
	rootCmd.AddCommand(versionCmd)

	// 配置参数
	rootCmd.Flags().StringVar(&opts.ConfigPath, "config", "/etc/eci-rescheduler/config.yaml",
		"Path to configuration file")
	rootCmd.Flags().StringVar(&opts.KubeConfig, "kubeconfig", "",
		"Path to kubeconfig file (uses in-cluster config if not specified)")
	rootCmd.Flags().BoolVar(&opts.LeaderElect, "leader-elect", true,
		"Enable leader election for controller")
	rootCmd.Flags().StringVar(&opts.LeaderLockName, "leader-lock-name", "eci-rescheduler-lock",
		"Name of the leader election lock")
	rootCmd.Flags().StringVar(&opts.LeaderLockNS, "leader-lock-namespace", "kube-system",
		"Namespace for leader election lock")
	rootCmd.Flags().StringVar(&opts.MetricsAddr, "metrics-addr", ":8080",
		"Address to serve Prometheus metrics")
	rootCmd.Flags().StringVar(&opts.HealthAddr, "health-addr", ":8081",
		"Address to serve health checks")

	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
