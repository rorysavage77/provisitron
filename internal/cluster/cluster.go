// Package cluster contains the small domain types and pure reconciliation
// logic for the provistron controller, isolated from the Kubernetes transport
// layer so it can be unit tested without a cluster.
package cluster

import (
	"encoding/json"

	"provistron/internal/scoring"
)

func unmarshalJSON(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// Candidate mirrors a spot placement candidate from a ComputeClass.
type Candidate struct {
	Name          string   `json:"name"`
	MachineFamily string   `json:"machineFamily"`
	MachineType   string   `json:"machineType"`
	Zones         []string `json:"zones"`
	Spot          bool     `json:"spot"`
}

// Priority is one entry in ComputeClass.spec.priorities.
type Priority struct {
	MachineFamily string   `json:"machineFamily"`
	MachineType   string   `json:"machineType"`
	Zones         []string `json:"zones"`
	Spot          *bool    `json:"spot,omitempty"`
}

// ComputeClass is the minimal shape the controller reads and patches.
type ComputeClass struct {
	Metadata struct {
		Name        string            `json:"name"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Priorities      []Priority `json:"priorities"`
		ActiveMigration struct {
			OptimizeRulePriority *bool `json:"optimizeRulePriority,omitempty"`
		} `json:"activeMigration,omitempty"`
	} `json:"spec"`
}

// CandidatesFromComputeClass parses the capacity-advisor.io/candidates
// annotation into typed candidates.
func CandidatesFromComputeClass(cc ComputeClass) ([]Candidate, error) {
	raw, ok := cc.Metadata.Annotations["capacity-advisor.io/candidates"]
	if !ok || raw == "" {
		return nil, nil
	}
	var out []Candidate
	if err := unmarshalJSON([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Managed reports whether the ComputeClass is opted in via
// capacity-advisor.io/managed=true.
func Managed(cc ComputeClass) bool {
	return cc.Metadata.Annotations["capacity-advisor.io/managed"] == "true"
}

// ReconcileResult describes what the controller would apply to a ComputeClass.
type ReconcileResult struct {
	Changed    bool
	Priorities []Priority
	ActiveMode string
	Notes      []string
}

// Reconciler applies scoring, hysteresis and circuit-breaker rules to one
// ComputeClass.
type Reconciler struct {
	Engine   *scoring.Engine
	Breaker  *scoring.Breaker
	Fallback bool
}

// Reconcile computes the new priority list for a ComputeClass given the
// advisor scores for each spot candidate.
func (r *Reconciler) Reconcile(cc ComputeClass, scores map[string]scoring.Scores) (ReconcileResult, error) {
	cands, err := CandidatesFromComputeClass(cc)
	if err != nil {
		return ReconcileResult{}, err
	}
	var spotCands []scoring.Candidate
	blocked := map[string]bool{}
	for _, c := range cands {
		if !c.Spot {
			continue
		}
		sc, ok := scores[c.Name]
		if !ok {
			// No score available for this candidate: treat as ineligible but
			// do not trip anything (fail-safe).
			continue
		}
		sco := scoring.Candidate{
			Name: c.Name, MachineFamily: c.MachineFamily, MachineType: c.MachineType,
			Obtainability: sc.Obtainability, UptimeScore: sc.UptimeScore,
		}
		spotCands = append(spotCands, sco)
		// Circuit breaker is per machine family + zone.
		for _, z := range c.Zones {
			if r.Breaker.Open(c.MachineFamily, z) {
				blocked[c.Name] = true
			}
		}
	}

	ranked := r.Engine.Rank(spotCands, blocked)

	result := ReconcileResult{}
	var priorities []Priority
	for _, rc := range ranked {
		priorities = append(priorities, priorityFor(rc.Name, cands))
	}

	if r.Fallback {
		fallback := findOndemandFallback(cands)
		if len(ranked) == 0 {
			// No eligible spot options: on-demand moves to index 0.
			if fallback != nil {
				priorities = append([]Priority{*fallback}, priorities...)
			}
			result.ActiveMode = "ondemand-fallback"
		} else {
			if fallback != nil {
				priorities = append(priorities, *fallback)
			}
			result.ActiveMode = "spot"
		}
	} else if len(ranked) > 0 {
		result.ActiveMode = "spot"
	} else {
		result.ActiveMode = "ondemand-fallback"
	}

	result.Priorities = priorities
	result.Changed = prioritiesDiffer(cc.Spec.Priorities, priorities)
	return result, nil
}

func priorityFor(name string, cands []Candidate) Priority {
	for _, c := range cands {
		if c.Name == name {
			spot := c.Spot
			return Priority{MachineFamily: c.MachineFamily, MachineType: c.MachineType, Zones: c.Zones, Spot: &spot}
		}
	}
	return Priority{}
}

func findOndemandFallback(cands []Candidate) *Priority {
	for _, c := range cands {
		if !c.Spot {
			spot := false
			return &Priority{MachineFamily: c.MachineFamily, MachineType: c.MachineType, Zones: c.Zones, Spot: &spot}
		}
	}
	return nil
}

func prioritiesDiffer(old, updated []Priority) bool {
	if len(old) != len(updated) {
		return true
	}
	for i := range old {
		if !priorityEqual(old[i], updated[i]) {
			return true
		}
	}
	return false
}

func priorityEqual(a, b Priority) bool {
	if a.MachineFamily != b.MachineFamily || a.MachineType != b.MachineType {
		return false
	}
	if (a.Spot == nil) != (b.Spot == nil) {
		return false
	}
	if a.Spot != nil && b.Spot != nil && *a.Spot != *b.Spot {
		return false
	}
	if len(a.Zones) != len(b.Zones) {
		return false
	}
	for i := range a.Zones {
		if a.Zones[i] != b.Zones[i] {
			return false
		}
	}
	return true
}
