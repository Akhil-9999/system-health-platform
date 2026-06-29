"""
api/main.py
-----------
FastAPI service exposing the full performance analysis stack.

Endpoints:
  POST /analyze/trend          — linear trend for a metric series
  POST /analyze/percentiles    — full percentile distribution
  POST /analyze/change-points  — CUSUM change-point detection
  POST /analyze/correlate      — cross-correlation between two series
  POST /analyze/seasonality    — trend/seasonal/residual decomposition
  POST /debug/incident         — automated root-cause diagnosis
  POST /report/html            — generate full HTML health report
  GET  /health                 — liveness probe
"""

import time
from contextlib import asynccontextmanager
from typing import Dict, List, Optional

import structlog
import uvicorn
from fastapi import FastAPI, HTTPException, Response
from pydantic import BaseModel, Field

from analyzers.statistical import StatisticalAnalyzer, TimeSeries
from debugger.debugger import AutoDebugger
from reporters.report_generator import ReportGenerator
from visualizers.charts import InfraChartBuilder

log = structlog.get_logger(__name__)

# ── Global singletons ────────────────────────────────────────────────────────
analyzer  = StatisticalAnalyzer()
debugger  = AutoDebugger()
reporter  = ReportGenerator()
chart_builder = InfraChartBuilder(theme="dark")


@asynccontextmanager
async def lifespan(app: FastAPI):
    log.info("perf-analyzer starting")
    yield
    log.info("perf-analyzer shutting down")


app = FastAPI(
    title="System Performance Analyzer",
    version="1.0.0",
    description="Statistical analysis, anomaly detection, and automated debugging for distributed infrastructure.",
    lifespan=lifespan,
)


# ── Request / Response models ────────────────────────────────────────────────

class TimeSeriesInput(BaseModel):
    name: str
    timestamps: List[float] = Field(..., description="Unix epoch seconds")
    values: List[float]
    labels: Dict[str, str] = {}


class CorrelateRequest(BaseModel):
    series_a: TimeSeriesInput
    series_b: TimeSeriesInput
    max_lag_seconds: float = 300.0


class DebugRequest(BaseModel):
    series: Dict[str, TimeSeriesInput]
    incident_id: str = ""


class ReportRequest(BaseModel):
    series: Dict[str, TimeSeriesInput]
    incident_id: Optional[str] = None


def _to_ts(inp: TimeSeriesInput) -> TimeSeries:
    return TimeSeries(
        name=inp.name,
        timestamps=inp.timestamps,
        values=inp.values,
        labels=inp.labels,
    )


# ── Routes ───────────────────────────────────────────────────────────────────

@app.get("/health")
async def health():
    return {"status": "ok", "timestamp": time.time()}


@app.post("/analyze/trend")
async def trend(ts_input: TimeSeriesInput):
    ts = _to_ts(ts_input)
    try:
        result = analyzer.trend(ts)
        return {
            "slope":     result.slope,
            "intercept": result.intercept,
            "r_squared": result.r_squared,
            "p_value":   result.p_value,
            "direction": result.direction,
            "confidence": result.confidence,
        }
    except ValueError as e:
        raise HTTPException(status_code=422, detail=str(e))


@app.post("/analyze/percentiles")
async def percentiles(ts_input: TimeSeriesInput, threshold: Optional[float] = None):
    ts = _to_ts(ts_input)
    try:
        r = analyzer.percentiles(ts, threshold=threshold)
        return {
            "p50": r.p50, "p75": r.p75, "p90": r.p90,
            "p95": r.p95, "p99": r.p99, "p999": r.p999,
            "mean": r.mean, "stddev": r.stddev,
            "min": r.min, "max": r.max,
            "sample_count": r.sample_count,
            "above_threshold_pct": r.above_threshold_pct,
        }
    except ValueError as e:
        raise HTTPException(status_code=422, detail=str(e))


@app.post("/analyze/change-points")
async def change_points(ts_input: TimeSeriesInput, min_magnitude: float = 0.10):
    ts = _to_ts(ts_input)
    results = analyzer.change_points(ts, min_magnitude=min_magnitude)
    return {
        "change_points": [
            {
                "timestamp": cp.timestamp,
                "index": cp.index,
                "before_mean": cp.before_mean,
                "after_mean": cp.after_mean,
                "magnitude": cp.magnitude,
                "severity": cp.severity,
            }
            for cp in results
        ],
        "count": len(results),
    }


@app.post("/analyze/correlate")
async def correlate(req: CorrelateRequest):
    ts_a = _to_ts(req.series_a)
    ts_b = _to_ts(req.series_b)
    try:
        r = analyzer.correlate(ts_a, ts_b, max_lag_seconds=req.max_lag_seconds)
        return {
            "metric_a": r.metric_a,
            "metric_b": r.metric_b,
            "pearson_r": r.pearson_r,
            "spearman_r": r.spearman_r,
            "p_value": r.p_value,
            "lag_seconds": r.lag_seconds,
            "is_significant": r.is_significant,
        }
    except ValueError as e:
        raise HTTPException(status_code=422, detail=str(e))


@app.post("/analyze/seasonality")
async def seasonality(ts_input: TimeSeriesInput, period_seconds: float = 86400):
    ts = _to_ts(ts_input)
    result = analyzer.seasonality(ts, period_seconds=period_seconds)
    return result


@app.post("/debug/incident")
async def debug_incident(req: DebugRequest):
    series = {name: _to_ts(ts) for name, ts in req.series.items()}
    report = debugger.diagnose(series, incident_id=req.incident_id)
    return {
        "incident_id": report.incident_id,
        "summary": report.summary,
        "duration_seconds": report.duration_seconds,
        "affected_metrics": report.affected_metrics,
        "root_cause_candidates": [
            {
                "category": c.category,
                "hypothesis": c.hypothesis,
                "confidence": c.confidence,
                "evidence": [{"description": e.description, "confidence": e.confidence,
                               "metric": e.metric, "value": e.value} for e in c.evidence],
                "recommended_actions": c.recommended_actions,
            }
            for c in report.root_cause_candidates
        ],
        "timeline": report.timeline,
    }


@app.post("/report/html", response_class=Response)
async def generate_html_report(req: ReportRequest):
    series = {name: _to_ts(ts) for name, ts in req.series.items()}
    incident = None
    if req.incident_id:
        incident_report = debugger.diagnose(series, incident_id=req.incident_id)
        incident = incident_report

    spec = reporter.build_daily_health_report(series, incident=incident)
    html = reporter.render_html(spec)
    return Response(content=html, media_type="text/html")


@app.post("/charts/time-series")
async def chart_time_series(ts_input: TimeSeriesInput, threshold: Optional[float] = None):
    ts = _to_ts(ts_input)
    changes = analyzer.change_points(ts)
    trend   = analyzer.trend(ts) if len(ts) >= 3 else None
    chart_json = chart_builder.time_series_with_anomalies(ts, changes, trend, threshold)
    return {"chart": chart_json}


if __name__ == "__main__":
    uvicorn.run("api.main:app", host="0.0.0.0", port=8091, reload=False)
