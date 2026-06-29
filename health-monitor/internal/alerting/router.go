package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/akhil/system-health/health-monitor/internal/analyzers"
	"go.uber.org/zap"
)

// Config for alert routing and notification sinks.
type Config struct {
	// Deduplicate suppresses repeat alerts for the same metric within this window.
	DeduplicateWindow time.Duration `yaml:"deduplicate_window"`
	PagerDutyKey      string        `yaml:"pagerduty_key"`
	SlackWebhook      string        `yaml:"slack_webhook"`
	// MinSeverity: only dispatch alerts at or above this level.
	// "info" | "warning" | "critical" (default "warning")
	MinSeverity string `yaml:"min_severity"`
}

// Router fans out anomalies to configured notification sinks, with deduplication.
type Router struct {
	cfg    Config
	logger *zap.Logger
	client *http.Client
	// dedup tracks the last time each anomaly key was dispatched
	dedup   map[string]time.Time
	dedupMu sync.Mutex
}

func NewRouter(cfg Config, logger *zap.Logger) *Router {
	if cfg.DeduplicateWindow == 0 {
		cfg.DeduplicateWindow = 5 * time.Minute
	}
	if cfg.MinSeverity == "" {
		cfg.MinSeverity = "warning"
	}
	return &Router{
		cfg:    cfg,
		logger: logger,
		client: &http.Client{Timeout: 10 * time.Second},
		dedup:  make(map[string]time.Time),
	}
}

// Dispatch routes anomalies to all configured sinks in parallel.
// It skips anomalies below MinSeverity and suppresses duplicates.
func (r *Router) Dispatch(ctx context.Context, anomalies []analyzers.Anomaly) {
	for _, a := range anomalies {
		if !r.meetsMinSeverity(a.Severity) {
			continue
		}
		key := fmt.Sprintf("%s|%s|%s", a.MetricName, a.Method, a.Severity)
		if r.isDuplicate(key) {
			continue
		}
		r.markDispatched(key)

		go r.dispatchOne(ctx, a)
	}
}

func (r *Router) dispatchOne(ctx context.Context, a analyzers.Anomaly) {
	if r.cfg.SlackWebhook != "" {
		if err := r.sendSlack(ctx, a); err != nil {
			r.logger.Warn("slack dispatch failed", zap.Error(err))
		}
	}
	if r.cfg.PagerDutyKey != "" {
		if err := r.sendPagerDuty(ctx, a); err != nil {
			r.logger.Warn("pagerduty dispatch failed", zap.Error(err))
		}
	}
	r.logger.Warn("anomaly dispatched",
		zap.String("metric", a.MetricName),
		zap.String("severity", a.Severity),
		zap.String("method", a.Method),
		zap.Float64("score", a.Score),
		zap.String("description", a.Description),
	)
}

func (r *Router) sendSlack(ctx context.Context, a analyzers.Anomaly) error {
	color := map[string]string{"info": "#36A64F", "warning": "#FFA500", "critical": "#FF0000"}[a.Severity]
	payload := map[string]interface{}{
		"attachments": []map[string]interface{}{{
			"color": color,
			"title": fmt.Sprintf("[%s] Anomaly: %s", a.Severity, a.MetricName),
			"text":  a.Description,
			"fields": []map[string]string{
				{"title": "Method",   "value": a.Method,   "short": "true"},
				{"title": "Score",    "value": fmt.Sprintf("%.2f", a.Score), "short": "true"},
				{"title": "Value",    "value": fmt.Sprintf("%.4f", a.Value), "short": "true"},
				{"title": "Detected", "value": a.Timestamp.Format(time.RFC3339), "short": "true"},
			},
			"footer": "system-health-monitor",
			"ts":     a.Timestamp.Unix(),
		}},
	}
	return r.post(ctx, r.cfg.SlackWebhook, payload)
}

func (r *Router) sendPagerDuty(ctx context.Context, a analyzers.Anomaly) error {
	sev := map[string]string{"info": "info", "warning": "warning", "critical": "critical"}[a.Severity]
	payload := map[string]interface{}{
		"routing_key":  r.cfg.PagerDutyKey,
		"event_action": "trigger",
		"dedup_key":    fmt.Sprintf("system-health|%s|%s", a.MetricName, a.Method),
		"payload": map[string]interface{}{
			"summary":   fmt.Sprintf("[%s] %s: %s", a.Severity, a.MetricName, a.Description),
			"source":    a.Labels["host"],
			"severity":  sev,
			"timestamp": a.Timestamp.Format(time.RFC3339),
			"custom_details": map[string]interface{}{
				"metric":  a.MetricName,
				"value":   a.Value,
				"score":   a.Score,
				"method":  a.Method,
				"labels":  a.Labels,
			},
		},
	}
	return r.post(ctx, "https://events.pagerduty.com/v2/enqueue", payload)
}

func (r *Router) post(ctx context.Context, url string, payload interface{}) error {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return nil
}

func (r *Router) isDuplicate(key string) bool {
	r.dedupMu.Lock()
	defer r.dedupMu.Unlock()
	last, ok := r.dedup[key]
	return ok && time.Since(last) < r.cfg.DeduplicateWindow
}

func (r *Router) markDispatched(key string) {
	r.dedupMu.Lock()
	r.dedup[key] = time.Now()
	r.dedupMu.Unlock()
}

var severityRank = map[string]int{"info": 0, "warning": 1, "critical": 2}

func (r *Router) meetsMinSeverity(sev string) bool {
	return severityRank[sev] >= severityRank[r.cfg.MinSeverity]
}
