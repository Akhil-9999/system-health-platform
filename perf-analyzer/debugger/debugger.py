"""
debugger.py
-----------
Automated debugging workflow engine for infrastructure incidents.
Implements a rule-based diagnostic playbook: given a set of anomalous
metrics, it runs a sequence of hypothesis checks and produces a
structured incident report with root-cause candidates ranked by evidence.

This mirrors the "proactively surface anomalies and resolve hardware,
network, and service issues" work from the resume context.
"""

from __future__ import annotations

import time
from dataclasses import dataclass, field
from enum import Enum
from typing import Callable, Dict, List, Optional, Tuple

import structlog

from analyzers.statistical import TimeSeries, StatisticalAnalyzer, ChangePoint

log = structlog.get_logger(__name__)


class Category(str, Enum):
    CPU        = "cpu"
    MEMORY     = "memory"
    DISK       = "disk"
    NETWORK    = "network"
    SERVICE    = "service"
    DATABASE   = "database"
    KUBERNETES = "kubernetes"
    UNKNOWN    = "unknown"


@dataclass
class Evidence:
    description: str
    confidence: float    # 0.0–1.0
    metric: str
    value: float


@dataclass
class RootCauseCandidate:
    category: Category
    hypothesis: str
    evidence: List[Evidence]
    confidence: float        # weighted average of evidence confidences
    recommended_actions: List[str]


@dataclass
class IncidentReport:
    incident_id: str
    started_at: float        # Unix timestamp
    duration_seconds: float
    affected_metrics: List[str]
    root_cause_candidates: List[RootCauseCandidate]   # sorted by confidence
    timeline: List[Dict]     # ordered list of diagnostic steps taken
    summary: str


# ── Diagnostic rules ─────────────────────────────────────────────────────────

DiagFn = Callable[[Dict[str, TimeSeries]], Optional[RootCauseCandidate]]


def _cpu_saturation_rule(series: Dict[str, TimeSeries]) -> Optional[RootCauseCandidate]:
    """Fires when CPU utilisation is trending up and p99 > 85%."""
    cpu = series.get("aws_ec2_cpu_utilization_percent") or series.get("node_cpu_usage_percent")
    if cpu is None or len(cpu) < 5:
        return None

    analyzer = StatisticalAnalyzer()
    pct  = analyzer.percentiles(cpu, threshold=85.0)
    trend = analyzer.trend(cpu)

    evidence: List[Evidence] = []
    if pct.p99 > 85:
        evidence.append(Evidence("CPU p99 exceeds 85%", 0.85, cpu.name, pct.p99))
    if pct.above_threshold_pct and pct.above_threshold_pct > 20:
        evidence.append(Evidence(f"CPU above 85% for {pct.above_threshold_pct:.0f}% of window",
                                  0.7, cpu.name, pct.above_threshold_pct))
    if trend.direction == "increasing" and trend.confidence == "high":
        evidence.append(Evidence("CPU showing strong upward trend", 0.75, cpu.name, trend.slope))

    if not evidence:
        return None

    confidence = sum(e.confidence for e in evidence) / len(evidence)
    return RootCauseCandidate(
        category=Category.CPU,
        hypothesis="CPU saturation — workload exceeds available compute capacity",
        evidence=evidence,
        confidence=confidence,
        recommended_actions=[
            "Check top CPU-consuming processes: `top -bn1 | head -20`",
            "Review auto-scaling group metrics and trigger manual scale-out",
            "Profile application with `perf top` or async-profiler",
            "Check for hot-loop bugs: look for 100% single-core utilisation",
            "Inspect CloudWatch EC2 CPUCreditBalance for T-class instances",
        ],
    )


def _memory_pressure_rule(series: Dict[str, TimeSeries]) -> Optional[RootCauseCandidate]:
    """Fires when available memory is declining or swap usage is climbing."""
    mem_avail = series.get("node_memory_available_bytes")
    mem_total = series.get("node_memory_total_bytes")

    if mem_avail is None or len(mem_avail) < 5:
        return None

    analyzer = StatisticalAnalyzer()
    trend = analyzer.trend(mem_avail)
    evidence: List[Evidence] = []

    if trend.direction == "decreasing" and trend.confidence in ("high", "medium"):
        evidence.append(Evidence("Available memory decreasing", 0.8, mem_avail.name, trend.slope))

    pct = analyzer.percentiles(mem_avail)
    if mem_total and len(mem_total.values) > 0:
        total = mem_total.values[-1]
        avail_pct = (pct.p50 / total) * 100 if total > 0 else 100
        if avail_pct < 15:
            evidence.append(Evidence(f"Only {avail_pct:.0f}% memory free at p50",
                                      0.9, mem_avail.name, avail_pct))

    if not evidence:
        return None

    confidence = sum(e.confidence for e in evidence) / len(evidence)
    return RootCauseCandidate(
        category=Category.MEMORY,
        hypothesis="Memory pressure — heap growth or memory leak suspected",
        evidence=evidence,
        confidence=confidence,
        recommended_actions=[
            "Capture heap dump: `jmap -dump:live,format=b,file=heap.hprof <pid>`",
            "Check for OOM events: `dmesg | grep -i 'out of memory'`",
            "Review JVM/Python GC metrics for collection frequency",
            "Inspect K8s pod memory limits: `kubectl top pods -A`",
            "Consider adding memory profiling to the service (py-spy, async-profiler)",
        ],
    )


def _network_degradation_rule(series: Dict[str, TimeSeries]) -> Optional[RootCauseCandidate]:
    """Fires when network error rate is elevated or bandwidth is saturated."""
    rx_err  = series.get("node_network_receive_errors_total")
    tx_err  = series.get("node_network_transmit_errors_total")
    rx_bytes = series.get("node_network_receive_bytes_total")

    evidence: List[Evidence] = []
    analyzer = StatisticalAnalyzer()

    for err_ts, direction in [(rx_err, "receive"), (tx_err, "transmit")]:
        if err_ts and len(err_ts) >= 5:
            trend = analyzer.trend(err_ts)
            if trend.direction == "increasing" and trend.slope > 0:
                evidence.append(Evidence(
                    f"Network {direction} errors increasing (slope={trend.slope:.2f}/s)",
                    0.85, err_ts.name, trend.slope,
                ))

    if rx_bytes and len(rx_bytes) >= 5:
        changes = analyzer.change_points(rx_bytes, min_magnitude=0.3)
        for cp in changes:
            if cp.severity in ("warning", "critical"):
                evidence.append(Evidence(
                    f"RX bandwidth change-point: {cp.magnitude*100:.0f}% shift",
                    0.7, rx_bytes.name, cp.magnitude,
                ))

    if not evidence:
        return None

    confidence = sum(e.confidence for e in evidence) / len(evidence)
    return RootCauseCandidate(
        category=Category.NETWORK,
        hypothesis="Network degradation — packet loss, link saturation, or NIC issue",
        evidence=evidence,
        confidence=confidence,
        recommended_actions=[
            "Check interface stats: `ip -s link` or `ethtool -S <iface>`",
            "Inspect AWS VPC Flow Logs for dropped packets",
            "Run `mtr` / `traceroute` to identify hop-level latency",
            "Check Security Group and NACL rules for unexpected blocks",
            "Review CloudWatch NetworkIn/Out for NIC saturation",
        ],
    )


def _k8s_pod_instability_rule(series: Dict[str, TimeSeries]) -> Optional[RootCauseCandidate]:
    """Fires when non-Running pod count is elevated."""
    for phase in ("Failed", "Pending", "Unknown"):
        key = f"k8s_pod_count__{phase.lower()}"
        ts  = series.get(key)
        if ts and len(ts.values) > 0 and ts.values[-1] > 0:
            return RootCauseCandidate(
                category=Category.KUBERNETES,
                hypothesis=f"K8s pod instability — pods in {phase} state",
                evidence=[Evidence(f"{ts.values[-1]:.0f} pods in {phase}", 0.9, ts.name, ts.values[-1])],
                confidence=0.85,
                recommended_actions=[
                    f"Inspect failing pods: `kubectl get pods -A --field-selector=status.phase={phase}`",
                    "Check pod events: `kubectl describe pod <name>`",
                    "Review resource limits and OOMKilled events",
                    "Verify image pull secrets and registry availability",
                ],
            )
    return None


# ── Debugger engine ───────────────────────────────────────────────────────────

_RULES: List[DiagFn] = [
    _cpu_saturation_rule,
    _memory_pressure_rule,
    _network_degradation_rule,
    _k8s_pod_instability_rule,
]


class AutoDebugger:
    """
    Runs all diagnostic rules against a snapshot of metric time-series
    and produces a ranked IncidentReport.

    Example::

        debugger = AutoDebugger()
        report = debugger.diagnose(
            series={"aws_ec2_cpu_utilization_percent": cpu_ts, ...},
            incident_id="INC-20240615-001",
        )
        print(report.summary)
        for cand in report.root_cause_candidates:
            print(cand.hypothesis, cand.confidence)
    """

    def diagnose(
        self,
        series: Dict[str, TimeSeries],
        incident_id: str = "",
    ) -> IncidentReport:
        t0 = time.time()
        timeline = []
        candidates: List[RootCauseCandidate] = []

        if not incident_id:
            incident_id = f"INC-{int(t0)}"

        for rule in _RULES:
            step_start = time.time()
            try:
                result = rule(series)
                if result:
                    candidates.append(result)
                    timeline.append({
                        "rule": rule.__name__,
                        "category": result.category,
                        "confidence": result.confidence,
                        "duration_ms": round((time.time() - step_start) * 1000, 1),
                        "finding": result.hypothesis,
                    })
                    log.info("rule matched", rule=rule.__name__, confidence=result.confidence)
                else:
                    timeline.append({
                        "rule": rule.__name__,
                        "category": "no_match",
                        "duration_ms": round((time.time() - step_start) * 1000, 1),
                    })
            except Exception as exc:
                log.error("rule error", rule=rule.__name__, error=str(exc))
                timeline.append({"rule": rule.__name__, "error": str(exc)})

        # Sort by confidence descending
        candidates.sort(key=lambda c: c.confidence, reverse=True)

        summary = _generate_summary(candidates)

        return IncidentReport(
            incident_id=incident_id,
            started_at=t0,
            duration_seconds=time.time() - t0,
            affected_metrics=list(series.keys()),
            root_cause_candidates=candidates,
            timeline=timeline,
            summary=summary,
        )


def _generate_summary(candidates: List[RootCauseCandidate]) -> str:
    if not candidates:
        return "No root cause identified. Manual investigation required."
    top = candidates[0]
    conf_str = "high" if top.confidence > 0.75 else ("moderate" if top.confidence > 0.5 else "low")
    return (
        f"Most likely root cause ({conf_str} confidence, {top.confidence:.0%}): "
        f"{top.hypothesis}. "
        f"Top action: {top.recommended_actions[0] if top.recommended_actions else 'N/A'}."
    )
