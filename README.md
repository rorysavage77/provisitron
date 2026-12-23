# provistron

A Kubernetes controller that dynamically manages GKE **Spot instance priority
and on-demand fallback** using Google Cloud **Capacity Advisor** scores
(`obtainability` and `uptimeScore`), paired with a local **mock Capacity
Advisor** server so everything builds and tests end-to-end inside a `kind`
cluster.

## Layout

- `cmd/controller` — the spot capacity controller (reconciles `ComputeClass`).
- `cmd/mock-advisor` — lightweight HTTP mock of the GCP Capacity Advisor API.
- `internal/advisor` — Capacity Advisor client (configurable base URL, auth-skip for local).
- `internal/scoring` — weighted scoring, hysteresis/cooldown state machine, circuit breaker.
- `internal/cluster` — domain types + pure reconcile logic (unit-testable without a cluster).
- `internal/kube` — dependency-free minimal Kubernetes REST client.
- `deploy/` — kind config, `ComputeClass` CRD stub, RBAC, mock + controller manifests.
- `config/scenarios/default.yaml` — baseline zone/machine-family scores.
- `scripts/test-e2e.sh` — full kind end-to-end scenario run.
- `Makefile`, `Dockerfile` — build, test, deploy-kind, test-e2e, run-scenarios.

## Quickstart (local, no cluster)

```sh
# Unit tests
make test-unit

# Run the mock advisor and walk through each scenario by hand
make run-scenarios
```

## Quickstart (kind end-to-end)

```sh
# Builds images, creates a kind cluster, deploys the CRD + controller +
# mock, applies a sample ComputeClass, and runs the scenario assertions
# (zone-degraded demotes us-east1-b, spot-stockout moves on-demand to index 0,
#  a 503 fault retains last good state, healthy recovers to spot).
make test-e2e
```

## Controller flags

| Flag | Default | Meaning |
|---|---|---|
| `--capacity-advisor-endpoint` | GCP URL | Non-GCP URL disables OAuth and allows HTTP for local testing |
| `--gcp-project` / `--gcp-region` | — | Target project / region |
| `--reconcile-interval` | `60s` | Capacity Advisor poll interval |
| `--min-obtainability` | `0.5` | Below this a spot candidate is demoted |
| `--min-uptime-score` | `0.6` | Below this a spot candidate is demoted |
| `--weight-obtainability` | `0.5` | Weight for combined priority score |
| `--weight-uptime` | `0.5` | Weight for combined priority score |
| `--hysteresis-cooldown` | `5m` | Time a demoted candidate must stay healthy before re-promotion |
| `--enable-ondemand-fallback` | `true` | Keep a `spot:false` rule at the bottom (index 0 when all spot fails) |
| `--breaker-ttl` | `10m` | Circuit breaker TTL for real stockout events |

## Mock admin API

- `POST /admin/override` — pin `obtainability`/`uptimeScore` for a zone and/or machine family.
- `POST /admin/scenario/{healthy,zone-degraded,spot-stockout,flapping}` — switch scenarios.
- `POST /admin/fault` — inject HTTP `429`/`503` or latency.
- `DELETE /admin/fault` — clear fault injection.
- `GET /admin/state` — inspect current scores and fault state.
