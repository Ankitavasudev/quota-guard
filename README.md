# quota-guard

A Kubernetes operator that watches per-namespace CPU and memory **request budgets** and keeps the namespace honest.

Declare one `ResourceBudget` per namespace, and quota-guard continuously sums the pod requests scheduled there, writes the result back into the CR's status, emits a Kubernetes event and Prometheus metrics, and flips a `WithinBudget` condition — so a namespace that quietly outgrows its budget is visible in `kubectl get rb`, not in a surprise bill.

![CI](https://github.com/Ankitavasudev/quota-guard/actions/workflows/ci.yml/badge.svg) ![codecov](https://codecov.io/gh/Ankitavasudev/quota-guard/branch/main/graph/badge.svg)
[![Release](https://img.shields.io/github/v/release/Ankitavasudev/quota-guard?logo=github)](https://github.com/Ankitavasudev/quota-guard/releases)
![Go](https://img.shields.io/badge/go-1.25-00ADD8?logo=go&logoColor=white)
![license](https://img.shields.io/badge/license-MIT-green)

## Why this exists

Kubernetes lets you set per-container `requests`, but it never tells you that the *namespace* as a whole has outgrown the requests you reserved. kubecost tells you the cost; the scheduler refuses to place new pods when requests lie. quota-guard is the missing signal between those two:

- **Input:** one `ResourceBudget` custom resource per namespace.
- **Observed:** sum of `resources.requests` across all Running pods in the namespace.
- **Output:** CR status (`observedCpu`, `observedMemory`, `pods`, `withinBudget`, conditions), an Event on transition, and three Prometheus gauges.

It deliberately does **not** block scheduling — that's what ResourceQuota and admission webhooks are for. quota-guard gives you the visibility layer: run it next to ResourceQuota, or against namespaces where quota hasn't been set yet.

## Architecture

```mermaid
flowchart LR
  RB[ResourceBudget CR] -->|watches| OP[quota-guard operator]
  PODS[core/v1 Pods] -->|watches| OP
  OP -->|reconcile| SUM[sum requests]
  SUM --> STATUS[CR status + conditions]
  SUM --> EVENT[K8s Event]
  SUM --> METRICS[Prometheus gauges]
```


Built with [controller-runtime](https://github.com/kubernetes-sigs/controller-runtime): one reconciler, a predicate filter on Pod events, and a manager with a metrics endpoint and health probes.

## Quickstart (kind)

```bash
# create a local cluster
kind create cluster --name quota-guard-demo

# apply the CRD + RBAC + controller
make deploy

# create a demo namespace with a budget of 1500m CPU / 2Gi memory
make demo-apply

# watch the status fill in
watch kubectl get rb -n demo
```

Example output:

```
NAME   CPU USED   MEMORY USED   PODS   WITHIN BUDGET
main   500m       512Mi         2      true
```

If the budget gets exceeded you'll see an Event:

```
quota-guard  Warning  OverBudget  pod requests (1500m CPU, 3.5Gi memory) exceed the budget (1500m CPU, 2Gi memory)
```

## Install via Helm

```bash
helm install quota-guard ./deploy/helm/quota-guard \
  --namespace quota-guard-system --create-namespace
```

Override values in `deploy/helm/quota-guard/values.yaml` (image tag, resources, replicas).

## CRD

```yaml
apiVersion: guard.ankaita.dev/v1alpha1
kind: ResourceBudget
metadata:
  name: main
spec:
  cpu: "1500m"
  memory: "2Gi"
```

| Field | Meaning |
|---|---|
| `spec.cpu` | Aggregate CPU request capacity for the namespace (`500m`, `4`, …) |
| `spec.memory` | Aggregate memory request capacity (`512Mi`, `2Gi`, …) |
| `status.observedCpu` | Sum of pod CPU requests right now |
| `status.observedMemory` | Sum of pod memory requests right now |
| `status.withinBudget` | `true` while pods fit |
| `status.conditions[WithinBudget]` | `True`/`False` + reason (`WithinBudget`/`OverBudget`) |

Succeeded and failed pods are excluded. Pending pods still count, because their
requests are already reserved by the scheduler.

## Metrics

| Metric | Type | Labels |
|---|---|---|
| `quota_guard_cpu_request_millicores` | gauge | `namespace` |
| `quota_guard_cpu_budget_millicores` | gauge | `namespace` |
| `quota_guard_memory_request_bytes` | gauge | `namespace` |
| `quota_guard_memory_budget_bytes` | gauge | `namespace` |
| `quota_guard_storage_request_bytes` | gauge | `namespace` |
| `quota_guard_ephemeral_storage_request_bytes` | gauge | `namespace` |
| `quota_guard_over_budget` | gauge | `namespace` (1/0) |

The budget gauges are exported next to the usage gauges so a dashboard can plot
`request / budget` without teaching Prometheus the CRD:

```promql
quota_guard_cpu_request_millicores
  / clamp_min(quota_guard_cpu_budget_millicores, 1)
```

### Monitoring

`deploy/service-monitor.yaml` scrapes the metrics Service on clusters that run
the Prometheus Operator. `deploy/grafana-dashboard.json` is a ready dashboard
with the over-budget count, CPU and memory usage next to their budgets, and a
per-namespace utilisation bar gauge.

```bash
kubectl apply -f deploy/service-monitor.yaml
# then import deploy/grafana-dashboard.json in Grafana
```

## Development

```bash
make test         # unit tests (fake client — no cluster needed)
make test-envtest # integration test against real etcd + kube-apiserver
make vet
make fmt
make build
```

The unit tests cover within/over budget, cross-namespace isolation,
succeeded/failed pod exclusion, missing-budget no-op, condition wiring, and the
metric values. `make test-envtest` installs the CRD into a real API server, so
it also proves that the status subresource accepts the update and that the
observed quantities are what a cluster would report.

## Demo

Run the bundled end-to-end demo against a real local control plane:

```bash
go install sigs.k8s.io/controller-runtime/tools/setup-envtest@latest
setup-envtest use 1.31.x --bin-dir ./envtest
KUBEBUILDER_ASSETS=./envtest/k8s/1.31.0-<suite>-<arch> go run ./cmd/envtest-demo
```

It installs the CRD, creates a namespace with a 1-core budget, spins up two pods
that overrun it, prints the `OverBudget` status + Event, deletes a pod, and
prints the flip back to `WithinBudget`.

## What this demonstrates

- Writing a real Kubernetes operator: CRD schema, status subresource, reconcile loop, events, metrics
- API design: one small custom resource, clear spec/status split
- Production plumbing: health/readiness probes, RBAC, Helm chart, distroless image, CI, envtest integration test
- Honest telemetry: conditions follow the `meta.SetStatusCondition` convention — kubectl plugin-friendly

## Roadmap

- [ ] Admission webhook to soft-reject pods that would exceed the budget
- [ ] `--enforce=webhook` mode with cert-manager wiring
- [ ] Gatekeeper constraint templates equivalent

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Issues and PRs welcome.

## Adopters

Using quota-guard in production? Open a PR to add your organization here.

| Organization | Use case |
|---|---|
| _your org here_ | _e.g. namespace capacity governance_ |

## Troubleshooting

- **Status shows `observedCpu: 0`** — pods may not have `resources.requests` set. quota-guard only counts requested resources.
- **`WithinBudget` stuck `false`** — check `kubectl describe rb <name>` for the condition message; usually a single pod exceeds the budget.
- **No metrics on `:8080`** — ensure the Service targets port 8080 and the pod is ready (`kubectl get pods`).
- **CRD not found after install** — run `make deploy` or `kubectl apply -f config/crd/`.

## License

MIT
