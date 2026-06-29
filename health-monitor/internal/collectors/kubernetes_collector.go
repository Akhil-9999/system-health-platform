package collectors

import (
	"context"
	"fmt"
	"time"

	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// K8sConfig controls Kubernetes collection behaviour.
type K8sConfig struct {
	// KubeconfigPath is optional; if empty, in-cluster config is used.
	KubeconfigPath string `yaml:"kubeconfig_path"`
	// Namespaces to monitor; empty means all namespaces.
	Namespaces []string `yaml:"namespaces"`
	// CollectPodMetrics enables per-pod resource request/limit collection.
	CollectPodMetrics bool `yaml:"collect_pod_metrics"`
	// CollectNodeMetrics enables per-node condition/capacity collection.
	CollectNodeMetrics bool `yaml:"collect_node_metrics"`
}

// KubernetesCollector scrapes the Kubernetes API for node and pod health.
// It does NOT require the metrics-server; it reads resource requests/limits
// and node conditions from the core API, which is always available.
type KubernetesCollector struct {
	cfg    K8sConfig
	client *kubernetes.Clientset
	logger *zap.Logger
}

func NewKubernetesCollector(cfg K8sConfig, logger *zap.Logger) (*KubernetesCollector, error) {
	var restCfg *rest.Config
	var err error

	if cfg.KubeconfigPath != "" {
		restCfg, err = clientcmd.BuildConfigFromFlags("", cfg.KubeconfigPath)
	} else {
		restCfg, err = rest.InClusterConfig()
	}
	if err != nil {
		return nil, fmt.Errorf("k8s config: %w", err)
	}

	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("k8s client: %w", err)
	}

	return &KubernetesCollector{cfg: cfg, client: client, logger: logger}, nil
}

// Collect gathers node conditions, pod phase counts, and resource saturation.
func (k *KubernetesCollector) Collect(ctx context.Context) ([]MetricPoint, error) {
	var pts []MetricPoint

	if k.cfg.CollectNodeMetrics {
		nodePts, err := k.collectNodes(ctx)
		if err != nil {
			k.logger.Warn("k8s node collection error", zap.Error(err))
		}
		pts = append(pts, nodePts...)
	}

	namespaces := k.cfg.Namespaces
	if len(namespaces) == 0 {
		namespaces = []string{""} // empty string = all namespaces
	}

	if k.cfg.CollectPodMetrics {
		for _, ns := range namespaces {
			podPts, err := k.collectPods(ctx, ns)
			if err != nil {
				k.logger.Warn("k8s pod collection error", zap.String("namespace", ns), zap.Error(err))
				continue
			}
			pts = append(pts, podPts...)
		}
	}

	return pts, nil
}

func (k *KubernetesCollector) collectNodes(ctx context.Context) ([]MetricPoint, error) {
	nodes, err := k.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	var pts []MetricPoint
	now := time.Now()

	for _, node := range nodes.Items {
		labels := map[string]string{
			"node":   node.Name,
			"source": "kubernetes",
		}
		if region, ok := node.Labels["topology.kubernetes.io/region"]; ok {
			labels["region"] = region
		}
		if zone, ok := node.Labels["topology.kubernetes.io/zone"]; ok {
			labels["zone"] = zone
		}

		// Node conditions → binary metrics (1 = True, 0 = False)
		conditionMap := map[corev1.NodeConditionType]string{
			corev1.NodeReady:            "k8s_node_ready",
			corev1.NodeMemoryPressure:   "k8s_node_memory_pressure",
			corev1.NodeDiskPressure:     "k8s_node_disk_pressure",
			corev1.NodePIDPressure:      "k8s_node_pid_pressure",
			corev1.NodeNetworkUnavailable: "k8s_node_network_unavailable",
		}
		for _, cond := range node.Status.Conditions {
			metricName, ok := conditionMap[cond.Type]
			if !ok {
				continue
			}
			val := 0.0
			if cond.Status == corev1.ConditionTrue {
				val = 1.0
			}
			pts = append(pts, MetricPoint{
				Name: metricName, Value: val, Timestamp: now,
				Labels: labels, Source: "kubernetes",
			})
		}

		// Resource capacity
		if cpu := node.Status.Capacity.Cpu(); cpu != nil {
			pts = append(pts, MetricPoint{
				Name: "k8s_node_cpu_capacity_cores", Value: float64(cpu.MilliValue()) / 1000,
				Timestamp: now, Labels: labels, Source: "kubernetes",
			})
		}
		if mem := node.Status.Capacity.Memory(); mem != nil {
			pts = append(pts, MetricPoint{
				Name: "k8s_node_memory_capacity_bytes", Value: float64(mem.Value()),
				Timestamp: now, Labels: labels, Source: "kubernetes",
			})
		}

		// Allocatable
		if cpu := node.Status.Allocatable.Cpu(); cpu != nil {
			pts = append(pts, MetricPoint{
				Name: "k8s_node_cpu_allocatable_cores", Value: float64(cpu.MilliValue()) / 1000,
				Timestamp: now, Labels: labels, Source: "kubernetes",
			})
		}
		if mem := node.Status.Allocatable.Memory(); mem != nil {
			pts = append(pts, MetricPoint{
				Name: "k8s_node_memory_allocatable_bytes", Value: float64(mem.Value()),
				Timestamp: now, Labels: labels, Source: "kubernetes",
			})
		}
	}
	return pts, nil
}

func (k *KubernetesCollector) collectPods(ctx context.Context, namespace string) ([]MetricPoint, error) {
	pods, err := k.client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	// Aggregate by namespace+phase
	phaseCounts := map[string]map[corev1.PodPhase]float64{}
	var cpuRequests, memRequests float64
	now := time.Now()

	for _, pod := range pods.Items {
		ns := pod.Namespace
		if phaseCounts[ns] == nil {
			phaseCounts[ns] = map[corev1.PodPhase]float64{}
		}
		phaseCounts[ns][pod.Status.Phase]++

		for _, c := range pod.Spec.Containers {
			if req := c.Resources.Requests.Cpu(); req != nil {
				cpuRequests += float64(req.MilliValue()) / 1000
			}
			if req := c.Resources.Requests.Memory(); req != nil {
				memRequests += float64(req.Value())
			}
		}
	}

	var pts []MetricPoint
	for ns, phases := range phaseCounts {
		for phase, count := range phases {
			pts = append(pts, MetricPoint{
				Name:  "k8s_pod_count",
				Value: count,
				Timestamp: now,
				Labels: map[string]string{
					"namespace": ns,
					"phase":     string(phase),
					"source":    "kubernetes",
				},
				Source: "kubernetes",
			})
		}
	}

	nsLabel := namespace
	if nsLabel == "" {
		nsLabel = "_all_"
	}
	pts = append(pts,
		MetricPoint{Name: "k8s_pod_cpu_requests_cores", Value: cpuRequests,
			Timestamp: now, Labels: map[string]string{"namespace": nsLabel, "source": "kubernetes"}, Source: "kubernetes"},
		MetricPoint{Name: "k8s_pod_memory_requests_bytes", Value: memRequests,
			Timestamp: now, Labels: map[string]string{"namespace": nsLabel, "source": "kubernetes"}, Source: "kubernetes"},
	)
	return pts, nil
}
