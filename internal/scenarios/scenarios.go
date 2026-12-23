// Package scenarios backs the mock Capacity Advisor server with a small,
// dependency-free store: baseline scores loaded from a YAML subset file,
// dynamic overrides, built-in scenario switching, and fault injection.
package scenarios

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Scores mirrors the Capacity Advisor score pair.
type Scores struct {
	Obtainability float64 `json:"obtainability"`
	UptimeScore   float64 `json:"uptimeScore"`
}

// Fault describes injected HTTP fault behavior for the advice endpoint.
type Fault struct {
	Enabled    bool    `json:"enabled"`
	StatusCode int     `json:"statusCode"`
	LatencyMs  float64 `json:"latencyMs"`
}

// Built-in scenario names accepted by the admin API.
var scenarioNames = []string{"healthy", "zone-degraded", "spot-stockout", "flapping", "baseline"}

// Shard is one concrete placement recommendation returned by the API.
type Shard struct {
	Zone          string `json:"zone"`
	MachineType   string `json:"machineType"`
	InstanceCount int    `json:"instanceCount"`
}

// Store holds the mutable mock state.
type Store struct {
	mu         sync.Mutex
	configPath string
	baseline   map[string]Scores // keys: "zone:<z>" and "family:<f>"
	active     string
	overrides  map[string]Scores
	fault      Fault
	// nowUnix is injectable for deterministic flapping tests.
	nowUnix func() int64
}

// NewStore creates a store bound to a baseline config path.
func NewStore(configPath string) *Store {
	return &Store{
		configPath: configPath,
		baseline:   map[string]Scores{},
		active:     "baseline",
		overrides:  map[string]Scores{},
		nowUnix:    func() int64 { return time.Now().Unix() },
	}
}

// SetClock replaces the wall clock used by the flapping scenario.
func (s *Store) SetClock(nowUnix func() int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nowUnix = nowUnix
}

// Load parses the baseline YAML config. Missing file falls back to embedded
// defaults so the mock always starts.
func (s *Store) Load() error {
	data, err := readFile(s.configPath)
	if err != nil {
		s.baseline = defaultBaseline()
		return nil
	}
	root, err := parseYAMLSubset(data)
	if err != nil {
		return fmt.Errorf("parse %s: %w", s.configPath, err)
	}
	s.baseline = extractScores(root)
	return nil
}

func readFile(path string) ([]byte, error) {
	// Indirection so tests can swap it.
	return osReadFile(path)
}

var osReadFile = func(path string) ([]byte, error) {
	f, err := openFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// ActiveScenario returns the current scenario name.
func (s *Store) ActiveScenario() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

// FaultState returns a copy of the current fault injection state.
func (s *Store) FaultState() Fault {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fault
}

// SetFault installs fault injection.
func (s *Store) SetFault(f Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = f
}

// SetScenario switches the active scenario.
func (s *Store) SetScenario(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range scenarioNames {
		if n == name {
			s.active = name
			return nil
		}
	}
	return fmt.Errorf("unknown scenario %q (valid: %s)", name, strings.Join(scenarioNames, ", "))
}

// Override pins scores for a zone and/or machine family. Empty strings are
// ignored.
func (s *Store) Override(zone, machineFamily string, obtainability, uptimeScore float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := Scores{Obtainability: obtainability, UptimeScore: uptimeScore}
	if zone != "" {
		s.overrides["zone:"+zone] = sc
	}
	if machineFamily != "" {
		s.overrides["family:"+machineFamily] = sc
	}
}

// ClearOverrides removes all pins.
func (s *Store) ClearOverrides() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.overrides = map[string]Scores{}
}

// ScoreFor returns the combined score for a machine family across zones.
func (s *Store) ScoreFor(machineFamily string, zones []string, spot bool) Scores {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(zones) == 0 {
		return s.scoreLocked("", machineFamily, spot)
	}
	var ob, up float64
	for _, z := range zones {
		sc := s.scoreLocked(z, machineFamily, spot)
		ob += sc.Obtainability
		up += sc.UptimeScore
	}
	n := float64(len(zones))
	return Scores{Obtainability: ob / n, UptimeScore: up / n}
}

func (s *Store) scoreLocked(zone, machineFamily string, spot bool) Scores {
	if sc, ok := s.overrides["zone:"+zone]; ok {
		return sc
	}
	if sc, ok := s.overrides["family:"+machineFamily]; ok {
		return sc
	}
	return s.scenarioScoreLocked(zone, machineFamily, spot)
}

func (s *Store) scenarioScoreLocked(zone, machineFamily string, spot bool) Scores {
	switch s.active {
	case "healthy":
		// High everywhere, with a deterministic per-zone spread so ranking
		// tie-breaks are stable.
		if zone == "us-east1-b" {
			return Scores{0.8, 0.85}
		}
		return Scores{0.9, 0.9}
	case "zone-degraded":
		if zone == "us-east1-b" {
			return Scores{0.9, 0.3}
		}
		return Scores{0.9, 0.9}
	case "spot-stockout":
		if spot {
			return Scores{0.02, 0.9}
		}
		return Scores{0.9, 0.9}
	case "flapping":
		// Oscillates on a 30s period to exercise controller hysteresis.
		if (s.nowUnix()/30)%2 == 0 {
			return Scores{0.9, 0.9}
		}
		return Scores{0.25, 0.9}
	default:
		return s.baselineScoreLocked(zone, machineFamily)
	}
}

func (s *Store) baselineScoreLocked(zone, machineFamily string) Scores {
	if zone != "" {
		if sc, ok := s.baseline["zone:"+zone]; ok {
			return sc
		}
	}
	if sc, ok := s.baseline["family:"+machineFamily]; ok {
		return sc
	}
	return Scores{0.5, 0.5}
}

// StateSnapshot is returned by GET /admin/state.
type StateSnapshot struct {
	ActiveScenario string            `json:"activeScenario"`
	Overrides      map[string]Scores `json:"overrides"`
	Fault          Fault             `json:"fault"`
	Scores         map[string]Scores `json:"scores"`
}

// State returns a snapshot for inspection.
func (s *Store) State() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	scores := map[string]Scores{}
	for k, v := range s.baseline {
		scores[k] = v
	}
	for k, v := range s.overrides {
		scores[k] = v
	}
	return StateSnapshot{ActiveScenario: s.active, Overrides: s.overrides, Fault: s.fault, Scores: scores}
}

// ---- minimal YAML subset parser (block maps + scalar leaves only) ----

func parseYAMLSubset(data []byte) (map[string]any, error) {
	root := map[string]any{}
	type frame struct {
		indent int
		m      map[string]any
	}
	stack := []frame{{-1, root}}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if !strings.Contains(trimmed, ":") {
			continue
		}
		idx := strings.Index(trimmed, ":")
		key := strings.TrimSpace(trimmed[:idx])
		val := strings.TrimSpace(trimmed[idx+1:])
		for len(stack) > 1 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		top := stack[len(stack)-1]
		if val == "" {
			child := map[string]any{}
			top.m[key] = child
			stack = append(stack, frame{indent, child})
		} else {
			top.m[key] = parseScalar(val)
		}
	}
	return root, nil
}

func parseScalar(val string) any {
	val = strings.Trim(val, `"'`)
	if f, err := strconv.ParseFloat(val, 64); err == nil {
		return f
	}
	return val
}

func extractScores(root map[string]any) map[string]Scores {
	out := map[string]Scores{}
	for _, section := range []string{"zones", "machineFamilies"} {
		sec, ok := root["baseline"].(map[string]any)[section]
		if !ok {
			continue
		}
		prefix := map[string]string{"zones": "zone:", "machineFamilies": "family:"}[section]
		for k, v := range sec.(map[string]any) {
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			sc := Scores{}
			if f, ok := m["obtainability"].(float64); ok {
				sc.Obtainability = f
			}
			if f, ok := m["uptimeScore"].(float64); ok {
				sc.UptimeScore = f
			}
			out[prefix+k] = sc
		}
	}
	return out
}

func defaultBaseline() map[string]Scores {
	return map[string]Scores{
		"zone:us-east1-b":    {0.85, 0.85},
		"zone:us-east1-c":    {0.9, 0.9},
		"zone:us-east1-d":    {0.8, 0.8},
		"family:c2-standard": {0.9, 0.9},
		"family:n2-standard": {0.85, 0.8},
	}
}
