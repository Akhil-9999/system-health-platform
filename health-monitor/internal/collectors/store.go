package collectors

import (
	"sync"
	"time"
)

// MetricPoint is a single observed measurement from any infrastructure source.
type MetricPoint struct {
	// Name follows Prometheus naming conventions: namespace_subsystem_name_unit
	Name      string
	Value     float64
	Timestamp time.Time
	Labels    map[string]string // source, region, instance_id, service, etc.
	Source    string            // "aws" | "kubernetes" | "node"
}

// MetricStore is a thread-safe, time-bounded ring buffer for MetricPoints.
// Points older than the configured window are evicted on each Append call.
type MetricStore struct {
	mu     sync.RWMutex
	points []MetricPoint
	window time.Duration
}

func NewMetricStore(window time.Duration) *MetricStore {
	return &MetricStore{
		points: make([]MetricPoint, 0, 100_000),
		window: window,
	}
}

// Append adds new points and evicts points outside the retention window.
func (s *MetricStore) Append(pts []MetricPoint) {
	if len(pts) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	cutoff := time.Now().Add(-s.window)
	// Evict from front (points are roughly time-ordered)
	i := 0
	for i < len(s.points) && s.points[i].Timestamp.Before(cutoff) {
		i++
	}
	s.points = append(s.points[i:], pts...)
}

// Query returns all points matching the given metric name within [from, to].
// Pass zero values for from/to to skip time filtering.
func (s *MetricStore) Query(name string, from, to time.Time, labels map[string]string) []MetricPoint {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []MetricPoint
	for _, p := range s.points {
		if p.Name != name {
			continue
		}
		if !from.IsZero() && p.Timestamp.Before(from) {
			continue
		}
		if !to.IsZero() && p.Timestamp.After(to) {
			continue
		}
		if !matchLabels(p.Labels, labels) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// Latest returns the most recent N points for a given metric name.
func (s *MetricStore) Latest(name string, n int) []MetricPoint {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []MetricPoint
	for i := len(s.points) - 1; i >= 0 && len(out) < n; i-- {
		if s.points[i].Name == name {
			out = append([]MetricPoint{s.points[i]}, out...)
		}
	}
	return out
}

// MetricNames returns all distinct metric names currently in the store.
func (s *MetricStore) MetricNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	seen := make(map[string]bool)
	for _, p := range s.points {
		seen[p.Name] = true
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	return names
}

// Size returns the number of points currently in the store.
func (s *MetricStore) Size() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.points)
}

func matchLabels(point, filter map[string]string) bool {
	for k, v := range filter {
		if point[k] != v {
			return false
		}
	}
	return true
}
