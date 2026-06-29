"""
charts.py
---------
Generates interactive Plotly charts and static Matplotlib figures for
infrastructure performance data. Designed to surface anomalies visually
so on-call engineers can diagnose hardware, network, and service issues
in seconds rather than minutes.
"""

from __future__ import annotations

import io
import math
from typing import List, Optional, Dict

import matplotlib
matplotlib.use("Agg")   # headless
import matplotlib.pyplot as plt
import matplotlib.dates as mdates
import numpy as np
import plotly.graph_objects as go
import plotly.subplots as sp
from plotly.io import to_json

from analyzers.statistical import (
    TimeSeries, ChangePoint, PercentileReport, TrendResult,
)


class InfraChartBuilder:
    """
    Builds charts for infrastructure metrics. All methods return either
    a Plotly JSON string (for embedding in the dashboard) or PNG bytes
    (for PDF reports).

    Example::

        builder = InfraChartBuilder(theme="dark")
        chart_json = builder.time_series_with_anomalies(ts, change_points)
        heatmap_json = builder.resource_heatmap(matrix, hosts, metrics)
    """

    DARK_BG   = "#1a1a2e"
    LIGHT_BG  = "#ffffff"
    ACCENT    = "#e94560"
    GRID      = "#2d2d44"

    def __init__(self, theme: str = "dark"):
        self.theme = theme
        self.bg = self.DARK_BG if theme == "dark" else self.LIGHT_BG
        self.plotly_template = "plotly_dark" if theme == "dark" else "plotly_white"

    # ── Interactive (Plotly) ─────────────────────────────────────────────

    def time_series_with_anomalies(
        self,
        ts: TimeSeries,
        change_points: Optional[List[ChangePoint]] = None,
        trend: Optional[TrendResult] = None,
        threshold: Optional[float] = None,
    ) -> str:
        """
        Full-featured time-series chart: raw data, optional trend line,
        change-point markers, and a threshold band.
        Returns Plotly JSON for embedding in the web dashboard.
        """
        import pandas as pd
        times = pd.to_datetime(ts.timestamps, unit="s", utc=True)

        fig = go.Figure()

        # Raw series
        fig.add_trace(go.Scatter(
            x=times, y=ts.values,
            mode="lines",
            name=ts.name,
            line=dict(color="#4ecdc4", width=1.5),
            hovertemplate="%{y:.3f}<extra></extra>",
        ))

        # Trend line overlay
        if trend and trend.r_squared > 0.1:
            x_norm = np.array(ts.timestamps) - ts.timestamps[0]
            y_trend = trend.slope * x_norm + trend.intercept
            fig.add_trace(go.Scatter(
                x=times, y=y_trend,
                mode="lines",
                name=f"Trend ({trend.direction}, R²={trend.r_squared:.2f})",
                line=dict(color="#f7dc6f", width=1, dash="dash"),
            ))

        # Threshold band
        if threshold is not None:
            fig.add_hline(
                y=threshold,
                line_dash="dot", line_color=self.ACCENT,
                annotation_text=f"Threshold: {threshold}",
                annotation_position="top right",
            )

        # Change-point markers
        if change_points:
            for cp in change_points:
                color = {"critical": "#e74c3c", "warning": "#f39c12", "info": "#3498db"}[cp.severity]
                fig.add_vline(
                    x=pd.Timestamp(cp.timestamp, unit="s", tz="UTC"),
                    line_dash="dash",
                    line_color=color,
                    annotation_text=f"Δ{cp.magnitude*100:.0f}%",
                    annotation_font_color=color,
                )

        fig.update_layout(
            template=self.plotly_template,
            title=dict(text=ts.name, font=dict(size=14)),
            xaxis_title="Time",
            yaxis_title="Value",
            hovermode="x unified",
            legend=dict(orientation="h", y=1.02, x=0),
            margin=dict(l=60, r=20, t=60, b=40),
        )
        return to_json(fig)

    def resource_heatmap(
        self,
        matrix: List[List[float]],
        row_labels: List[str],    # e.g. host names
        col_labels: List[str],    # e.g. metric names
        title: str = "Resource Utilisation Heatmap",
    ) -> str:
        """
        Renders a host × metric heatmap for instant cross-service comparison.
        Highlights saturation zones (> 80%) in red for fast visual triage.
        """
        z = np.array(matrix)
        colorscale = [
            [0.0,  "#2ecc71"],   # green — healthy
            [0.6,  "#f39c12"],   # amber — warning
            [0.8,  "#e74c3c"],   # red   — critical
            [1.0,  "#7b241c"],   # dark red — saturated
        ]
        fig = go.Figure(go.Heatmap(
            z=z,
            x=col_labels,
            y=row_labels,
            colorscale=colorscale,
            zmin=0, zmax=100,
            hovertemplate="Host: %{y}<br>Metric: %{x}<br>Value: %{z:.1f}%<extra></extra>",
            colorbar=dict(title="Utilisation %"),
        ))
        fig.update_layout(
            template=self.plotly_template,
            title=title,
            xaxis=dict(tickangle=-30),
            margin=dict(l=120, r=20, t=60, b=100),
        )
        return to_json(fig)

    def percentile_distribution(self, report: PercentileReport, metric_name: str) -> str:
        """Bar chart of latency/utilisation percentiles with SLO markers."""
        percentiles = ["p50", "p75", "p90", "p95", "p99", "p99.9"]
        values = [report.p50, report.p75, report.p90, report.p95, report.p99, report.p999]
        colors = ["#2ecc71", "#27ae60", "#f39c12", "#e67e22", "#e74c3c", "#7b241c"]

        fig = go.Figure(go.Bar(
            x=percentiles, y=values,
            marker_color=colors,
            text=[f"{v:.3f}" for v in values],
            textposition="outside",
            hovertemplate="%{x}: %{y:.4f}<extra></extra>",
        ))
        fig.update_layout(
            template=self.plotly_template,
            title=f"Percentile Distribution — {metric_name}",
            yaxis_title="Value",
            margin=dict(l=60, r=20, t=60, b=40),
        )
        return to_json(fig)

    def multi_service_comparison(
        self,
        series: List[TimeSeries],
        title: str = "Service Comparison",
    ) -> str:
        """Overlay multiple time-series on one chart for cross-service analysis."""
        import pandas as pd
        palette = ["#4ecdc4", "#f7dc6f", "#e94560", "#a29bfe", "#fd79a8", "#00b894"]

        fig = go.Figure()
        for i, ts in enumerate(series):
            times = pd.to_datetime(ts.timestamps, unit="s", utc=True)
            color = palette[i % len(palette)]
            label = ts.labels.get("service", ts.labels.get("instance_id", ts.name))
            fig.add_trace(go.Scatter(
                x=times, y=ts.values,
                mode="lines",
                name=label,
                line=dict(color=color, width=1.5),
            ))

        fig.update_layout(
            template=self.plotly_template,
            title=title,
            hovermode="x unified",
            legend=dict(orientation="h", y=1.02),
            margin=dict(l=60, r=20, t=80, b=40),
        )
        return to_json(fig)

    # ── Static PNG (Matplotlib, for PDF reports) ─────────────────────────

    def render_png(
        self,
        ts: TimeSeries,
        change_points: Optional[List[ChangePoint]] = None,
        threshold: Optional[float] = None,
        width_in: float = 12,
        height_in: float = 4,
        dpi: int = 150,
    ) -> bytes:
        """
        Renders a time-series as a high-DPI PNG suitable for PDF embedding.
        Returns raw PNG bytes.
        """
        import pandas as pd
        times = pd.to_datetime(ts.timestamps, unit="s", utc=True).to_pydatetime()

        fig, ax = plt.subplots(figsize=(width_in, height_in), dpi=dpi,
                               facecolor="#1a1a2e")
        ax.set_facecolor("#1a1a2e")

        ax.plot(times, ts.values, color="#4ecdc4", linewidth=1.2, label=ts.name)

        if threshold is not None:
            ax.axhline(threshold, color=self.ACCENT, linestyle="--", linewidth=1,
                       label=f"threshold={threshold}")

        if change_points:
            for cp in change_points:
                color = {"critical": "#e74c3c", "warning": "#f39c12", "info": "#3498db"}[cp.severity]
                ax.axvline(pd.Timestamp(cp.timestamp, unit="s", tz="UTC").to_pydatetime(),
                           color=color, linestyle=":", linewidth=0.8)

        ax.xaxis.set_major_formatter(mdates.DateFormatter("%H:%M"))
        ax.xaxis.set_major_locator(mdates.AutoDateLocator())
        ax.tick_params(colors="#cccccc", labelsize=8)
        ax.set_xlabel("Time", color="#cccccc", fontsize=9)
        ax.set_ylabel("Value", color="#cccccc", fontsize=9)
        ax.set_title(ts.name, color="#ffffff", fontsize=10)
        ax.spines[:].set_color("#444466")
        ax.grid(color="#2d2d44", linewidth=0.5, alpha=0.7)
        ax.legend(facecolor="#2d2d44", edgecolor="#444466", labelcolor="#cccccc", fontsize=8)

        plt.tight_layout()
        buf = io.BytesIO()
        fig.savefig(buf, format="png", facecolor=fig.get_facecolor())
        plt.close(fig)
        buf.seek(0)
        return buf.read()
