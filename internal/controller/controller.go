// Package controller drives the kube-viktor processing loop: suitable Pods
// from the selector are filtered through the metrics analyzer and the
// selected ones are handed to the evictor, mirroring the Python controller.
package controller

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// PodSelector reports the Pods kube-viktor should consider. Satisfied by
// *podselector.Selector.
type PodSelector interface {
	WaitReady(timeout time.Duration)
	SuitablePods() []*corev1.Pod
}

// MetricsAnalyzer decides whether a single Pod should be acted on. Satisfied
// by *podmetricsanalyzer.Analyzer.
type MetricsAnalyzer interface {
	SelectForEviction(ctx context.Context, pod *corev1.Pod) bool
}

// PodEvictor performs the configured action on a selected Pod. Satisfied by
// *podevictor.Evictor.
type PodEvictor interface {
	Handle(ctx context.Context, pod *corev1.Pod)
}

// Controller runs the loop: each iteration lists suitable Pods, selects the
// ones to act on and handles them; iterations are loopDelay apart until
// runOnce or context cancellation stops the loop.
type Controller struct {
	selector  PodSelector
	analyzer  MetricsAnalyzer
	evictor   PodEvictor
	loopDelay time.Duration
	runOnce   bool
	log       *slog.Logger
}

// New builds a Controller from its collaborators. loopDelay is both the
// cache-sync wait in Run and the pause between iterations; runOnce makes Run
// perform a single iteration and return.
func New(selector PodSelector, analyzer MetricsAnalyzer, evictor PodEvictor, loopDelay time.Duration, runOnce bool, log *slog.Logger) *Controller {
	return &Controller{
		selector:  selector,
		analyzer:  analyzer,
		evictor:   evictor,
		loopDelay: loopDelay,
		runOnce:   runOnce,
		log:       log,
	}
}

// LoopBody runs one iteration: suitable Pods are filtered sequentially
// through the analyzer and the selected ones are handled sequentially, then
// the iteration is summarized in the log (mirroring the codetiming.Timer
// decoration of the Python loop_body).
func (c *Controller) LoopBody(ctx context.Context) {
	start := time.Now()

	pods := c.selector.SuitablePods()

	selected := make([]*corev1.Pod, 0, len(pods))
	for _, pod := range pods {
		if c.analyzer.SelectForEviction(ctx, pod) {
			selected = append(selected, pod)
		}
	}

	for _, pod := range selected {
		c.evictor.Handle(ctx, pod)
	}

	c.log.Info(fmt.Sprintf("Listed %d Pod(s), where %d Pod(s) were selected for processing", len(pods), len(selected)))
	c.log.Warn(fmt.Sprintf("Loop body took %.2fs to complete", time.Since(start).Seconds()))
}

// Run waits for the selector to be ready, then loops LoopBody until runOnce
// or ctx is cancelled. The pause between iterations is a timer, so
// cancellation interrupts the sleep immediately.
func (c *Controller) Run(ctx context.Context) {
	c.selector.WaitReady(c.loopDelay)
	c.log.Error("Starting loop")

	for {
		c.LoopBody(ctx)

		if c.runOnce {
			c.log.Error("Requested single run, stopping")
			return
		}

		// Python logs the delay right before sleeping; %gs keeps the phrase's
		// seconds semantics for any loopDelay (15s → "15s", like Python).
		c.log.Info(fmt.Sprintf("Loop delay, sleeping for %gs", c.loopDelay.Seconds()))

		timer := time.NewTimer(c.loopDelay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
	}
}
