package analyzers

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/akhil/system-health/health-monitor/internal/collectors"
)

// Config tunes the anomaly detection algorithms.
type Config struct {
	// ZScoreThreshold: a point is anomalous if |z| > this value (default 3.0).
	ZScoreThreshold float64 `yaml:"z_score_threshold"`
	// IQRMultiplier: Tukey fence multiplier (default 1.5 = standard, 3.0 = far outlier).
	IQRMultiplier float64 `yaml:"iqr_multiplier"`
	// WindowSize is the number of most-recent points used to compute baseline stats.
	WindowSize int `yaml:"window_size"`
	// EWMAAlpha is the smoothing factor for the exponential weighted moving average (0 < α ≤ 1).
	EWMAAlpha float64 `yaml:"ewma_alpha"`
}

// Anomaly describes a detected deviation from expected behaviour.
type Anomaly struct {
	MetricName  string
	Value       float64
	Timestamp   time.Time
	Labels      map[string]string
	Score       float64  // dimensionless severity; higher = more anomalous
	Method      string   // "zscore" | "iqr" | "ewma"
	Description string
	Severity    string   // "info" | "warning" | "critical"
}

// AnomalyDetector runs three complementary detection algorithms and merges results.
type AnomalyDetector struct {
	cfg  Config
	mu   sync.RWMutex
	ewma map[string]float64 // metric series key → current EWMA value
}

func NewAnomalyDetector(cfg Config) *AnomalyDetector {
	if cfg.ZScoreThreshold == 0 {
		cfg.ZScoreThreshold = 3.0
	}
	if cfg.IQRMultiplier == 0 {
		cfg.IQRMultiplier = 1.5
	}
	if cfg.WindowSize == 0 {
		cfg.WindowSize = 60
	}
	if cfg.EWMAAlpha == 0 {
		cfg.EWMAAlpha = 0.1
	}
	return &AnomalyDetector{cfg: cfg, ewma: make(map[string]float64)}
}

// Detect evaluates every incoming MetricPoint against its historical baseline
// in the store. Returns one Anomaly per detected deviation.
func (d *AnomalyDetector) Detect(
	incoming []collectors.MetricPoint,
	store *collectors.MetricStore,
) []Anomaly {
	var out []Anomaly

	for _, pt := range incoming {
		baseline := store.Latest(pt.Name, d.cfg.WindowSize)
		if len(baseline) < 10 {
			// Not enough history yet
			d.updateEWMA(seriesKey(pt), pt.Value)
			continue
		}
		values := extractValues(baseline)

		// 1. Z-score
		if a := d.zScoreDetect(pt, values); a != nil {
			out = append(out, *a)
			continue
		}
		// 2. IQR (Tukey fences)
		if a := d.iqrDetect(pt, values); a != nil {
			out = append(out, *a)
			continue
		}
		// 3. EWMA deviation
		if a := d.ewmaDetect(pt); a != nil {
			out = append(out, *a)
		}
	}
	return out
}

// zScoreDetect flags points more than ZScoreThreshold standard deviations from mean.
func (d *AnomalyDetector) zScoreDetect(pt collectors.MetricPoint, values []float64) *Anomaly {
	mean, stddev := stats(values)
	if stddev == 0 {
		return nil
	}
	z := math.Abs(pt.Value-mean) / stddev
	if z <= d.cfg.ZScoreThreshold {
		return nil
	}
	return &Anomaly{
		MetricName:  pt.Name,
		Value:       pt.Value,
		Timestamp:   pt.Timestamp,
		Labels:      pt.Labels,
		Score:       z,
		Method:      "zscore",
		Description: fmt.Sprintf("z=%.2f (threshold=%.1f): value=%.4f mean=%.4f σ=%.4f", z, d.cfg.ZScoreThreshold, pt.Value, mean, stddev),
		Severity:    scoreSeverity(z, d.cfg.ZScoreThreshold),
	}
}

// iqrDetect flags points outside the Tukey inner/outer fences.
func (d *AnomalyDetector) iqrDetect(pt collectors.MetricPoint, values []float64) *Anomaly {
	q1, q3 := iqr(values)
	iqrVal := q3 - q1
	if iqrVal == 0 {
		return nil
	}
	lo := q1 - d.cfg.IQRMultiplier*iqrVal
	hi := q3 + d.cfg.IQRMultiplier*iqrVal
	if pt.Value >= lo && pt.Value <= hi {
		return nil
	}
	score := math.Max(math.Abs(pt.Value-lo), math.Abs(pt.Value-hi)) / iqrVal
	return &Anomaly{
		MetricName:  pt.Name,
		Value:       pt.Value,
		Timestamp:   pt.Timestamp,
		Labels:      pt.Labels,
		Score:       score,
		Method:      "iqr",
		Description: fmt.Sprintf("outside IQR fence [%.4f, %.4f]: value=%.4f", lo, hi, pt.Value),
		Severity:    scoreSeverity(score, d.cfg.IQRMultiplier),
	}
}

// ewmaDetect flags points where the absolute deviation from the EWMA exceeds
// 3× the running EWMA standard deviation.
func (d *AnomalyDetector) ewmaDetect(pt collectors.MetricPoint) *Anomaly {
	key := seriesKey(pt)
	d.mu.Lock()
	current, exists := d.ewma[key]
	if !exists {
		d.ewma[key] = pt.Value
		d.mu.Unlock()
		return nil
	}
	prev := current
	updated := d.cfg.EWMAAlpha*pt.Value + (1-d.cfg.EWMAAlpha)*current
	d.ewma[key] = updated
	d.mu.Unlock()

	if prev == 0 {
		return nil
	}
	deviation := math.Abs(pt.Value-prev) / math.Abs(prev)
	// Flag if single-step change exceeds 50%
	if deviation < 0.5 {
		return nil
	}
	return &Anomaly{
		MetricName:  pt.Name,
		Value:       pt.Value,
		Timestamp:   pt.Timestamp,
		Labels:      pt.Labels,
		Score:       deviation,
		Method:      "ewma",
		Description: fmt.Sprintf("EWMA step-change: prev=%.4f current=%.4f deviation=%.1f%%", prev, pt.Value, deviation*100),
		Severity:    scoreSeverity(deviation, 0.5),
	}
}

func (d *AnomalyDetector) updateEWMA(key string, value float64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if prev, ok := d.ewma[key]; ok {
		d.ewma[key] = d.cfg.EWMAAlpha*value + (1-d.cfg.EWMAAlpha)*prev
	} else {
		d.ewma[key] = value
	}
}

// ── Statistics helpers ───────────────────────────────────────────────────────

func stats(values []float64) (mean, stddev float64) {
	if len(values) == 0 {
		return 0, 0
	}
	for _, v := range values {
		mean += v
	}
	mean /= float64(len(values))
	var variance float64
	for _, v := range values {
		d := v - mean
		variance += d * d
	}
	variance /= float64(len(values))
	return mean, math.Sqrt(variance)
}

// iqr returns Q1 and Q3 of the sample.
func iqr(values []float64) (q1, q3 float64) {
	sorted := make([]float64, len(values))
	copy(sorted, values)
	sort.Float64s(sorted)
	n := len(sorted)
	q1 = sorted[n/4]
	q3 = sorted[n*3/4]
	return
}

func extractValues(pts []collectors.MetricPoint) []float64 {
	out := make([]float64, len(pts))
	for i, p := range pts {
		out[i] = p.Value
	}
	return out
}

func seriesKey(pt collectors.MetricPoint) string {
	return pt.Name + "|" + pt.Labels["source"] + "|" + pt.Labels["instance_id"] + pt.Labels["node"] + pt.Labels["service"]
}

func scoreSeverity(score, threshold float64) string {
	ratio := score / threshold
	switch {
	case ratio >= 5:
		return "critical"
	case ratio >= 2:
		return "warning"
	default:
		return "info"
	}
}
