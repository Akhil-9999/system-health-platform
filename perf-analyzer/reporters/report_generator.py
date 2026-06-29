"""
report_generator.py
-------------------
Generates structured HTML and PDF performance analysis reports.
Used for daily infrastructure health digests, post-incident reviews,
and capacity planning documentation shared across networking, compute,
and platform teams.
"""

from __future__ import annotations

import base64
import json
import time
from dataclasses import dataclass, field
from typing import Dict, List, Optional

import structlog
from jinja2 import Environment, BaseLoader

from analyzers.statistical import (
    TimeSeries, StatisticalAnalyzer, PercentileReport, TrendResult, ChangePoint,
)
from debugger.debugger import IncidentReport
from visualizers.charts import InfraChartBuilder

log = structlog.get_logger(__name__)

# Embedded HTML template (no filesystem dependency)
_REPORT_TEMPLATE = """
<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<title>{{ title }}</title>
<style>
  body { font-family: 'Segoe UI', sans-serif; background: #0f0f1a; color: #e0e0e0; margin: 0; padding: 24px; }
  h1 { color: #4ecdc4; border-bottom: 2px solid #4ecdc4; padding-bottom: 8px; }
  h2 { color: #a29bfe; margin-top: 32px; }
  h3 { color: #74b9ff; }
  .card { background: #1a1a2e; border: 1px solid #2d2d44; border-radius: 8px; padding: 16px; margin: 12px 0; }
  .metric-row { display: flex; gap: 16px; flex-wrap: wrap; }
  .metric-box { background: #16213e; border-radius: 6px; padding: 12px 20px; min-width: 140px; }
  .metric-label { font-size: 11px; color: #888; text-transform: uppercase; letter-spacing: 1px; }
  .metric-value { font-size: 24px; font-weight: 700; color: #4ecdc4; }
  .severity-critical { color: #e74c3c; }
  .severity-warning  { color: #f39c12; }
  .severity-info     { color: #3498db; }
  .action-list { background: #16213e; border-left: 3px solid #4ecdc4; padding: 10px 16px; border-radius: 0 6px 6px 0; }
  .action-list li { margin: 6px 0; font-family: monospace; font-size: 12px; color: #a8e6cf; }
  .chart-container { margin: 16px 0; }
  .timestamp { color: #666; font-size: 12px; }
  table { width: 100%; border-collapse: collapse; margin: 12px 0; }
  th { background: #2d2d44; color: #a29bfe; padding: 8px 12px; text-align: left; }
  td { padding: 8px 12px; border-bottom: 1px solid #2d2d44; font-size: 13px; }
  tr:hover td { background: #1e1e3a; }
</style>
</head>
<body>
<h1>{{ title }}</h1>
<p class="timestamp">Generated: {{ generated_at }} | Period: {{ period }}</p>

{% if executive_summary %}
<div class="card">
  <h2>Executive Summary</h2>
  <p>{{ executive_summary }}</p>
</div>
{% endif %}

{% for section in sections %}
<h2>{{ section.title }}</h2>

{% if section.metrics %}
<div class="metric-row">
  {% for m in section.metrics %}
  <div class="metric-box">
    <div class="metric-label">{{ m.label }}</div>
    <div class="metric-value">{{ m.value }}</div>
  </div>
  {% endfor %}
</div>
{% endif %}

{% if section.chart_b64 %}
<div class="chart-container">
  <img src="data:image/png;base64,{{ section.chart_b64 }}" style="width:100%;border-radius:6px;">
</div>
{% endif %}

{% if section.table %}
<table>
  <thead><tr>{% for h in section.table.headers %}<th>{{ h }}</th>{% endfor %}</tr></thead>
  <tbody>
    {% for row in section.table.rows %}
    <tr>{% for cell in row %}<td>{{ cell }}</td>{% endfor %}</tr>
    {% endfor %}
  </tbody>
</table>
{% endif %}

{% if section.text %}
<div class="card"><p>{{ section.text }}</p></div>
{% endif %}

{% endfor %}

{% if incident %}
<h2>Incident Diagnosis</h2>
<div class="card">
  <p><strong>Incident ID:</strong> {{ incident.incident_id }}</p>
  <p><strong>Summary:</strong> {{ incident.summary }}</p>
  <h3>Root Cause Candidates</h3>
  {% for cand in incident.root_cause_candidates %}
  <div class="card">
    <p class="severity-{{ 'critical' if cand.confidence > 0.75 else 'warning' }}">
      <strong>{{ cand.category }}</strong> — {{ cand.hypothesis }}
      (confidence: {{ "%.0f%%"|format(cand.confidence * 100) }})
    </p>
    <ul class="action-list">
      {% for action in cand.recommended_actions %}
      <li>{{ action }}</li>
      {% endfor %}
    </ul>
  </div>
  {% endfor %}
</div>
{% endif %}

</body>
</html>
"""


@dataclass
class MetricBox:
    label: str
    value: str


@dataclass
class TableData:
    headers: List[str]
    rows: List[List[str]]


@dataclass
class ReportSection:
    title: str
    metrics: List[MetricBox] = field(default_factory=list)
    chart_b64: Optional[str] = None
    table: Optional[TableData] = None
    text: Optional[str] = None


@dataclass
class ReportSpec:
    title: str
    period: str
    executive_summary: str = ""
    sections: List[ReportSection] = field(default_factory=list)
    incident: Optional[IncidentReport] = None


class ReportGenerator:
    """
    Builds HTML (and optionally PDF) performance reports.

    Example::

        gen = ReportGenerator()
        spec = gen.build_daily_health_report(series_map)
        html = gen.render_html(spec)
        with open("report.html", "w") as f:
            f.write(html)
    """

    def __init__(self):
        self._analyzer  = StatisticalAnalyzer()
        self._charts    = InfraChartBuilder(theme="dark")
        self._jinja_env = Environment(loader=BaseLoader())

    def build_daily_health_report(
        self,
        series_map: Dict[str, TimeSeries],
        incident: Optional[IncidentReport] = None,
    ) -> ReportSpec:
        """Assemble a full daily health report from available metric series."""
        sections: List[ReportSection] = []

        # ── Infrastructure overview ──────────────────────────────────────
        overview_metrics: List[MetricBox] = []
        if ts := series_map.get("aws_ec2_cpu_utilization_percent"):
            pct = self._analyzer.percentiles(ts, threshold=80.0)
            overview_metrics.append(MetricBox("CPU p99", f"{pct.p99:.1f}%"))
        if ts := series_map.get("node_memory_available_bytes"):
            pct = self._analyzer.percentiles(ts)
            overview_metrics.append(MetricBox("Mem Available (p50)", f"{pct.p50/1e9:.1f} GB"))
        if ts := series_map.get("k8s_node_ready"):
            pct = self._analyzer.percentiles(ts)
            ready_pct = pct.mean * 100
            overview_metrics.append(MetricBox("K8s Nodes Ready", f"{ready_pct:.0f}%"))

        sections.append(ReportSection(
            title="Infrastructure Overview",
            metrics=overview_metrics,
        ))

        # ── Per-metric sections ──────────────────────────────────────────
        key_metrics = [
            "aws_ec2_cpu_utilization_percent",
            "node_memory_available_bytes",
            "node_network_receive_bytes_total",
            "aws_rds_read_latency_seconds",
        ]
        for metric_name in key_metrics:
            ts = series_map.get(metric_name)
            if ts is None or len(ts) < 5:
                continue
            try:
                trend = self._analyzer.trend(ts)
                pct   = self._analyzer.percentiles(ts)
                changes = self._analyzer.change_points(ts)

                # PNG chart
                png_bytes = self._charts.render_png(ts, change_points=changes)
                chart_b64 = base64.b64encode(png_bytes).decode()

                table = TableData(
                    headers=["Metric", "p50", "p95", "p99", "Trend", "Change Points"],
                    rows=[[
                        metric_name,
                        f"{pct.p50:.3f}",
                        f"{pct.p95:.3f}",
                        f"{pct.p99:.3f}",
                        f"{trend.direction} (R²={trend.r_squared:.2f})",
                        str(len(changes)),
                    ]],
                )
                sections.append(ReportSection(
                    title=metric_name.replace("_", " ").title(),
                    chart_b64=chart_b64,
                    table=table,
                ))
            except Exception as exc:
                log.warning("section build failed", metric=metric_name, error=str(exc))

        # ── Change point summary ─────────────────────────────────────────
        all_changes: List[List[str]] = []
        for name, ts in series_map.items():
            if len(ts) < 10:
                continue
            try:
                for cp in self._analyzer.change_points(ts):
                    import datetime
                    ts_str = datetime.datetime.utcfromtimestamp(cp.timestamp).strftime("%Y-%m-%d %H:%M")
                    all_changes.append([name, ts_str, f"{cp.magnitude*100:.0f}%", cp.severity])
            except Exception:
                pass

        if all_changes:
            sections.append(ReportSection(
                title="Detected Change Points",
                table=TableData(
                    headers=["Metric", "Time", "Magnitude", "Severity"],
                    rows=sorted(all_changes, key=lambda r: r[3], reverse=True),
                ),
            ))

        # Executive summary
        n_critical = sum(1 for r in all_changes if r[3] == "critical")
        summary = (
            f"Analysed {len(series_map)} metric series. "
            f"Detected {len(all_changes)} change points ({n_critical} critical). "
            + (f"Incident {incident.incident_id}: {incident.summary}" if incident else
               "No active incidents.")
        )

        return ReportSpec(
            title="Daily Infrastructure Health Report",
            period=f"Last 24h — {time.strftime('%Y-%m-%d %H:%M UTC', time.gmtime())}",
            executive_summary=summary,
            sections=sections,
            incident=incident,
        )

    def render_html(self, spec: ReportSpec) -> str:
        """Render a ReportSpec to an HTML string."""
        tmpl = self._jinja_env.from_string(_REPORT_TEMPLATE)
        return tmpl.render(
            title=spec.title,
            period=spec.period,
            generated_at=time.strftime("%Y-%m-%d %H:%M UTC", time.gmtime()),
            executive_summary=spec.executive_summary,
            sections=spec.sections,
            incident=spec.incident,
        )
