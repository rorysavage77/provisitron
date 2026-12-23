package main

import (
	"testing"
	"time"

	"provistron/internal/cluster"
	"provistron/internal/scoring"
)

func testReconciler() *cluster.Reconciler {
	cfg := scoring.Config{
		WeightObtainability: 0.5,
		WeightUptime:        0.5,
		MinObtainability:    0.5,
		MinUptimeScore:      0.6,
		HysteresisCooldown:  5 * time.Minute,
		BreakerTTL:          10 * time.Minute,
	}
	return &cluster.Reconciler{
		Engine:   scoring.NewEngine(cfg),
		Breaker:  scoring.NewBreaker(cfg.BreakerTTL),
		Fallback: true,
	}
}

func sampleComputeClass() cluster.ComputeClass {
	var cc cluster.ComputeClass
	cc.Metadata.Annotations = map[string]string{
		"capacity-advisor.io/managed": "true",
		"capacity-advisor.io/candidates": `[
			{"name":"spot-c","machineFamily":"c2-standard","machineType":"c2-standard-16","zones":["us-east1-c"],"spot":true},
			{"name":"spot-b","machineFamily":"c2-standard","machineType":"c2-standard-16","zones":["us-east1-b"],"spot":true},
			{"name":"ondemand","machineFamily":"c2-standard","machineType":"c2-standard-16","zones":["us-east1-c"],"spot":false}
		]`,
	}
	return cc
}

func TestReconcileOrdersSpotByScoreAndKeepsFallbackLast(t *testing.T) {
	r := testReconciler()
	cc := sampleComputeClass()
	// Both spot candidates clear the thresholds; spot-c (0.9/0.9) outranks
	// spot-b (0.9/0.65).
	scores := map[string]scoring.Scores{
		"spot-c": {Obtainability: 0.9, UptimeScore: 0.9},
		"spot-b": {Obtainability: 0.9, UptimeScore: 0.65},
	}
	res, err := r.Reconcile(cc, scores)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		t.Fatal("expected changes")
	}
	if res.ActiveMode != "spot" {
		t.Fatalf("active mode = %q, want spot", res.ActiveMode)
	}
	if len(res.Priorities) != 3 {
		t.Fatalf("got %d priorities, want 3", len(res.Priorities))
	}
	if *res.Priorities[0].Spot != true {
		t.Fatal("first priority should be spot")
	}
	if *res.Priorities[2].Spot != false {
		t.Fatal("last priority should be the on-demand fallback")
	}
	// spot-c (0.9/0.9) outranks spot-b (0.9/0.65).
	if res.Priorities[0].Zones[0] != "us-east1-c" {
		t.Fatalf("top priority should be us-east1-c, got %v", res.Priorities[0].Zones)
	}
}

func TestReconcileAllSpotUnhealthyMovesOndemandFirst(t *testing.T) {
	r := testReconciler()
	cc := sampleComputeClass()
	scores := map[string]scoring.Scores{
		"spot-c": {Obtainability: 0.02, UptimeScore: 0.9},
		"spot-b": {Obtainability: 0.02, UptimeScore: 0.9},
	}
	res, err := r.Reconcile(cc, scores)
	if err != nil {
		t.Fatal(err)
	}
	if res.ActiveMode != "ondemand-fallback" {
		t.Fatalf("active mode = %q, want ondemand-fallback", res.ActiveMode)
	}
	if len(res.Priorities) != 1 {
		t.Fatalf("got %d priorities, want 1 (only fallback)", len(res.Priorities))
	}
	if *res.Priorities[0].Spot != false {
		t.Fatal("index 0 should be the on-demand fallback when all spot fails")
	}
}

func TestReconcileHysteresisKeepsDemotedCandidateOut(t *testing.T) {
	r := testReconciler()
	cc := sampleComputeClass()
	healthy := map[string]scoring.Scores{
		"spot-c": {Obtainability: 0.9, UptimeScore: 0.9},
		"spot-b": {Obtainability: 0.9, UptimeScore: 0.9},
	}
	degraded := map[string]scoring.Scores{
		"spot-c": {Obtainability: 0.9, UptimeScore: 0.9},
		"spot-b": {Obtainability: 0.9, UptimeScore: 0.3}, // below min-uptime-score
	}

	// Healthy baseline ranks both.
	if res, _ := r.Reconcile(cc, healthy); len(res.Priorities) != 3 {
		t.Fatalf("expected 3 priorities in healthy state, got %d", len(res.Priorities))
	}
	// Degrade us-east1-b: demoted immediately.
	if res, _ := r.Reconcile(cc, degraded); len(res.Priorities) != 2 {
		t.Fatalf("expected 2 priorities after degrading us-east1-b, got %d", len(res.Priorities))
	}
	if res, _ := r.Reconcile(cc, degraded); res.ActiveMode != "spot" {
		t.Fatal("mode should remain spot with one eligible candidate")
	}
	// Recovery: still within hysteresis cooldown, must stay demoted.
	if res, _ := r.Reconcile(cc, healthy); len(res.Priorities) != 2 {
		t.Fatalf("expected cooldown to keep us-east1-b demoted, got %d priorities", len(res.Priorities))
	}
	// Advance the engine clock past the cooldown window and reconcile again:
	// the demoted candidate should re-enter ranking.
	r.Engine.SetClock(func() time.Time { return time.Now().Add(6 * time.Minute) })
	if res, _ := r.Reconcile(cc, healthy); len(res.Priorities) != 3 {
		t.Fatalf("expected re-promotion after cooldown, got %d priorities", len(res.Priorities))
	}
}

func TestReconcileCircuitBreakerBlocksRealStockout(t *testing.T) {
	r := testReconciler()
	cc := sampleComputeClass()
	// Even with great advisor scores, a tripped breaker for us-east1-c blocks
	// that candidate.
	r.Breaker.Trip("c2-standard", "us-east1-c")
	scores := map[string]scoring.Scores{
		"spot-c": {Obtainability: 0.9, UptimeScore: 0.9},
		"spot-b": {Obtainability: 0.9, UptimeScore: 0.9},
	}
	res, err := r.Reconcile(cc, scores)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Priorities) != 2 {
		t.Fatalf("expected breaker to block us-east1-c, got %d priorities", len(res.Priorities))
	}
	for _, p := range res.Priorities {
		if len(p.Zones) > 0 && p.Zones[0] == "us-east1-c" && p.Spot != nil && *p.Spot {
			t.Fatal("spot candidate in us-east1-c should be circuit-broken")
		}
	}
}
