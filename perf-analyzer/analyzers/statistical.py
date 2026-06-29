"""
statistical.py
--------------
Statistical performance analysis for distributed infrastructure metrics.
Provides: trend detection, seasonality decomposition, percentile analysis,
change-point detection, and correlation analysis across services.

Applies the "data visualization and debugging practices to proactively
surface anomalies" described in the resume context.
"""

from __future__ import annotations

import math
from dataclasses import dataclass, field
from typing import List, Optional, Tuple, Dict
import numpy as np
import pandas as pd
from scipy import stats, signal


# ── Data types ────────────────────────────────────────────────────────────────

@dataclass
class TimeSeries:
    """A named sequence of (timestamp, value) observations."""
    name: str
    timestamps: List[float]      # Unix epoch seconds
    values: List[float]
    labels: Dict[str, str] = field(default_factory=dict)

    def to_series(self) -> pd.Series:
        idx = pd.to_datetime(self.timestamps, unit='s', utc=True)
        return pd.Series(self.values, index=idx, name=self.name)

    def __len__(self) -> int:
        return len(self.values)


@dataclass
class TrendResult:
    slope: float           # units per second
    intercept: float
    r_squared: float
    p_value: float
    direction: str         # "increasing" | "decreasing" | "stable"
    confidence: str        # "high" | "medium" | "low"


@dataclass
class PercentileReport:
    p50: float
    p75: float
    p90: float
    p95: float
    p99: float
    p999: float
    mean: float
    stddev: float
    min: float
    max: float
    sample_count: int
    # Time spent above critical threshold (if provided)
    above_threshold_pct: Optional[float] = None


@dataclass
class ChangePoint:
    timestamp: float
    index: int
    before_mean: float
    after_mean: float
    magnitude: float       # abs(after - before) / before, as fraction
    severity: str


@dataclass
class CorrelationResult:
    metric_a: str
    metric_b: str
    pearson_r: float
    spearman_r: float
    p_value: float
    lag_seconds: float     # time offset of max cross-correlation
    is_significant: bool


# ── Core analyzer ─────────────────────────────────────────────────────────────

class StatisticalAnalyzer:
    """
    Runs statistical analysis passes over infrastructure time-series data.

    Designed for large-scale distributed cloud systems where a single analysis
    run may cover thousands of metric series from hundreds of hosts.

    Example::

        analyzer = StatisticalAnalyzer()

        ts = TimeSeries(
            name="aws_ec2_cpu_utilization_percent",
            timestamps=[...], values=[...],
            labels={"instance_id": "i-abc123"},
        )

        trend     = analyzer.trend(ts)
        pct       = analyzer.percentiles(ts, threshold=80.0)
        changes   = analyzer.change_points(ts)
    """

    def trend(self, ts: TimeSeries, min_r2: float = 0.1) -> TrendResult:
        """
        Fit a linear trend to the time series using ordinary least squares.
        Returns slope (units/s), R², p-value, and a qualitative direction.
        """
        if len(ts) < 3:
            raise ValueError(f"Need ≥ 3 points for trend analysis, got {len(ts)}")

        x = np.array(ts.timestamps, dtype=float)
        y = np.array(ts.values, dtype=float)

        # Normalise x to avoid floating-point precision issues
        x_norm = x - x[0]
        slope, intercept, r, p_value, _ = stats.linregress(x_norm, y)
        r_squared = r ** 2

        direction = "stable"
        if r_squared >= min_r2:
            direction = "increasing" if slope > 0 else "decreasing"

        confidence = "high" if r_squared > 0.7 else ("medium" if r_squared > 0.3 else "low")

        return TrendResult(
            slope=slope, intercept=intercept, r_squared=r_squared,
            p_value=p_value, direction=direction, confidence=confidence,
        )

    def percentiles(self, ts: TimeSeries, threshold: Optional[float] = None) -> PercentileReport:
        """
        Compute full percentile distribution. Optionally report the fraction
        of observations that exceeded a given threshold.
        """
        values = np.array(ts.values, dtype=float)
        if len(values) == 0:
            raise ValueError("Empty time series")

        above_pct = None
        if threshold is not None:
            above_pct = float(np.mean(values > threshold) * 100)

        return PercentileReport(
            p50=float(np.percentile(values, 50)),
            p75=float(np.percentile(values, 75)),
            p90=float(np.percentile(values, 90)),
            p95=float(np.percentile(values, 95)),
            p99=float(np.percentile(values, 99)),
            p999=float(np.percentile(values, 99.9)),
            mean=float(np.mean(values)),
            stddev=float(np.std(values, ddof=1)) if len(values) > 1 else 0.0,
            min=float(np.min(values)),
            max=float(np.max(values)),
            sample_count=len(values),
            above_threshold_pct=above_pct,
        )

    def change_points(self, ts: TimeSeries, min_magnitude: float = 0.10) -> List[ChangePoint]:
        """
        Detect abrupt changes in mean using CUSUM (cumulative sum control chart).
        Returns change points where the mean shifts by ≥ min_magnitude (10% default).

        CUSUM is particularly effective at detecting small, sustained shifts —
        more sensitive than simple threshold crossings for slow degradations.
        """
        values = np.array(ts.values, dtype=float)
        n = len(values)
        if n < 10:
            return []

        mean = np.mean(values)
        std = np.std(values, ddof=1) or 1.0
        k = 0.5   # allowable slack (half sigma)
        h = 5.0   # decision threshold (5 sigma)

        cusum_pos = np.zeros(n)
        cusum_neg = np.zeros(n)
        for i in range(1, n):
            cusum_pos[i] = max(0, cusum_pos[i-1] + (values[i] - mean) / std - k)
            cusum_neg[i] = max(0, cusum_neg[i-1] - (values[i] - mean) / std - k)

        change_indices = set()
        for i in range(n):
            if cusum_pos[i] > h or cusum_neg[i] > h:
                change_indices.add(i)

        # Cluster nearby indices and pick the first of each cluster
        clusters: List[List[int]] = []
        for idx in sorted(change_indices):
            if clusters and idx - clusters[-1][-1] <= 3:
                clusters[-1].append(idx)
            else:
                clusters.append([idx])

        results = []
        for cluster in clusters:
            idx = cluster[0]
            half = max(1, (cluster[-1] - cluster[0]) // 2)
            before = float(np.mean(values[max(0, idx - half):idx])) if idx > 0 else mean
            after  = float(np.mean(values[idx:min(n, idx + half + 1)]))

            if before == 0:
                continue
            magnitude = abs(after - before) / abs(before)
            if magnitude < min_magnitude:
                continue

            sev = "critical" if magnitude > 0.5 else ("warning" if magnitude > 0.25 else "info")
            results.append(ChangePoint(
                timestamp=ts.timestamps[idx],
                index=idx,
                before_mean=before,
                after_mean=after,
                magnitude=magnitude,
                severity=sev,
            ))

        return results

    def correlate(
        self,
        ts_a: TimeSeries,
        ts_b: TimeSeries,
        max_lag_seconds: float = 300,
    ) -> CorrelationResult:
        """
        Compute Pearson + Spearman correlations and the lag of maximum
        cross-correlation between two time series.

        Useful for finding causal relationships, e.g. "does CPU spike 30s
        before database latency rises?" — common in distributed system debugging.
        """
        # Align on a common time grid (1-second resolution)
        a = ts_a.to_series().resample("1s").mean().interpolate()
        b = ts_b.to_series().resample("1s").mean().interpolate()
        aligned = pd.concat([a, b], axis=1, join="inner").dropna()

        if len(aligned) < 10:
            raise ValueError("Not enough overlapping data for correlation")

        va = aligned.iloc[:, 0].values
        vb = aligned.iloc[:, 1].values

        pearson_r, p_value = stats.pearsonr(va, vb)
        spearman_r, _      = stats.spearmanr(va, vb)

        # Cross-correlation to find lag
        max_lag = min(int(max_lag_seconds), len(va) // 4)
        xcorr = signal.correlate(va - va.mean(), vb - vb.mean(), mode="full")
        lags  = signal.correlation_lags(len(va), len(vb), mode="full")
        best_lag_idx = np.argmax(np.abs(xcorr))
        lag_seconds = float(lags[best_lag_idx])

        return CorrelationResult(
            metric_a=ts_a.name,
            metric_b=ts_b.name,
            pearson_r=float(pearson_r),
            spearman_r=float(spearman_r),
            p_value=float(p_value),
            lag_seconds=lag_seconds,
            is_significant=p_value < 0.05 and abs(pearson_r) > 0.5,
        )

    def seasonality(self, ts: TimeSeries, period_seconds: float = 86400) -> Dict:
        """
        Decompose a time series into trend, seasonal, and residual components
        using STL-style additive decomposition via pandas resample + rolling.
        Returns a dict suitable for JSON serialisation or further plotting.
        """
        s = ts.to_series().resample("1min").mean().interpolate()
        period_samples = max(2, int(period_seconds / 60))

        trend_component   = s.rolling(window=period_samples, center=True, min_periods=1).mean()
        detrended         = s - trend_component
        seasonal_component = detrended.groupby(detrended.index.hour).transform("mean")
        residual          = s - trend_component - seasonal_component

        return {
            "timestamps": [t.isoformat() for t in s.index],
            "original":   s.tolist(),
            "trend":      trend_component.tolist(),
            "seasonal":   seasonal_component.tolist(),
            "residual":   residual.tolist(),
            "period_hours": period_seconds / 3600,
        }
