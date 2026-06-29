package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/akhil/system-health/health-monitor/internal/alerting"
	"github.com/akhil/system-health/health-monitor/internal/analyzers"
	"github.com/akhil/system-health/health-monitor/internal/api"
	"github.com/akhil/system-health/health-monitor/internal/collectors"
	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"
)

func main() {
	logger, _ := zap.NewProduction()
	defer logger.Sync()

	cfg := loadConfig()

	// ── Collectors ────────────────────────────────────────────────────────
	awsCollector, err := collectors.NewAWSCollector(cfg.AWS, logger)
	if err != nil {
		logger.Fatal("aws collector init", zap.Error(err))
	}

	k8sCollector, err := collectors.NewKubernetesCollector(cfg.Kubernetes, logger)
	if err != nil {
		logger.Warn("k8s collector unavailable (no kubeconfig?)", zap.Error(err))
	}

	nodeCollector := collectors.NewNodeCollector(logger)

	// ── Analysis pipeline ────────────────────────────────────────────────
	anomalyDetector := analyzers.NewAnomalyDetector(analyzers.Config{
		ZScoreThreshold:    cfg.Analysis.ZScoreThreshold,
		IQRMultiplier:      cfg.Analysis.IQRMultiplier,
		WindowSize:         cfg.Analysis.WindowSize,
		EWMAAlpha:          cfg.Analysis.EWMAAlpha,
	})

	// ── Alert router ─────────────────────────────────────────────────────
	alertRouter := alerting.NewRouter(cfg.Alerting, logger)

	// ── Store (in-memory time-series ring buffer) ─────────────────────────
	store := collectors.NewMetricStore(cfg.StoreWindow)

	// ── Background collection loop ────────────────────────────────────────
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go runCollectionLoop(ctx, store, awsCollector, k8sCollector, nodeCollector,
		anomalyDetector, alertRouter, cfg.ScrapeInterval, logger)

	// ── HTTP server ───────────────────────────────────────────────────────
	r := chi.NewRouter()
	r.Use(chimw.RequestID)
	r.Use(chimw.RealIP)
	r.Use(chimw.Logger)
	r.Use(chimw.Recoverer)

	r.Handle("/metrics", promhttp.Handler())
	r.Mount("/api/v1", api.NewRouter(store, anomalyDetector, alertRouter, logger))
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ok"}`)
	})

	srv := &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.Port),
		Handler:      r,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		logger.Info("health monitor starting", zap.Int("port", cfg.Port))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatal("server error", zap.Error(err))
		}
	}()

	<-sig
	logger.Info("shutting down...")
	cancel()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutCancel()
	srv.Shutdown(shutCtx)
}

func runCollectionLoop(
	ctx context.Context,
	store *collectors.MetricStore,
	aws *collectors.AWSCollector,
	k8s *collectors.KubernetesCollector,
	node *collectors.NodeCollector,
	detector *analyzers.AnomalyDetector,
	router *alerting.Router,
	interval time.Duration,
	logger *zap.Logger,
) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t0 := time.Now()

			var points []collectors.MetricPoint

			// Collect from all sources concurrently
			awsCh := make(chan []collectors.MetricPoint, 1)
			k8sCh := make(chan []collectors.MetricPoint, 1)
			nodeCh := make(chan []collectors.MetricPoint, 1)

			go func() { pts, _ := aws.Collect(ctx); awsCh <- pts }()
			go func() {
				if k8s != nil {
					pts, _ := k8s.Collect(ctx)
					k8sCh <- pts
				} else {
					k8sCh <- nil
				}
			}()
			go func() { pts, _ := node.Collect(ctx); nodeCh <- pts }()

			points = append(points, <-awsCh...)
			points = append(points, <-k8sCh...)
			points = append(points, <-nodeCh...)

			// Persist to ring buffer
			store.Append(points)

			// Detect anomalies and fire alerts
			anomalies := detector.Detect(points, store)
			if len(anomalies) > 0 {
				router.Dispatch(ctx, anomalies)
			}

			logger.Info("collection cycle done",
				zap.Int("points", len(points)),
				zap.Int("anomalies", len(anomalies)),
				zap.Duration("duration", time.Since(t0)),
			)
		}
	}
}
