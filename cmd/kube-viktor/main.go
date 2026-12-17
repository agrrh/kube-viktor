// Command kube-viktor is the entry point of the Kubernetes eviction
// controller: it loads the configuration, wires the selector, metrics
// analyzer and evictor into the controller loop and runs until the loop
// finishes or SIGINT/SIGTERM cancels the context.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/agrrh/kube-viktor/internal/config"
	"github.com/agrrh/kube-viktor/internal/controller"
	"github.com/agrrh/kube-viktor/internal/kubeconf"
	"github.com/agrrh/kube-viktor/internal/podevictor"
	"github.com/agrrh/kube-viktor/internal/podmetricsanalyzer"
	"github.com/agrrh/kube-viktor/internal/podselector"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config error:", err)
		os.Exit(1)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, log); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}

// run assembles the controller and runs the loop until the context is
// cancelled (or, for runOnce, until a single iteration completes).
func run(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	log.Info("Initializing loop") // lifecycle notice, not an error
	restConfig, err := kubeconf.Load(cfg.KubeconfigFile)
	if err != nil {
		return err
	}
	cs, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return err
	}

	selector := podselector.New(cs, cfg.LabelsSelector, log)
	selector.Start(ctx)

	analyzer := podmetricsanalyzer.New(cfg.PromAddress, cfg.PromQuery, cfg.PromQueryThreshold, cfg.TrustedQueryOverrides, log)

	evictor, err := podevictor.NewFromClientset(cs, cfg.HandleAction, log)
	if err != nil {
		return err
	}

	delay := time.Duration(cfg.LoopDelaySeconds) * time.Second
	ctrl := controller.New(selector, analyzer, evictor, delay, cfg.RunOnce, log)
	ctrl.Run(ctx)
	return nil
}
