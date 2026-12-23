package scenarios

import (
	"testing"
	"time"
)

const testYAML = `
# baseline scores for local testing
baseline:
  zones:
    us-east1-b:
      obtainability: 0.85
      uptimeScore: 0.85
    us-east1-c:
      obtainability: 0.9
      uptimeScore: 0.9
  machineFamilies:
    c2-standard:
      obtainability: 0.9
      uptimeScore: 0.9
`

func TestParseYAMLSubset(t *testing.T) {
	root, err := parseYAMLSubset([]byte(testYAML))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	scores := extractScores(root)
	if got := scores["zone:us-east1-b"]; got.Obtainability != 0.85 || got.UptimeScore != 0.85 {
		t.Fatalf("zone:us-east1-b = %+v, want {0.85 0.85}", got)
	}
	if got := scores["family:c2-standard"]; got.Obtainability != 0.9 || got.UptimeScore != 0.9 {
		t.Fatalf("family:c2-standard = %+v, want {0.9 0.9}", got)
	}
}

func TestStoreBaselineAndScenario(t *testing.T) {
	s := NewStore("/nonexistent/default.yaml")
	if err := s.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	got := s.ScoreFor("c2-standard", []string{"us-east1-c"}, true)
	if got.Obtainability != 0.9 || got.UptimeScore != 0.9 {
		t.Fatalf("baseline score = %+v, want {0.9 0.9}", got)
	}

	if err := s.SetScenario("zone-degraded"); err != nil {
		t.Fatalf("set scenario: %v", err)
	}
	deg := s.ScoreFor("c2-standard", []string{"us-east1-b"}, true)
	if deg.UptimeScore != 0.3 || deg.Obtainability != 0.9 {
		t.Fatalf("zone-degraded us-east1-b = %+v, want {0.9 0.3}", deg)
	}
	healthy := s.ScoreFor("c2-standard", []string{"us-east1-c"}, true)
	if healthy.Obtainability != 0.9 || healthy.UptimeScore != 0.9 {
		t.Fatalf("zone-degraded us-east1-c = %+v, want {0.9 0.9}", healthy)
	}
}

func TestStoreOverridesTakePrecedence(t *testing.T) {
	s := NewStore("/nonexistent/default.yaml")
	_ = s.Load()
	s.Override("us-east1-b", "", 0.4, 0.8)
	got := s.ScoreFor("c2-standard", []string{"us-east1-b"}, true)
	if got.Obtainability != 0.4 || got.UptimeScore != 0.8 {
		t.Fatalf("override not applied: %+v", got)
	}
	s.ClearOverrides()
	back := s.ScoreFor("c2-standard", []string{"us-east1-b"}, true)
	if back.Obtainability != 0.85 {
		t.Fatalf("baseline should apply after clearing overrides: %+v", back)
	}
}

func TestFlappingOscillates(t *testing.T) {
	s := NewStore("/nonexistent/default.yaml")
	_ = s.Load()
	if err := s.SetScenario("flapping"); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC).Unix()
	s.SetClock(func() int64 { return t0 })
	hi := s.ScoreFor("c2-standard", []string{"us-east1-c"}, true)
	s.SetClock(func() int64 { return t0 + 31 })
	lo := s.ScoreFor("c2-standard", []string{"us-east1-c"}, true)
	if hi.Obtainability != 0.9 || lo.Obtainability != 0.25 {
		t.Fatalf("flapping should oscillate 0.9/0.25, got hi=%+v lo=%+v", hi, lo)
	}
}

func TestSpotStockoutScenario(t *testing.T) {
	s := NewStore("/nonexistent/default.yaml")
	_ = s.Load()
	_ = s.SetScenario("spot-stockout")
	spot := s.ScoreFor("c2-standard", []string{"us-east1-c"}, true)
	ondemand := s.ScoreFor("c2-standard", []string{"us-east1-c"}, false)
	if spot.Obtainability > 0.1 {
		t.Fatalf("spot obtainability should be near zero in stockout, got %+v", spot)
	}
	if ondemand.Obtainability != 0.9 {
		t.Fatalf("on-demand should stay healthy in stockout, got %+v", ondemand)
	}
}
