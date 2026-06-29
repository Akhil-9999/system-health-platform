package collectors

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
)

// NodeCollector gathers local host-level metrics: CPU, memory, disk I/O,
// and network I/O from /proc on Linux and runtime stats on other platforms.
// This mirrors the hardware-level observability described in the resume context.
type NodeCollector struct {
	logger   *zap.Logger
	hostname string
}

func NewNodeCollector(logger *zap.Logger) *NodeCollector {
	host, _ := os.Hostname()
	return &NodeCollector{logger: logger, hostname: host}
}

func (n *NodeCollector) Collect(ctx context.Context) ([]MetricPoint, error) {
	now := time.Now()
	labels := map[string]string{"host": n.hostname, "source": "node"}

	var pts []MetricPoint

	if runtime.GOOS == "linux" {
		pts = append(pts, n.collectLinux(now, labels)...)
	}

	// Cross-platform: Go runtime metrics
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	pts = append(pts,
		MetricPoint{Name: "node_go_heap_alloc_bytes",    Value: float64(mem.HeapAlloc),    Timestamp: now, Labels: labels, Source: "node"},
		MetricPoint{Name: "node_go_heap_sys_bytes",      Value: float64(mem.HeapSys),      Timestamp: now, Labels: labels, Source: "node"},
		MetricPoint{Name: "node_go_goroutines",          Value: float64(runtime.NumGoroutine()), Timestamp: now, Labels: labels, Source: "node"},
		MetricPoint{Name: "node_go_gc_pause_ns_total",   Value: float64(mem.PauseTotalNs), Timestamp: now, Labels: labels, Source: "node"},
		MetricPoint{Name: "node_go_gc_cycles_total",     Value: float64(mem.NumGC),        Timestamp: now, Labels: labels, Source: "node"},
	)

	return pts, nil
}

func (n *NodeCollector) collectLinux(now time.Time, labels map[string]string) []MetricPoint {
	var pts []MetricPoint

	if cpuPts, err := n.parseCPUStat(now, labels); err == nil {
		pts = append(pts, cpuPts...)
	}
	if memPts, err := n.parseMemInfo(now, labels); err == nil {
		pts = append(pts, memPts...)
	}
	if netPts, err := n.parseNetDev(now, labels); err == nil {
		pts = append(pts, netPts...)
	}
	if diskPts, err := n.parseDiskStats(now, labels); err == nil {
		pts = append(pts, diskPts...)
	}
	if loadPts, err := n.parseLoadAvg(now, labels); err == nil {
		pts = append(pts, loadPts...)
	}

	return pts
}

// parseCPUStat reads /proc/stat and returns total CPU time counters.
func (n *NodeCollector) parseCPUStat(now time.Time, labels map[string]string) ([]MetricPoint, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 8 {
			break
		}
		parse := func(i int) float64 {
			v, _ := strconv.ParseFloat(fields[i], 64)
			return v
		}
		// Fields: user, nice, system, idle, iowait, irq, softirq, steal
		total := parse(1) + parse(2) + parse(3) + parse(4) + parse(5) + parse(6) + parse(7) + parse(8)
		idle := parse(4) + parse(5)

		cpuLabels := copyLabels(labels)
		return []MetricPoint{
			{Name: "node_cpu_total_jiffies",  Value: total, Timestamp: now, Labels: cpuLabels, Source: "node"},
			{Name: "node_cpu_idle_jiffies",   Value: idle,  Timestamp: now, Labels: cpuLabels, Source: "node"},
			{Name: "node_cpu_user_jiffies",   Value: parse(1), Timestamp: now, Labels: cpuLabels, Source: "node"},
			{Name: "node_cpu_system_jiffies", Value: parse(3), Timestamp: now, Labels: cpuLabels, Source: "node"},
			{Name: "node_cpu_iowait_jiffies", Value: parse(5), Timestamp: now, Labels: cpuLabels, Source: "node"},
		}, nil
	}
	return nil, fmt.Errorf("cpu stat not found")
}

// parseMemInfo reads /proc/meminfo and returns memory metrics in bytes.
func (n *NodeCollector) parseMemInfo(now time.Time, labels map[string]string) ([]MetricPoint, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fields := map[string]float64{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		parts := strings.Fields(scanner.Text())
		if len(parts) >= 2 {
			v, _ := strconv.ParseFloat(parts[1], 64)
			fields[strings.TrimSuffix(parts[0], ":")] = v * 1024 // kB → bytes
		}
	}

	memLabels := copyLabels(labels)
	return []MetricPoint{
		{Name: "node_memory_total_bytes",     Value: fields["MemTotal"],     Timestamp: now, Labels: memLabels, Source: "node"},
		{Name: "node_memory_free_bytes",      Value: fields["MemFree"],      Timestamp: now, Labels: memLabels, Source: "node"},
		{Name: "node_memory_available_bytes", Value: fields["MemAvailable"], Timestamp: now, Labels: memLabels, Source: "node"},
		{Name: "node_memory_buffers_bytes",   Value: fields["Buffers"],      Timestamp: now, Labels: memLabels, Source: "node"},
		{Name: "node_memory_cached_bytes",    Value: fields["Cached"],       Timestamp: now, Labels: memLabels, Source: "node"},
		{Name: "node_swap_total_bytes",       Value: fields["SwapTotal"],    Timestamp: now, Labels: memLabels, Source: "node"},
		{Name: "node_swap_free_bytes",        Value: fields["SwapFree"],     Timestamp: now, Labels: memLabels, Source: "node"},
	}, nil
}

// parseNetDev reads /proc/net/dev and returns per-interface byte/packet counters.
func (n *NodeCollector) parseNetDev(now time.Time, labels map[string]string) ([]MetricPoint, error) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var pts []MetricPoint
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(line, ":") {
			continue
		}
		parts := strings.Fields(strings.Replace(line, ":", " ", 1))
		if len(parts) < 17 || parts[0] == "lo" {
			continue
		}
		iface := parts[0]
		parse := func(i int) float64 { v, _ := strconv.ParseFloat(parts[i], 64); return v }

		ifLabels := copyLabels(labels)
		ifLabels["interface"] = iface
		pts = append(pts,
			MetricPoint{Name: "node_network_receive_bytes_total",    Value: parse(1),  Timestamp: now, Labels: ifLabels, Source: "node"},
			MetricPoint{Name: "node_network_transmit_bytes_total",   Value: parse(9),  Timestamp: now, Labels: ifLabels, Source: "node"},
			MetricPoint{Name: "node_network_receive_packets_total",  Value: parse(2),  Timestamp: now, Labels: ifLabels, Source: "node"},
			MetricPoint{Name: "node_network_transmit_packets_total", Value: parse(10), Timestamp: now, Labels: ifLabels, Source: "node"},
			MetricPoint{Name: "node_network_receive_errors_total",   Value: parse(3),  Timestamp: now, Labels: ifLabels, Source: "node"},
			MetricPoint{Name: "node_network_transmit_errors_total",  Value: parse(11), Timestamp: now, Labels: ifLabels, Source: "node"},
		)
	}
	return pts, nil
}

// parseDiskStats reads /proc/diskstats for block device I/O counters.
func (n *NodeCollector) parseDiskStats(now time.Time, labels map[string]string) ([]MetricPoint, error) {
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var pts []MetricPoint
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		parts := strings.Fields(scanner.Text())
		if len(parts) < 14 {
			continue
		}
		dev := parts[2]
		// Skip partition devices (sda1, nvme0n1p1, etc.) — keep base devices only
		if strings.ContainsAny(dev[len(dev)-1:], "0123456789") && len(dev) > 3 {
			continue
		}
		parse := func(i int) float64 { v, _ := strconv.ParseFloat(parts[i], 64); return v }

		dLabels := copyLabels(labels)
		dLabels["device"] = dev
		pts = append(pts,
			MetricPoint{Name: "node_disk_reads_completed_total",  Value: parse(3),  Timestamp: now, Labels: dLabels, Source: "node"},
			MetricPoint{Name: "node_disk_writes_completed_total", Value: parse(7),  Timestamp: now, Labels: dLabels, Source: "node"},
			MetricPoint{Name: "node_disk_read_bytes_total",       Value: parse(5) * 512,  Timestamp: now, Labels: dLabels, Source: "node"},
			MetricPoint{Name: "node_disk_written_bytes_total",    Value: parse(9) * 512,  Timestamp: now, Labels: dLabels, Source: "node"},
			MetricPoint{Name: "node_disk_io_time_seconds_total",  Value: parse(12) / 1000, Timestamp: now, Labels: dLabels, Source: "node"},
		)
	}
	return pts, nil
}

// parseLoadAvg reads /proc/loadavg for system load averages.
func (n *NodeCollector) parseLoadAvg(now time.Time, labels map[string]string) ([]MetricPoint, error) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil, err
	}
	parts := strings.Fields(string(data))
	if len(parts) < 3 {
		return nil, fmt.Errorf("unexpected loadavg format")
	}
	parse := func(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }

	loadLabels := copyLabels(labels)
	return []MetricPoint{
		{Name: "node_load1",  Value: parse(parts[0]), Timestamp: now, Labels: loadLabels, Source: "node"},
		{Name: "node_load5",  Value: parse(parts[1]), Timestamp: now, Labels: loadLabels, Source: "node"},
		{Name: "node_load15", Value: parse(parts[2]), Timestamp: now, Labels: loadLabels, Source: "node"},
	}, nil
}

func copyLabels(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
