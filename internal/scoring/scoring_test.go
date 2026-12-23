package scoring

import (
	"testing"
	"time"
)

func baseCfg() Config {
	return Config{
		WeightObtainability: 0.5,
		WeightUptime:        0.5,
		MinObtainability:    0.5,
		MinUptimeScore:      0.6,
		HysteresisCooldown:  5 * time.Minute,
	}
}

func cand(name string, o, u float64) Candidate {
	return Candidate{Name: name, MachineFamily: "c2-standard", MachineType: "c2-standard-16", Zone: "us-east1-b", Obtainability: o, UptimeScore: u}
}

func TestCombinedScore(t *testing.T) {
	cfg := baseCfg()
	c := cand("x", 0.8, 0.6)
	got := c.Combined(cfg)
	if diff := got - 0.7; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("Combined() = %v, want 0.7", got)
	}
}

func TestAboveThresholds(t *testing.T) {
	cfg := baseCfg()
	if !cand("x", 0.5, 0.6).AboveThresholds(cfg) {
		t.Fatal("candidate exactly at thresholds should be eligible")
	}
	if cand("x", 0.49, 0.6).AboveThresholds(cfg) {
		t.Fatal("candidate below obtainability minimum should be ineligible")
	}
	if cand("x", 0.5, 0.59).AboveThresholds(cfg) {
		t.Fatal("candidate below uptime minimum should be ineligible")
	}
}

func TestRankOrdersByCombinedScoreDescending(t *testing.T) {
	eng := NewEngine(baseCfg())
	cands := []Candidate{
		cand("low", 0.5, 0.6),
		cand("high", 0.95, 0.9),
		cand("mid", 0.8, 0.7),
	}
	got := eng.Rank(cands, nil)
	if len(got) != 3 {
		t.Fatalf("got %d ranked candidates, want 3", len(got))
	}
	if got[0].Name != "high" || got[1].Name != "mid" || got[2].Name != "low" {
		t.Fatalf("unexpected ranking order: %v", []string{got[0].Name, got[1].Name, got[2].Name})
	}
}

func TestBlockedCandidatesExcluded(t *testing.T) {
	eng := NewEngine(baseCfg())
	cands := []Candidate{cand("a", 0.9, 0.9), cand("b", 0.8, 0.8)}
	got := eng.Rank(cands, map[string]bool{"a": true})
	if len(got) != 1 || got[0].Name != "b" {
		t.Fatalf("blocked candidate should be excluded, got %v", got)
	}
}

func TestHysteresisCooldownRePromotion(t *testing.T) {
	clk := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) { clk = clk.Add(d) }
	nowFn := func() time.Time { return clk }

	cfg := baseCfg()
	eng := NewEngine(cfg)
	eng.SetClock(nowFn)
	breaker := NewBreaker(cfg.BreakerTTL)
	breaker.SetClock(nowFn)

	good := cand("spot", 0.9, 0.9)
	bad := cand("spot", 0.4, 0.9) // below obtainability minimum

	// First sighting: never demoted, so immediately eligible.
	if got := eng.Rank([]Candidate{good}, nil); len(got) != 1 {
		t.Fatalf("first rank should include candidate, got %d", len(got))
	}
	// Drop below thresholds: demoted immediately.
	if got := eng.Rank([]Candidate{bad}, nil); len(got) != 0 {
		t.Fatalf("unhealthy candidate should be demoted, got %d", len(got))
	}
	// Recovered but cooldown not elapsed: still demoted.
	if got := eng.Rank([]Candidate{good}, nil); len(got) != 0 {
		t.Fatalf("candidate within hysteresis cooldown should stay demoted, got %d", len(got))
	}
	// Cooldown elapsed: re-promoted.
	advance(cfg.HysteresisCooldown)
	if got := eng.Rank([]Candidate{good}, nil); len(got) != 1 {
		t.Fatalf("candidate after cooldown should be re-promoted, got %d", len(got))
	}
	_ = breaker // breaker exercised separately below
}

func TestFlappingStaysDemotedDuringOscillation(t *testing.T) {
	clk := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) { clk = clk.Add(d) }
	nowFn := func() time.Time { return clk }

	eng := NewEngine(baseCfg())
	eng.SetClock(nowFn)

	good := cand("flap", 0.9, 0.9)
	bad := cand("flap", 0.4, 0.9)

	// Establish healthy baseline.
	if got := eng.Rank([]Candidate{good}, nil); len(got) != 1 {
		t.Fatal("expected initial eligibility")
	}
	// Oscillate: every dip demotes, and recovery never satisfies the cooldown
	// because the streak keeps resetting. Ranking must stay empty.
	for i := 0; i < 6; i++ {
		if got := eng.Rank([]Candidate{bad}, nil); len(got) != 0 {
			t.Fatalf("iteration %d: unhealthy candidate ranked", i)
		}
		advance(30 * time.Second)
		if got := eng.Rank([]Candidate{good}, nil); len(got) != 0 {
			t.Fatalf("iteration %d: candidate re-promoted during flapping (cooldown not met)", i)
		}
		advance(30 * time.Second)
	}
	// Finally stabilize healthy past the cooldown window.
	advance(10 * time.Minute)
	if got := eng.Rank([]Candidate{good}, nil); len(got) != 1 {
		t.Fatal("expected re-promotion after sustained healthy period")
	}
}

func TestCircuitBreakerTTL(t *testing.T) {
	clk := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) { clk = clk.Add(d) }
	nowFn := func() time.Time { return clk }

	b := NewBreaker(10 * time.Minute)
	b.SetClock(nowFn)

	if b.Open("c2-standard", "us-east1-b") {
		t.Fatal("fresh breaker should be closed")
	}
	b.Trip("c2-standard", "us-east1-b")
	if !b.Open("c2-standard", "us-east1-b") {
		t.Fatal("tripped breaker should be open")
	}
	if b.Open("c2-standard", "us-east1-c") {
		t.Fatal("breaker is zone-scoped; other zone should stay closed")
	}
	advance(11 * time.Minute)
	if b.Open("c2-standard", "us-east1-b") {
		t.Fatal("breaker should expire after TTL")
	}
}
