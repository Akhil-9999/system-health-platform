# System Health, Performance Analysis & Cloud Infrastructure

Production-grade infrastructure monitoring and performance analysis platform for large-scale distributed cloud systems — proactively surfaces anomalies across hardware, network, and service layers using statistical analysis and automated debugging.

---

## Architecture

```
                    ┌──────────────────────────────────────────────────────┐
                    │                  AWS Cloud                           │
                    │                                                      │
                    │   EC2 Instances    ECS Clusters    RDS Databases     │
                    │        │                │               │            │
                    │        └────────────────┴───────────────┘            │
                    │                         │                            │
                    │              CloudWatch Metrics API                  │
                    └─────────────────────────┼────────────────────────────┘
                                              │
                    ┌─────────────────────────▼────────────────────────────┐
                    │            Health Monitor (Go)                       │
                    │                                                      │
                    │  ┌──────────────┐ ┌──────────────┐ ┌─────────────┐ │
                    │  │ AWS Collector │ │  K8s Collector│ │Node Collector│ │
                    │  │ EC2/ECS/RDS  │ │ Nodes/Pods   │ │ /proc/*     │ │
                    │  └──────┬───────┘ └──────┬────────┘ └──────┬──────┘ │
                    │         └────────────────┼──────────────────┘        │
                    │                          │                           │
                    │         ┌────────────────▼──────────────────┐       │
                    │         │     MetricStore (ring buffer 24h)  │       │
                    │         └────────────────┬──────────────────┘       │
                    │                          │                           │
                    │         ┌────────────────▼──────────────────┐       │
                    │         │  AnomalyDetector (Z-score/IQR/EWMA)│       │
                    │         └────────────────┬──────────────────┘       │
                    │                          │                           │
                    │         ┌────────────────▼──────────────────┐       │
                    │         │  Alert Router (Slack / PagerDuty)  │       │
                    │         └───────────────────────────────────┘       │
                    │                                                      │
                    │  REST API: /api/v1/{metrics,nodes,anomalies,summary} │
                    │  Prometheus: /metrics                                │
                    └──────────────────────────┬───────────────────────────┘
                                               │
                    ┌──────────────────────────▼───────────────────────────┐
                    │         Perf Analyzer (Python / FastAPI)              │
                    │                                                       │
                    │  StatisticalAnalyzer   AutoDebugger   ReportGenerator │
                    │  ├─ trend()            ├─ CPU rules   ├─ HTML report  │
                    │  ├─ percentiles()      ├─ Memory      ├─ Chart embed  │
                    │  ├─ change_points()    ├─ Network     └─ PDF export   │
                    │  ├─ correlate()        └─ K8s pods                   │
                    │  └─ seasonality()                                     │
                    │                                                       │
                    │  InfraChartBuilder (Plotly + Matplotlib)              │
                    │  ├─ time_series_with_anomalies()                     │
                    │  ├─ resource_heatmap()                               │
                    │  └─ percentile_distribution()                        │
                    └──────────────────────────┬───────────────────────────┘
                                               │
                    ┌──────────────────────────▼───────────────────────────┐
                    │  Prometheus + Grafana                                 │
                    │  14 alert rules  ·  1 overview dashboard             │
                    │  EC2 / ECS / RDS / K8s / Node / Network panels       │
                    └───────────────────────────────────────────────────────┘
```

---

## Components

### Health Monitor (Go)
Concurrent infrastructure metric collection with built-in anomaly detection.

| Component | Description |
|---|---|
| **AWSCollector** | Auto-discovers EC2/ECS/RDS via AWS APIs; fetches 15 CloudWatch metrics concurrently; tag-filter support for multi-team environments |
| **KubernetesCollector** | Reads node conditions (Ready/MemoryPressure/DiskPressure), capacity, allocatable resources, and pod phase counts; no metrics-server required |
| **NodeCollector** | Parses `/proc/stat`, `/proc/meminfo`, `/proc/net/dev`, `/proc/diskstats`, `/proc/loadavg` for host-level hardware metrics |
| **MetricStore** | Thread-safe ring buffer keyed by metric name; O(1) append; configurable retention window (default 24h) |
| **AnomalyDetector** | Three complementary algorithms: Z-score (deviation from mean), IQR Tukey fences (robust outlier), EWMA step-change (sudden shifts) |
| **Alert Router** | Deduplication window prevents alert storms; Slack + PagerDuty v2 sinks; severity gating |
| **REST API** | `/api/v1/metrics`, `/api/v1/anomalies`, `/api/v1/nodes`, `/api/v1/summary` |

### Perf Analyzer (Python)
Statistical analysis pipeline and automated debugging engine.

| Component | Description |
|---|---|
| **StatisticalAnalyzer** | OLS trend (R², p-value, slope), full percentile distribution (p50→p99.9), CUSUM change-point detection, Pearson+Spearman cross-correlation with lag, STL-style seasonal decomposition |
| **AutoDebugger** | Rule-based diagnostic playbook: CPU saturation, memory pressure, network degradation, K8s pod instability — produces ranked `IncidentReport` with evidence and remediation steps |
| **InfraChartBuilder** | Plotly interactive charts (time-series, heatmaps, percentile bars) + Matplotlib PNG for PDF embedding |
| **ReportGenerator** | Jinja2 dark-theme HTML report with embedded charts, change-point tables, and incident diagnosis — output suitable for post-incident reviews and capacity planning |
| **FastAPI** | 10 REST endpoints covering the full analysis stack; `/report/html` generates a complete stakeholder report on demand |

### Observability Stack
- **Prometheus** — 14 alert rules covering CPU, memory, disk I/O, network errors, K8s node health, RDS latency, ECS saturation
- **Grafana** — pre-provisioned dashboard with stat panels, time-series, network, pod counts, and firing-alerts table
- **Kubernetes** — RBAC-scoped `ClusterRole` (read-only), `PodDisruptionBudget`, topology spread constraints

---

## Quick Start

```bash
git clone https://github.com/akhil/system-health-platform
cd system-health-platform

# Configure AWS credentials
export AWS_ACCESS_KEY_ID=...
export AWS_SECRET_ACCESS_KEY=...
export AWS_REGION=us-east-1

# Start all services
docker compose -f deploy/docker/docker-compose.yml up --build

# Verify
curl http://localhost:9100/healthz
curl http://localhost:9100/api/v1/summary
curl http://localhost:8091/health

# Open dashboards
open http://localhost:3000   # Grafana (admin/admin)
open http://localhost:9090   # Prometheus
```

### Kubernetes

```bash
kubectl apply -f deploy/kubernetes/manifests/
kubectl rollout status deployment/health-monitor -n system-health
kubectl rollout status deployment/perf-analyzer  -n system-health
```

### Run a performance analysis

```bash
# Trend analysis
curl -X POST http://localhost:8091/analyze/trend \
  -H "Content-Type: application/json" \
  -d '{"name":"cpu","timestamps":[...],"values":[...]}'

# Automated incident diagnosis
curl -X POST http://localhost:8091/debug/incident \
  -H "Content-Type: application/json" \
  -d '{"series":{"aws_ec2_cpu_utilization_percent":{"name":"cpu","timestamps":[...],"values":[...]}},"incident_id":"INC-001"}'

# Generate HTML health report
curl -X POST http://localhost:8091/report/html \
  -H "Content-Type: application/json" \
  -d '{"series":{...}}' -o report.html
```

---

## Project Structure

```
system-health-platform/
├── health-monitor/                    # Go — infrastructure health monitor
│   ├── cmd/monitor/                   # Entry point + config loader
│   └── internal/
│       ├── collectors/                # AWS, Kubernetes, node metric collectors + ring-buffer store
│       ├── analyzers/                 # Anomaly detection (Z-score, IQR, EWMA)
│       ├── alerting/                  # Alert deduplication + Slack/PagerDuty dispatch
│       └── api/                       # REST API router
│
├── perf-analyzer/                     # Python — performance analysis service
│   ├── analyzers/statistical.py       # Trend, percentiles, CUSUM, correlation, seasonality
│   ├── visualizers/charts.py          # Plotly + Matplotlib chart builder
│   ├── debugger/debugger.py           # Automated root-cause diagnosis engine
│   ├── reporters/report_generator.py  # HTML report builder
│   └── api/main.py                    # FastAPI entrypoint
│
└── deploy/
    ├── docker/                        # Dockerfiles + docker-compose + Grafana provisioning
    ├── kubernetes/manifests/          # Deployment, Service, RBAC, PDB
    ├── grafana-dashboards/            # Pre-built Grafana JSON dashboard
    ├── prometheus-rules/              # 14 Prometheus alerting rules
    └── ci/                            # GitHub Actions CI/CD pipeline
```

---

## Technologies

`Go 1.22` · `Python 3.12` · `FastAPI` · `Prometheus` · `Grafana` · `AWS CloudWatch` · `AWS SDK v2` · `Kubernetes client-go` · `Plotly` · `Matplotlib` · `SciPy` · `Docker` · `GitHub Actions`
