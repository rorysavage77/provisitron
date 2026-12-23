// Command mock-advisor implements a lightweight mock of the Google Cloud
// Capacity Advisor API for local end-to-end testing of provistron.
package main

import (
	"encoding/json"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"provistron/internal/scenarios"
)

type adviceRequest struct {
	MachineFamily    string `json:"machineFamily"`
	TargetQuantities []struct {
		MachineType   string   `json:"machineType"`
		Zones         []string `json:"zones"`
		InstanceCount int      `json:"instanceCount"`
	} `json:"targetQuantities"`
}

type adviceResponse struct {
	Recommendations []struct {
		Scores  scenarios.Scores  `json:"scores"`
		Shards  []scenarios.Shard `json:"shards,omitempty"`
		Message string            `json:"message,omitempty"`
	} `json:"recommendations"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func main() {
	addr := flag.String("addr", ":8090", "listen address")
	config := flag.String("config", "/config/scenarios/default.yaml", "baseline scores YAML")
	flag.Parse()

	store := scenarios.NewStore(*config)
	if err := store.Load(); err != nil {
		slog.Error("load baseline config", "err", err)
		os.Exit(1)
	}
	slog.Info("mock capacity advisor listening", "addr", addr, "config", *config)

	mux := http.NewServeMux()
	mux.HandleFunc("/compute/v1/projects/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]any{"message": "method not allowed"}})
			return
		}
		var req adviceRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": err.Error()}})
			return
		}
		if len(req.TargetQuantities) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": "targetQuantities required"}})
			return
		}
		q := req.TargetQuantities[0]

		f := store.FaultState()
		if f.Enabled {
			if f.LatencyMs > 0 {
				time.Sleep(time.Duration(f.LatencyMs) * time.Millisecond)
			}
			if f.StatusCode != 0 && f.StatusCode != http.StatusOK {
				writeJSON(w, f.StatusCode, map[string]any{
					"error": map[string]any{"code": f.StatusCode, "message": http.StatusText(f.StatusCode)},
				})
				return
			}
		}

		var resp adviceResponse
		scores := store.ScoreFor(req.MachineFamily, q.Zones, true)
		resp.Recommendations = append(resp.Recommendations, struct {
			Scores  scenarios.Scores  `json:"scores"`
			Shards  []scenarios.Shard `json:"shards,omitempty"`
			Message string            `json:"message,omitempty"`
		}{
			Scores: scores,
			Shards: []scenarios.Shard{{Zone: firstZone(q.Zones), MachineType: q.MachineType, InstanceCount: q.InstanceCount}},
		})
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("/admin/scenario/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/admin/scenario/")
		if name == "" {
			writeJSON(w, http.StatusOK, map[string]any{"activeScenario": store.ActiveScenario()})
			return
		}
		if err := store.SetScenario(name); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": err.Error()}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"activeScenario": name})
	})

	mux.HandleFunc("/admin/override", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]any{"message": "POST required"}})
			return
		}
		var body struct {
			Zone          string  `json:"zone"`
			MachineFamily string  `json:"machineFamily"`
			Obtainability float64 `json:"obtainability"`
			UptimeScore   float64 `json:"uptimeScore"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": err.Error()}})
			return
		}
		store.Override(body.Zone, body.MachineFamily, body.Obtainability, body.UptimeScore)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/admin/fault", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			store.SetFault(scenarios.Fault{})
			writeJSON(w, http.StatusOK, map[string]any{"fault": store.FaultState()})
			return
		}
		var f scenarios.Fault
		if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": err.Error()}})
			return
		}
		f.Enabled = true
		store.SetFault(f)
		writeJSON(w, http.StatusOK, map[string]any{"fault": store.FaultState()})
	})

	mux.HandleFunc("/admin/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, store.State())
	})

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	if err := http.ListenAndServe(*addr, mux); err != nil {
		slog.Error("server error", "err", err)
		os.Exit(1)
	}
}

func firstZone(zones []string) string {
	if len(zones) > 0 {
		return zones[0]
	}
	return "us-east1-b"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
