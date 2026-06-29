package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/akhil/system-health/health-monitor/internal/alerting"
	"github.com/akhil/system-health/health-monitor/internal/analyzers"
	"github.com/akhil/system-health/health-monitor/internal/collectors"
	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"
)

type handler struct {
	store    *collectors.MetricStore
	detector *analyzers.AnomalyDetector
	router   *alerting.Router
	logger   *zap.Logger
}

// NewRouter mounts the observability REST API.
//
//	GET /api/v1/metrics              — list all known metric names
//	GET /api/v1/metrics/{name}       — query time-series for a metric
//	GET /api/v1/nodes                — latest node health summary
//	GET /api/v1/anomalies            — run anomaly detection on demand
//	GET /api/v1/summary              — high-level platform health card
func NewRouter(
	store *collectors.MetricStore,
	detector *analyzers.AnomalyDetector,
	router *alerting.Router,
	logger *zap.Logger,
) http.Handler {
	h := &handler{store: store, detector: detector, router: router, logger: logger}

	r := chi.NewRouter()
	r.Get("/metrics", h.listMetrics)
	r.Get("/metrics/{name}", h.queryMetric)
	r.Get("/nodes", h.nodeHealth)
	r.Get("/anomalies", h.detectAnomalies)
	r.Get("/summary", h.summary)
	return r
}

func (h *handler) listMetrics(w http.ResponseWriter, r *http.Request) {
	names := h.store.MetricNames()
	jsonOK(w, map[string]interface{}{"metrics": names, "count": len(names)})
}

func (h *handler) queryMetric(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	q := r.URL.Query()

	n := 100
	if v := q.Get("n"); v != "" {
		n, _ = strconv.Atoi(v)
	}

	var from, to time.Time
	if v := q.Get("from"); v != "" {
		from, _ = time.Parse(time.RFC3339, v)
	}
	if v := q.Get("to"); v != "" {
		to, _ = time.Parse(time.RFC3339, v)
	}

	// Build label filter from remaining query params
	labels := map[string]string{}
	for k, vals := range q {
		if k == "n" || k == "from" || k == "to" {
			continue
		}
		labels[k] = vals[0]
	}

	var pts []collectors.MetricPoint
	if from.IsZero() && to.IsZero() {
		pts = h.store.Latest(name, n)
	} else {
		pts = h.store.Query(name, from, to, labels)
	}

	type point struct {
		Timestamp time.Time         `json:"ts"`
		Value     float64           `json:"value"`
		Labels    map[string]string `json:"labels"`
	}
	out := make([]point, len(pts))
	for i, p := range pts {
		out[i] = point{Timestamp: p.Timestamp, Value: p.Value, Labels: p.Labels}
	}
	jsonOK(w, map[string]interface{}{"metric": name, "points": out, "count": len(out)})
}

func (h *handler) nodeHealth(w http.ResponseWriter, r *http.Request) {
	nodeMetrics := []string{
		"k8s_node_ready", "k8s_node_memory_pressure",
		"k8s_node_disk_pressure", "node_load1", "node_load15",
		"node_memory_available_bytes",
	}
	result := make(map[string]interface{})
	for _, m := range nodeMetrics {
		latest := h.store.Latest(m, 1)
		if len(latest) > 0 {
			result[m] = latest[0].Value
		}
	}
	jsonOK(w, result)
}

func (h *handler) detectAnomalies(w http.ResponseWriter, r *http.Request) {
	// Pull the most recent point for each metric and run detection
	names := h.store.MetricNames()
	var incoming []collectors.MetricPoint
	for _, name := range names {
		pts := h.store.Latest(name, 1)
		if len(pts) > 0 {
			incoming = append(incoming, pts[0])
		}
	}
	anomalies := h.detector.Detect(incoming, h.store)

	type aOut struct {
		Metric      string            `json:"metric"`
		Value       float64           `json:"value"`
		Score       float64           `json:"score"`
		Method      string            `json:"method"`
		Severity    string            `json:"severity"`
		Description string            `json:"description"`
		Labels      map[string]string `json:"labels"`
		Timestamp   time.Time         `json:"ts"`
	}
	out := make([]aOut, len(anomalies))
	for i, a := range anomalies {
		out[i] = aOut{
			Metric: a.MetricName, Value: a.Value, Score: a.Score,
			Method: a.Method, Severity: a.Severity,
			Description: a.Description, Labels: a.Labels,
			Timestamp: a.Timestamp,
		}
	}
	jsonOK(w, map[string]interface{}{"anomalies": out, "count": len(out)})
}

func (h *handler) summary(w http.ResponseWriter, r *http.Request) {
	jsonOK(w, map[string]interface{}{
		"store_size":   h.store.Size(),
		"metric_count": len(h.store.MetricNames()),
		"timestamp":    time.Now().UTC(),
	})
}

func jsonOK(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(v)
}
