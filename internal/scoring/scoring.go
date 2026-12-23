// Package scoring implements the weighted priority scoring, hysteresis
// cooldown state machine, and zone/machine-family circuit breaker used by
// the provistron spot capacity controller.
package scoring

import (
	"sort"
	"sync"
	"time"
)

// Config tunes the scoring engine.
type Config struct {
	WeightObtainability float64
	WeightUptime        float64
	MinObtainability    float64
	MinUptimeScore      float64
	HysteresisCooldown  time.Duration
	BreakerTTL          time.Duration
}

// Scores holds the two Capacity Advisor signals used by the scoring engine.
type Scores struct {
	Obtainability float64 `json:"obtainability"`
	UptimeScore   float64 `json:"uptimeScore"`
}

// Candidate is one spot placement option under evaluation.
type Candidate struct {
	Name          string
	MachineFamily string
	MachineType   string
	Zone          string
	Obtainability float64
	UptimeScore   float64
}

// Combined returns the weighted combined priority score.
func (c Candidate) Combined(cfg Config) float64 {
	return cfg.WeightObtainability*c.Obtainability + cfg.WeightUptime*c.UptimeScore
}

// AboveThresholds reports whether the candidate clears both minimums.
func (c Candidate) AboveThresholds(cfg Config) bool {
	return c.Obtainability >= cfg.MinObtainability && c.UptimeScore >= cfg.MinUptimeScore
}

// BreakerKey identifies a circuit breaker by machine family and zone.
func BreakerKey(machineFamily, zone string) string {
	return machineFamily + "|" + zone
}

// Breaker is a TTL circuit breaker keyed by machine family + zone.
type Breaker struct {
	ttl time.Duration

	mu      sync.Mutex
	clock   func() time.Time
	tripped map[string]time.Time
}

// NewBreaker returns a breaker whose trips expire after ttl.
func NewBreaker(ttl time.Duration) *Breaker {
	return &Breaker{ttl: ttl, clock: time.Now, tripped: map[string]time.Time{}}
}

// SetClock overrides the breaker clock (for tests).
func (b *Breaker) SetClock(clock func() time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.clock = clock
}

// Trip opens the breaker for the given machine family and zone.
func (b *Breaker) Trip(machineFamily, zone string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tripped[BreakerKey(machineFamily, zone)] = b.now()
}

// Open reports whether the breaker for the given machine family and zone is
// currently tripped (and not yet expired).
func (b *Breaker) Open(machineFamily, zone string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	trippedAt, ok := b.tripped[BreakerKey(machineFamily, zone)]
	if !ok {
		return false
	}
	if b.now().Sub(trippedAt) > b.ttl {
		delete(b.tripped, BreakerKey(machineFamily, zone))
		return false
	}
	return true
}

// Reset clears every tripped breaker.
func (b *Breaker) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tripped = map[string]time.Time{}
}

func (b *Breaker) now() time.Time {
	if b.clock == nil {
		return time.Now()
	}
	return b.clock()
}

// Engine tracks hysteresis state across reconciliations and ranks spot
// candidates. A candidate that drops below the thresholds is demoted
// immediately; re-promoting it requires the candidate to remain above the
// thresholds for at least HysteresisCooldown.
type Engine struct {
	cfg Config

	mu      sync.Mutex
	clock   func() time.Time
	streak  map[string]time.Time // candidate name -> when it became continuously healthy
	demoted map[string]bool      // candidate names awaiting cooldown re-promotion
}

// NewEngine builds a scoring engine.
func NewEngine(cfg Config) *Engine {
	return &Engine{
		cfg:     cfg,
		clock:   time.Now,
		streak:  map[string]time.Time{},
		demoted: map[string]bool{},
	}
}

// SetClock overrides the engine clock (for tests).
func (e *Engine) SetClock(clock func() time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clock = clock
}

// Rank returns the candidates eligible for top priority, ordered by combined
// score descending. blocked maps candidate names that must be excluded
// (e.g. circuit-broken machine family/zone pairs).
func (e *Engine) Rank(cands []Candidate, blocked map[string]bool) []Candidate {
	now := e.now()
	var ranked []Candidate

	e.mu.Lock()
	defer e.mu.Unlock()

	for _, c := range cands {
		healthy := c.AboveThresholds(e.cfg) && !blocked[c.Name]
		if !healthy {
			delete(e.streak, c.Name)
			e.demoted[c.Name] = true
			continue
		}
		if !e.demoted[c.Name] {
			ranked = append(ranked, c)
			continue
		}
		// Demoted candidate: only re-promote after a sustained recovery.
		started, ok := e.streak[c.Name]
		if !ok {
			e.streak[c.Name] = now
			continue
		}
		if now.Sub(started) >= e.cfg.HysteresisCooldown {
			delete(e.demoted, c.Name)
			ranked = append(ranked, c)
		}
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		return ranked[i].Combined(e.cfg) > ranked[j].Combined(e.cfg)
	})
	return ranked
}

func (e *Engine) now() time.Time {
	if e.clock == nil {
		return time.Now()
	}
	return e.clock()
}
