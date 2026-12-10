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
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/bitwise-media-group/patchy/internal/cli"
	"github.com/bitwise-media-group/patchy/internal/controller/pipeline"
	"github.com/bitwise-media-group/patchy/internal/controller/remediation"
	"github.com/bitwise-media-group/patchy/internal/controller/rollup"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/jobs"
	"github.com/bitwise-media-group/patchy/internal/kube"
	"github.com/bitwise-media-group/patchy/internal/model"
	"github.com/bitwise-media-group/patchy/internal/priority"
	"github.com/bitwise-media-group/patchy/internal/runarchive"
	"github.com/bitwise-media-group/patchy/internal/runnercfg"
	"github.com/bitwise-media-group/patchy/internal/schedule"
	"github.com/bitwise-media-group/patchy/internal/telemetry"
	"github.com/bitwise-media-group/patchy/internal/version"
)

func newServeCmd(opts *cli.Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run queue admission, the remediation agent scheduler, and the rollup/TTL loop",
		RunE:  func(cmd *cobra.Command, _ []string) error { return serve(cmd.Context(), opts) },
	}
	f := cmd.Flags()
	f.String("namespace", "", "namespace the patchy resources live in (default: POD_NAMESPACE)")
	f.String("kubeconfig", "", "kubeconfig path (default: in-cluster config)")
	f.String("health-addr", ":8081", "healthz/readyz probe listen address")
	f.Int("max-attempts", 2, "remediation attempts per finding before it fails")
	f.Int("max-concurrent-remediations", 1, "simultaneously running remediation jobs")
	f.Duration("priority-aging-interval", 24*time.Hour, "wait per effective-priority point of aging boost")
	f.Int("priority-aging-cap", 25, "maximum aging boost")
	f.Float64("priority-weight-severity", priority.DefaultWeights.Severity,
		"scheduling-priority weight of the scanner severity")
	f.Float64("priority-weight-exploitability", priority.DefaultWeights.Exploitability,
		"scheduling-priority weight of the assessed exploitability")
	f.Float64("priority-weight-likelihood", priority.DefaultWeights.Likelihood,
		"scheduling-priority weight of the assessed likelihood")
	f.Float64("priority-weight-impact", priority.DefaultWeights.Impact,
		"scheduling-priority weight of the assessed impact")
	f.Duration("github-write-interval", ghclient.DefaultWritePace.Interval,
		"least time between two GitHub requests that create content (POST, PATCH, PUT, DELETE) "+
			"from one App installation or token; 0 disables the spacing")
	f.Int("github-writes-per-hour", ghclient.DefaultWritePace.PerHour,
		"most GitHub requests that create content from one App installation or token in any hour; "+
			"0 disables the cap")
	f.Duration(forgeerr.WindowFlag, forgeerr.DefaultWindow, forgeerr.WindowUsage)
	f.Duration("finding-ttl", rollup.DefaultTTL,
		"how long completed findings are kept before deletion; 0 keeps them forever")

	f.String("agent-namespace", "patchy-agents", "namespace the agent Jobs run in")
	f.String("agent-service-account", "patchy-agent", "service account for the agent Jobs")
	runnercfg.RegisterFlags(f)
	f.Duration("job-deadline", time.Hour, "activeDeadlineSeconds for an agent Job")
	f.Duration("job-ttl", time.Hour, "ttlSecondsAfterFinished for a finished agent Job")
	runarchive.RegisterFlags(f)

	f.String("model-allowlist", model.DefaultAllowlist,
		"canonical model ids or family aliases remediation may run (the investigation's choice is clamped to this; "+
			"an alias such as anthropic/claude-opus resolves to the newest registered version at startup)")
	f.String("remediate-model", model.DefaultAlias,
		"canonical model id or family alias used when the report's suggestion is missing or unusable "+
			"(its harness is derived)")
	f.Duration("remediate-timeout", 45*time.Minute, "wall-clock limit for the remediation stage")
	f.Int("remediate-auto-max-turns", 80,
		"agent turns spent on an unattended fix, and the line past which an estimate needs approval")
	f.Int("remediate-auto-token-budget", 400000,
		"output tokens spent on an unattended fix, and the line past which an estimate needs approval")
	f.Int("remediate-manual-max-turns", 240,
		"most agent turns a human approval can grant")
	f.Int("remediate-manual-token-budget", 1200000,
		"most output tokens a human approval can grant")
	return cmd
}

// agentEnv is the PATCHY_* configuration every remediation pod receives. The
// per-Job harness and model are carried on the Job spec, not here. The
// allowlist is enforced controller-side (the spawner), so the pod does not
// need it.
func agentEnv(opts *cli.Options) map[string]string {
	return map[string]string{
		"PATCHY_REMEDIATE_TIMEOUT":             opts.Duration("remediate-timeout").String(),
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
		ServiceName:    "remediation-controller",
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
	pace := ghclient.WritePace{
		Interval: opts.Duration("github-write-interval"), PerHour: opts.Int("github-writes-per-hour"),
	}
	if err := pace.Validate(); err != nil {
		return err
	}
	ghclient.SetWritePace(pace)

	allowlist, defaults, err := runnercfg.CanonicalModels(log,
		runnercfg.SplitList(opts.String("model-allowlist")), opts.String("remediate-model"))
	if err != nil {
		return err
	}
	remediateModel := defaults[0]
	runners, err := runnercfg.Runners(opts, append(slices.Clone(allowlist), remediateModel)...)
	if err != nil {
		return err
	}

	mgr, err := kube.NewManager(kube.Options{
		Kubeconfig:              opts.String("kubeconfig"),
		LeaderElectionID:        "patchy-remediation-controller-leader",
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
	enabled, err := runnercfg.Resolve(ctx, opts, cs, agentNS, runners, runnercfg.Restrict(opts), allowlist, remediateModel)
	if err != nil {
		return err
	}
	log.LogAttrs(ctx, slog.LevelInfo, "harnesses enabled",
		slog.Any("enabled", enabled), slog.String("default_remediate_model", remediateModel),
		slog.Any("model_allowlist", allowlist))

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
		Env:            agentEnv(opts),
		BrokerAudience: opts.String("broker-token-audience"),
	}, log)

	forges := forge.NewStore(mgr.GetAPIReader())
	spawner := &remediation.SpawnerReconciler{
		Client:    mgr.GetClient(),
		Namespace: namespace,
		Weights: priority.Weights{
			Severity:       opts.Float("priority-weight-severity"),
			Exploitability: opts.Float("priority-weight-exploitability"),
			Likelihood:     opts.Float("priority-weight-likelihood"),
			Impact:         opts.Float("priority-weight-impact"),
		},
		Enabled:      enabled,
		Allowlist:    allowlist,
		DefaultModel: remediateModel,
		// The same budgets the pods get, so the grant the spawner resolves and
		// the floor the runner enforces agree.
		AutoMaxTurns:      int32(opts.Int("remediate-auto-max-turns")),
		AutoTokenBudget:   int64(opts.Int("remediate-auto-token-budget")),
		ManualMaxTurns:    int32(opts.Int("remediate-manual-max-turns")),
		ManualTokenBudget: int64(opts.Int("remediate-manual-token-budget")),
		Log:               log,
	}
	if err := spawner.SetupWithManager(mgr); err != nil {
		return err
	}
	rem := &remediation.RemediationReconciler{
		Client:        mgr.GetClient(),
		APIReader:     mgr.GetAPIReader(),
		ForgeRetry:    forgeerr.Policy{Window: opts.Duration(forgeerr.WindowFlag)},
		Runner:        runner,
		Forge:         remediation.NewForgeWriter(forges),
		Namespace:     namespace,
		MaxConcurrent: opts.Int("max-concurrent-remediations"),
		MaxAttempts:   int32(opts.Int("max-attempts")),
		Aging: schedule.AgingPolicy{
			Interval: opts.Duration("priority-aging-interval"),
			Cap:      int32(opts.Int("priority-aging-cap")),
		},
		Enabled: enabled,
		Archive: archiver,
		Events:  mgr.GetEventRecorder("remediation-controller"),
		Log:     log,
	}
	if err := rem.SetupWithManager(mgr); err != nil {
		return err
	}
	roll := &rollup.Reconciler{
		Client:    mgr.GetClient(),
		Namespace: namespace,
		TTL:       opts.Duration("finding-ttl"),
		Log:       log,
	}
	if err := roll.SetupWithManager(mgr); err != nil {
		return err
	}
	// The namespace's Pipeline switch: this binary is its single status
	// writer (the record of pauses every waiting-period clock leaves out).
	pipe := &pipeline.Reconciler{
		Client:    mgr.GetClient(),
		Namespace: namespace,
		Events:    mgr.GetEventRecorder("remediation-controller"),
		Log:       log,
	}
	if err := pipe.SetupWithManager(mgr); err != nil {
		return err
	}

	log.LogAttrs(ctx, slog.LevelInfo, "remediation-controller starting",
		slog.String("namespace", namespace),
		slog.Int("max_concurrent", opts.Int("max-concurrent-remediations")),
		slog.Duration("finding_ttl", opts.Duration("finding-ttl")))

	if err := mgr.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
