package main

import (
	"os"
	"time"

	"github.com/akhil/system-health/health-monitor/internal/alerting"
	"github.com/akhil/system-health/health-monitor/internal/analyzers"
	"github.com/akhil/system-health/health-monitor/internal/collectors"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Port           int                    `yaml:"port"`
	ScrapeInterval time.Duration          `yaml:"scrape_interval"`
	StoreWindow    time.Duration          `yaml:"store_window"`
	AWS            collectors.AWSConfig   `yaml:"aws"`
	Kubernetes     collectors.K8sConfig   `yaml:"kubernetes"`
	Analysis       analyzers.Config       `yaml:"analysis"`
	Alerting       alerting.Config        `yaml:"alerting"`
}

func loadConfig() *Config {
	cfg := &Config{
		Port:           9100,
		ScrapeInterval: 30 * time.Second,
		StoreWindow:    24 * time.Hour,
		Analysis: analyzers.Config{
			ZScoreThreshold: 3.0,
			IQRMultiplier:   1.5,
			WindowSize:      60,
			EWMAAlpha:       0.1,
		},
	}

	path := os.Getenv("CONFIG_PATH")
	if path == "" {
		path = "config.yaml"
	}
	if data, err := os.ReadFile(path); err == nil {
		yaml.Unmarshal(data, cfg)
	}

	// Env overrides
	if v := os.Getenv("AWS_REGION"); v != "" {
		cfg.AWS.Region = v
	}
	return cfg
}
