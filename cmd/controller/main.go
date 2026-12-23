// Command controller is the provistron spot capacity controller. It
// reconciles GKE ComputeClass resources annotated for management, querying the
// Google Cloud Capacity Advisor (or a local mock) and rewriting
// spec.priorities so GKE keeps workloads on the best-value spot placement
// with an on-demand fallback.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"os"
	"time"

	"provistron/internal/advisor"
	"provistron/internal/cluster"
	"provistron/internal/kube"
	"provistron/internal/scoring"
)

type config struct {
	capacityAdvisorEndpoint string
	gcpProject              string
	gcpRegion               string
	reconcileInterval       time.Duration
	minObtainability        float64
	minUptimeScore          float64
	weightObtainability     float64
	weightUptime            float64
	hysteresisCooldown      time.Duration
	enableOndemandFallback  bool
	breakerTTL              time.Duration
}

func main() {
	cfg := config{}
	flag.StringVar(&cfg.capacityAdvisorEndpoint, "capacity-advisor-endpoint", "",
		"Base URL for Capacity Advisor; a non-GCP URL disables OAuth and allows HTTP for local testing")
	flag.StringVar(&cfg.gcpProject, "gcp-project", "", "GCP project")
	flag.StringVar(&cfg.gcpRegion, "gcp-region", "", "GCP region")
	flag.DurationVar(&cfg.reconcileInterval, "reconcile-interval", 60*time.Second, "Capacity Advisor poll interval")
	flag.Float64Var(&cfg.minObtainability, "min-obtainability", 0.5, "minimum obtainability for spot eligibility")
	flag.Float64Var(&cfg.minUptimeScore, "min-uptime-score", 0.6, "minimum uptime score for spot eligibility")
	flag.Float64Var(&cfg.weightObtainability, "weight-obtainability", 0.5, "weight for combined score")
	flag.Float64Var(&cfg.weightUptime, "weight-uptime", 0.5, "weight for combined score")
	flag.DurationVar(&cfg.hysteresisCooldown, "hysteresis-cooldown", 5*time.Minute,
		"how long a demoted candidate must stay healthy before re-promotion")
	flag.BoolVar(&cfg.enableOndemandFallback, "enable-ondemand-fallback", true,
		"guarantee an on-demand rule in spec.priorities")
	flag.DurationVar(&cfg.breakerTTL, "breaker-ttl", 10*time.Minute, "circuit breaker TTL for real stockout events")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	if cfg.capacityAdvisorEndpoint == "" && (cfg.gcpProject == "" || cfg.gcpRegion == "") {
		slog.Error("--capacity-advisor-endpoint or --gcp-project/--gcp-region required")
		os.Exit(1)
	}
	endpoint := cfg.capacityAdvisorEndpoint
	if endpoint == "" {
		endpoint = advisor.DefaultEndpoint
	}
	// A non-GCP URL means local mock: skip OAuth, allow plain HTTP.
	skipAuth := !advisor.NewClient(endpoint, "p", "r").IsGoogle()
	if skipAuth {
		slog.Info("capacity advisor endpoint is not GCP; OAuth disabled, HTTP allowed", "endpoint", endpoint)
	}

	kc, err := kube.InCluster()
	if err != nil {
		slog.Error("in-cluster client", "err", err)
		os.Exit(1)
	}
	scoringCfg := scoring.Config{
		WeightObtainability: cfg.weightObtainability,
		WeightUptime:        cfg.weightUptime,
		MinObtainability:    cfg.minObtainability,
		MinUptimeScore:      cfg.minUptimeScore,
		HysteresisCooldown:  cfg.hysteresisCooldown,
		BreakerTTL:          cfg.breakerTTL,
	}
	reconciler := &cluster.Reconciler{
		Engine:   scoring.NewEngine(scoringCfg),
		Breaker:  scoring.NewBreaker(cfg.breakerTTL),
		Fallback: cfg.enableOndemandFallback,
	}
	client := advisor.NewClient(endpoint, cfg.gcpProject, cfg.gcpRegion)

	slog.Info("provistron controller starting", "endpoint", endpoint, "namespace", kc.Namespace())
	for {
		if err := reconcileAll(kc, client, reconciler, logger); err != nil {
			slog.Error("reconcile pass failed", "err", err)
		}
		time.Sleep(cfg.reconcileInterval)
	}
}

// reconcileAll performs one full reconcile pass across all managed ComputeClasses.
func reconcileAll(kc *kube.Client, client *advisor.Client, reconciler *cluster.Reconciler, logger *slog.Logger) error {
	list, err := kc.ListComputeClasses(context.Background())
	if err != nil {
		return err
	}
	for _, raw := range list.Items {
		var cc cluster.ComputeClass
		if err := json.Unmarshal(raw, &cc); err != nil {
			logger.Error("decode ComputeClass", "err", err)
			continue
		}
		if !cluster.Managed(cc) {
			continue
		}
		name := cc.Metadata.Name
		if err := reconcileOne(kc, client, reconciler, cc, logger); err != nil {
			logger.Error("reconcile ComputeClass", "name", name, "err", err)
		}
	}
	return nil
}

func reconcileOne(kc *kube.Client, client *advisor.Client, reconciler *cluster.Reconciler, cc cluster.ComputeClass, logger *slog.Logger) error {
	name := cc.Metadata.Name
	cands, err := cluster.CandidatesFromComputeClass(cc)
	if err != nil || len(cands) == 0 {
		logger.Info("no candidates annotation; skipping", "name", name)
		return nil
	}
	scores := map[string]scoring.Scores{}
	var advisorErr error
	for _, c := range cands {
		if !c.Spot {
			continue
		}
		resp, err := client.Advise(context.Background(), advisor.Query{
			MachineFamily: c.MachineFamily,
			MachineType:   c.MachineType,
			Zones:         c.Zones,
			InstanceCount: 1,
		})
		if err != nil {
			advisorErr = err
			continue
		}
		if len(resp.Recommendations) == 0 {
			continue
		}
		scores[c.Name] = scoring.Scores{
			Obtainability: resp.Recommendations[0].Scores.Obtainability,
			UptimeScore:   resp.Recommendations[0].Scores.UptimeScore,
		}
	}
	if advisorErr != nil {
		// Fail-safe: on API trouble keep the current priorities unchanged and
		// emit a Warning event. Never wipe or scale down on failure.
		warnEvent(kc, cc, "CapacityAdvisorUnhealthy", advisorErr.Error())
		logger.Warn("advisor unavailable; retaining current priorities", "name", name, "err", advisorErr)
		return nil
	}

	result, err := reconciler.Reconcile(cc, scores)
	if err != nil {
		return err
	}
	if !result.Changed {
		return nil
	}
	if err := applyPriorities(kc, cc, result); err != nil {
		return err
	}
	logger.Info("reconciled ComputeClass", "name", name, "mode", result.ActiveMode)
	return nil
}

func applyPriorities(kc *kube.Client, cc cluster.ComputeClass, result cluster.ReconcileResult) error {
	optimize := true
	patch := map[string]any{
		"spec": map[string]any{
			"priorities": result.Priorities,
			"activeMigration": map[string]any{
				"optimizeRulePriority": optimize,
			},
		},
		"metadata": map[string]any{
			"annotations": map[string]any{
				"capacity-advisor.io/last-scores": scoresJSON(result),
				"capacity-advisor.io/active-mode": result.ActiveMode,
			},
		},
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	if err := kc.PatchComputeClass(context.Background(), cc.Metadata.Name, raw); err != nil {
		return err
	}
	return warnEvent(kc, cc, "PrioritiesReconciled", "spot priorities updated; active mode: "+result.ActiveMode)
}

func scoresJSON(result cluster.ReconcileResult) string {
	out := map[string]any{"activeMode": result.ActiveMode}
	if len(result.Priorities) > 0 {
		out["priorities"] = len(result.Priorities)
	}
	raw, _ := json.Marshal(out)
	return string(raw)
}

func warnEvent(kc *kube.Client, cc cluster.ComputeClass, reason, message string) error {
	return kc.PostEvent(context.Background(), "provistron", reason, "Normal", message, map[string]any{
		"apiVersion": "cloud.google.com/v1",
		"kind":       "ComputeClass",
		"name":       cc.Metadata.Name,
	})
}
