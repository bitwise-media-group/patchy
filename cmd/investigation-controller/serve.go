// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/bitwise-media-group/patchy/internal/cli"
	"github.com/bitwise-media-group/patchy/internal/controller/investigation"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/jobs"
	"github.com/bitwise-media-group/patchy/internal/kube"
	"github.com/bitwise-media-group/patchy/internal/model"
	"github.com/bitwise-media-group/patchy/internal/runarchive"
	"github.com/bitwise-media-group/patchy/internal/runnercfg"
	"github.com/bitwise-media-group/patchy/internal/schedule"
	"github.com/bitwise-media-group/patchy/internal/telemetry"
	"github.com/bitwise-media-group/patchy/internal/version"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

func newServeCmd(opts *cli.Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the investigation gate and the analysis agent scheduler",
		RunE:  func(cmd *cobra.Command, _ []string) error { return serve(cmd.Context(), opts) },
	}
	f := cmd.Flags()
	f.String("namespace", "", "namespace the patchy resources live in (default: POD_NAMESPACE)")
	f.String("kubeconfig", "", "kubeconfig path (default: in-cluster config)")
	f.String("health-addr", ":8081", "healthz/readyz probe listen address")
	f.Duration("finding-min-age", time.Hour, "how old a finding must be before investigation picks it up")
	f.Int("gate-concurrency", 4, "findings admitted through the investigation gate in parallel")
	f.Duration("repository-share-window", investigation.DefaultRepositoryShareWindow,
		"how long a Repository keeps admitting findings on its repository and branch (they share its pinned SHA)")
	f.Int("max-attempts", 2, "analysis attempts per finding before it fails")
	f.Int("max-concurrent-investigations", 3, "simultaneously running investigation jobs")
	f.Float64("confidence-threshold", 0.75, "confidence required to queue automated remediation")
	f.Duration("priority-aging-interval", 24*time.Hour, "wait per effective-priority point of aging boost")
	f.Int("priority-aging-cap", 25, "maximum aging boost")

	f.String("agent-namespace", "patchy-agents", "namespace the agent Jobs run in")
	f.String("agent-service-account", "patchy-agent", "service account for the agent Jobs")
	runnercfg.RegisterFlags(f)
	f.Duration("job-deadline", time.Hour, "activeDeadlineSeconds for an agent Job")
	f.Duration("job-ttl", time.Hour, "ttlSecondsAfterFinished for a finished agent Job")
	runarchive.RegisterFlags(f)
	f.String("model-allowlist", model.DefaultAllowlist,
		"canonical model ids or family aliases the investigation may request for remediation "+
			"(an alias such as anthropic/claude-opus resolves to the newest registered version at startup)")

	f.String("investigate-model", model.DefaultAlias,
		"canonical model id or family alias the analysis stage runs on (its harness is derived)")
	f.Duration("investigate-timeout", 15*time.Minute, "wall-clock limit for the analysis stage")
	f.Int("investigate-max-turns", 25, "agent turns allowed for the analysis stage")
	f.Int("investigate-token-budget", 150000, "output-token budget for the analysis stage")
	// The remediation budgets are rendered into the analysis prompt: they tell
	// the agent what its estimate will buy unattended and what a human can
	// approve. They must match the remediation controller's own configuration.
	f.Int("remediate-auto-max-turns", 80, "turns an unattended fix gets; the analysis prompt's approval line")
	f.Int("remediate-auto-token-budget", 400000,
		"output tokens an unattended fix gets; the analysis prompt's approval line")
	f.Int("remediate-manual-max-turns", 240, "most turns a human approval can grant, as told to the analysis")
	f.Int("remediate-manual-token-budget", 1200000,
		"most output tokens a human approval can grant, as told to the analysis")
	return cmd
}

// agentEnv is the PATCHY_* configuration every investigation pod receives.
// The per-Job harness and model are carried on the Job spec, not here. The
// allowlist is the canonical (concrete-id) form, so the analysis prompt lists
// concrete versions.
func agentEnv(opts *cli.Options, allowlist []string) map[string]string {
	return map[string]string{
		"PATCHY_MODEL_ALLOWLIST": strings.Join(allowlist, ","),

		"PATCHY_INVESTIGATE_TIMEOUT":      opts.Duration("investigate-timeout").String(),
		"PATCHY_INVESTIGATE_MAX_TURNS":    fmt.Sprint(opts.Int("investigate-max-turns")),
		"PATCHY_INVESTIGATE_TOKEN_BUDGET": fmt.Sprint(opts.Int("investigate-token-budget")),

		"PATCHY_REMEDIATE_AUTO_MAX_TURNS":      fmt.Sprint(opts.Int("remediate-auto-max-turns")),
		"PATCHY_REMEDIATE_AUTO_TOKEN_BUDGET":   fmt.Sprint(opts.Int("remediate-auto-token-budget")),
		"PATCHY_REMEDIATE_MANUAL_MAX_TURNS":    fmt.Sprint(opts.Int("remediate-manual-max-turns")),
		"PATCHY_REMEDIATE_MANUAL_TOKEN_BUDGET": fmt.Sprint(opts.Int("remediate-manual-token-budget")),
	}
}

func serve(ctx context.Context, opts *cli.Options) error {
	prov, shutdown, err := telemetry.Init(ctx, telemetry.Config{
		Dir:            os.Getenv("PATCHY_TELEMETRY_DIR"),
		Level:          opts.LogLevel,
		ServiceName:    "investigation-controller",
		ServiceVersion: version.Version,
	})
	if err != nil {
		prov.Logger.LogAttrs(ctx, slog.LevelWarn, "telemetry disabled", slog.Any("error", err))
	}
	defer func() { _ = shutdown(context.WithoutCancel(ctx)) }()
	log := prov.Logger

	namespace := opts.String("namespace")
	if namespace == "" {
		namespace = os.Getenv("POD_NAMESPACE")
	}
	if namespace == "" {
		return errors.New("namespace is required (--namespace or POD_NAMESPACE)")
	}
	allowlist, defaults, err := runnercfg.CanonicalModels(log,
		runnercfg.SplitList(opts.String("model-allowlist")), opts.String("investigate-model"))
	if err != nil {
		return err
	}
	investigateModel := defaults[0]
	runners, err := runnercfg.Runners(opts, append(slices.Clone(allowlist), investigateModel)...)
	if err != nil {
		return err
	}

	mgr, err := kube.NewManager(kube.Options{
		Kubeconfig:              opts.String("kubeconfig"),
		LeaderElectionID:        "patchy-investigation-controller-leader",
		LeaderElectionNamespace: namespace,
		Namespaces:              []string{namespace},
		AgentNamespace:          opts.String("agent-namespace"),
		HealthAddr:              opts.String("health-addr"),
		Log:                     log,
	})
	if err != nil {
		return err
	}

	cfg, err := kube.RestConfig(opts.String("kubeconfig"))
	if err != nil {
		return err
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return fmt.Errorf("kubernetes clientset: %w", err)
	}

	agentNS := opts.String("agent-namespace")
	enabled, err := runnercfg.Resolve(ctx, opts, cs, agentNS, runners,
		runnercfg.Restrict(opts), allowlist, investigateModel)
	if err != nil {
		return err
	}
	investigateHarness, _, err := runnercfg.ResolveHarness(investigateModel, enabled)
	if err != nil {
		return err
	}
	log.LogAttrs(ctx, slog.LevelInfo, "harnesses enabled",
		slog.Any("enabled", enabled), slog.String("investigate_harness", investigateHarness),
		slog.String("investigate_model", investigateModel), slog.Any("model_allowlist", allowlist))

	archiver, err := runarchive.FromOptions(ctx, opts, opts.Duration("job-ttl"))
	if err != nil {
		return err
	}
	if archiver != nil {
		defer func() { _ = archiver.Store.Close() }()
		log.LogAttrs(ctx, slog.LevelInfo, "run archival enabled",
			slog.String("provider", string(archiver.Config.Provider)), slog.String("bucket", archiver.Config.Bucket),
			slog.Bool("required", archiver.Required), slog.Duration("retry_window", archiver.RetryWindow))
	}

	runner := jobs.New(cs, jobs.Config{
		Namespace:      agentNS,
		ServiceAccount: opts.String("agent-service-account"),
		Deadline:       opts.Duration("job-deadline"),
		TTL:            opts.Duration("job-ttl"),
		Runners:        runners,
		Env:            agentEnv(opts, allowlist),
		BrokerAudience: opts.String("broker-token-audience"),
	}, log)

	gate := &investigation.GateReconciler{
		Client:      mgr.GetClient(),
		Forges:      forge.NewStore(mgr.GetAPIReader()),
		Namespace:   namespace,
		MinAge:      opts.Duration("finding-min-age"),
		Concurrency: opts.Int("gate-concurrency"),
		ShareWindow: opts.Duration("repository-share-window"),
		Parameters: v1alpha1.AgentParameters{
			Model:       investigateModel,
			Harness:     investigateHarness,
			MaxTurns:    int32(opts.Int("investigate-max-turns")),
			TokenBudget: int64(opts.Int("investigate-token-budget")),
		},
		Log: log,
	}
	if err := gate.SetupWithManager(mgr); err != nil {
		return err
	}
	inv := &investigation.InvestigationReconciler{
		Client:              mgr.GetClient(),
		Runner:              runner,
		Namespace:           namespace,
		MaxConcurrent:       opts.Int("max-concurrent-investigations"),
		MaxAttempts:         int32(opts.Int("max-attempts")),
		ConfidenceThreshold: opts.Float("confidence-threshold"),
		Aging: schedule.AgingPolicy{
			Interval: opts.Duration("priority-aging-interval"),
			Cap:      int32(opts.Int("priority-aging-cap")),
		},
		InvestigateHarness: investigateHarness,
		InvestigateModel:   investigateModel,
		Archive:            archiver,
		Events:             mgr.GetEventRecorder("investigation-controller"),
		Log:                log,
		APIReader:          mgr.GetAPIReader(),
	}
	if err := inv.SetupWithManager(mgr); err != nil {
		return err
	}

	log.LogAttrs(ctx, slog.LevelInfo, "investigation-controller starting",
		slog.String("namespace", namespace),
		slog.Int("max_concurrent", opts.Int("max-concurrent-investigations")))

	if err := mgr.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
