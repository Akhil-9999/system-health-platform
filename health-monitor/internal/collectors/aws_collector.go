package collectors

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"go.uber.org/zap"
)

// AWSConfig controls which AWS resources are monitored.
type AWSConfig struct {
	Region       string   `yaml:"region"`
	EC2Enabled   bool     `yaml:"ec2_enabled"`
	ECSEnabled   bool     `yaml:"ecs_enabled"`
	RDSEnabled   bool     `yaml:"rds_enabled"`
	// Tag filters: only instances with ALL of these tags are collected.
	TagFilters   map[string]string `yaml:"tag_filters"`
	// LookbackMinutes controls how far back CloudWatch metrics are fetched.
	LookbackMinutes int `yaml:"lookback_minutes"`
}

// AWSCollector pulls CloudWatch metrics for EC2, ECS, and RDS resources.
// It discovers resources dynamically via the AWS APIs so no manual instance
// lists are required — new resources are automatically picked up on the next cycle.
type AWSCollector struct {
	cfg    AWSConfig
	cw     *cloudwatch.Client
	ec2    *ec2.Client
	ecs    *ecs.Client
	rds    *rds.Client
	logger *zap.Logger
}

func NewAWSCollector(cfg AWSConfig, logger *zap.Logger) (*AWSCollector, error) {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.LookbackMinutes == 0 {
		cfg.LookbackMinutes = 5
	}

	awsCfg, err := awscfg.LoadDefaultConfig(context.Background(),
		awscfg.WithRegion(cfg.Region),
	)
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}

	return &AWSCollector{
		cfg:    cfg,
		cw:     cloudwatch.NewFromConfig(awsCfg),
		ec2:    ec2.NewFromConfig(awsCfg),
		ecs:    ecs.NewFromConfig(awsCfg),
		rds:    rds.NewFromConfig(awsCfg),
		logger: logger,
	}, nil
}

// Collect gathers metrics from all enabled AWS services concurrently.
func (a *AWSCollector) Collect(ctx context.Context) ([]MetricPoint, error) {
	var all []MetricPoint

	type result struct {
		pts []MetricPoint
		err error
	}

	ch := make(chan result, 3)

	if a.cfg.EC2Enabled {
		go func() { pts, err := a.collectEC2(ctx); ch <- result{pts, err} }()
	} else {
		ch <- result{}
	}
	if a.cfg.ECSEnabled {
		go func() { pts, err := a.collectECS(ctx); ch <- result{pts, err} }()
	} else {
		ch <- result{}
	}
	if a.cfg.RDSEnabled {
		go func() { pts, err := a.collectRDS(ctx); ch <- result{pts, err} }()
	} else {
		ch <- result{}
	}

	for i := 0; i < 3; i++ {
		r := <-ch
		if r.err != nil {
			a.logger.Warn("aws collection error", zap.Error(r.err))
		}
		all = append(all, r.pts...)
	}
	return all, nil
}

// collectEC2 discovers running EC2 instances and fetches CPU, network,
// disk, and status-check metrics from CloudWatch.
func (a *AWSCollector) collectEC2(ctx context.Context) ([]MetricPoint, error) {
	// Discover instance IDs
	out, err := a.ec2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
		Filters: a.tagFilters("instance-state-name", "running"),
	})
	if err != nil {
		return nil, fmt.Errorf("ec2 describe: %w", err)
	}

	var instanceIDs []string
	instanceMeta := map[string]map[string]string{}

	for _, r := range out.Reservations {
		for _, inst := range r.Instances {
			id := aws.ToString(inst.InstanceId)
			instanceIDs = append(instanceIDs, id)
			instanceMeta[id] = map[string]string{
				"instance_id":   id,
				"instance_type": string(inst.InstanceType),
				"az":            aws.ToString(inst.Placement.AvailabilityZone),
				"source":        "aws",
				"service":       "ec2",
			}
		}
	}

	now := time.Now()
	start := now.Add(-time.Duration(a.cfg.LookbackMinutes) * time.Minute)

	ec2Metrics := []struct{ name, cwName, unit string }{
		{"aws_ec2_cpu_utilization_percent", "CPUUtilization", "Percent"},
		{"aws_ec2_network_in_bytes", "NetworkIn", "Bytes"},
		{"aws_ec2_network_out_bytes", "NetworkOut", "Bytes"},
		{"aws_ec2_disk_read_bytes", "DiskReadBytes", "Bytes"},
		{"aws_ec2_disk_write_bytes", "DiskWriteBytes", "Bytes"},
		{"aws_ec2_status_check_failed", "StatusCheckFailed", "Count"},
	}

	var pts []MetricPoint
	for _, instID := range instanceIDs {
		for _, m := range ec2Metrics {
			cwOut, err := a.cw.GetMetricStatistics(ctx, &cloudwatch.GetMetricStatisticsInput{
				Namespace:  aws.String("AWS/EC2"),
				MetricName: aws.String(m.cwName),
				Dimensions: []cwtypes.Dimension{
					{Name: aws.String("InstanceId"), Value: aws.String(instID)},
				},
				StartTime:  aws.Time(start),
				EndTime:    aws.Time(now),
				Period:     aws.Int32(60),
				Statistics: []cwtypes.Statistic{cwtypes.StatisticAverage},
			})
			if err != nil || len(cwOut.Datapoints) == 0 {
				continue
			}
			// Use most recent datapoint
			latest := cwOut.Datapoints[len(cwOut.Datapoints)-1]
			pts = append(pts, MetricPoint{
				Name:      m.name,
				Value:     aws.ToFloat64(latest.Average),
				Timestamp: aws.ToTime(latest.Timestamp),
				Labels:    instanceMeta[instID],
				Source:    "aws",
			})
		}
	}
	return pts, nil
}

// collectECS collects CPU and memory utilization per ECS service.
func (a *AWSCollector) collectECS(ctx context.Context) ([]MetricPoint, error) {
	clustersOut, err := a.ecs.ListClusters(ctx, &ecs.ListClustersInput{})
	if err != nil {
		return nil, fmt.Errorf("ecs list clusters: %w", err)
	}

	now := time.Now()
	start := now.Add(-time.Duration(a.cfg.LookbackMinutes) * time.Minute)
	var pts []MetricPoint

	for _, clusterARN := range clustersOut.ClusterArns {
		svcsOut, err := a.ecs.ListServices(ctx, &ecs.ListServicesInput{
			Cluster: aws.String(clusterARN),
		})
		if err != nil {
			continue
		}
		for _, svcARN := range svcsOut.ServiceArns {
			for _, metric := range []string{"CPUUtilization", "MemoryUtilization"} {
				cwOut, err := a.cw.GetMetricStatistics(ctx, &cloudwatch.GetMetricStatisticsInput{
					Namespace:  aws.String("AWS/ECS"),
					MetricName: aws.String(metric),
					Dimensions: []cwtypes.Dimension{
						{Name: aws.String("ClusterName"), Value: aws.String(clusterARN)},
						{Name: aws.String("ServiceName"), Value: aws.String(svcARN)},
					},
					StartTime:  aws.Time(start),
					EndTime:    aws.Time(now),
					Period:     aws.Int32(60),
					Statistics: []cwtypes.Statistic{cwtypes.StatisticAverage},
				})
				if err != nil || len(cwOut.Datapoints) == 0 {
					continue
				}
				latest := cwOut.Datapoints[len(cwOut.Datapoints)-1]
				name := "aws_ecs_cpu_utilization_percent"
				if metric == "MemoryUtilization" {
					name = "aws_ecs_memory_utilization_percent"
				}
				pts = append(pts, MetricPoint{
					Name:  name,
					Value: aws.ToFloat64(latest.Average),
					Timestamp: aws.ToTime(latest.Timestamp),
					Labels: map[string]string{
						"cluster": clusterARN,
						"service": svcARN,
						"source":  "aws",
					},
					Source: "aws",
				})
			}
		}
	}
	return pts, nil
}

// collectRDS collects database performance metrics.
func (a *AWSCollector) collectRDS(ctx context.Context) ([]MetricPoint, error) {
	dbsOut, err := a.rds.DescribeDBInstances(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("rds describe: %w", err)
	}

	now := time.Now()
	start := now.Add(-time.Duration(a.cfg.LookbackMinutes) * time.Minute)
	var pts []MetricPoint

	rdsMetrics := []struct{ name, cwName string }{
		{"aws_rds_cpu_utilization_percent", "CPUUtilization"},
		{"aws_rds_free_storage_bytes", "FreeStorageSpace"},
		{"aws_rds_read_latency_seconds", "ReadLatency"},
		{"aws_rds_write_latency_seconds", "WriteLatency"},
		{"aws_rds_database_connections", "DatabaseConnections"},
		{"aws_rds_freeable_memory_bytes", "FreeableMemory"},
	}

	for _, db := range dbsOut.DBInstances {
		dbID := aws.ToString(db.DBInstanceIdentifier)
		labels := map[string]string{
			"db_instance": dbID,
			"db_class":    aws.ToString(db.DBInstanceClass),
			"engine":      aws.ToString(db.Engine),
			"source":      "aws",
			"service":     "rds",
		}
		for _, m := range rdsMetrics {
			cwOut, err := a.cw.GetMetricStatistics(ctx, &cloudwatch.GetMetricStatisticsInput{
				Namespace:  aws.String("AWS/RDS"),
				MetricName: aws.String(m.cwName),
				Dimensions: []cwtypes.Dimension{
					{Name: aws.String("DBInstanceIdentifier"), Value: aws.String(dbID)},
				},
				StartTime:  aws.Time(start),
				EndTime:    aws.Time(now),
				Period:     aws.Int32(60),
				Statistics: []cwtypes.Statistic{cwtypes.StatisticAverage},
			})
			if err != nil || len(cwOut.Datapoints) == 0 {
				continue
			}
			latest := cwOut.Datapoints[len(cwOut.Datapoints)-1]
			pts = append(pts, MetricPoint{
				Name:      m.name,
				Value:     aws.ToFloat64(latest.Average),
				Timestamp: aws.ToTime(latest.Timestamp),
				Labels:    labels,
				Source:    "aws",
			})
		}
	}
	return pts, nil
}

// tagFilters builds EC2 filter structs from the configured tag map plus
// an optional extra key/value pair (e.g. instance state).
func (a *AWSCollector) tagFilters(extraKey, extraVal string) []ec2types.Filter {
	var filters []ec2types.Filter
	if extraKey != "" {
		filters = append(filters, ec2types.Filter{
			Name:   aws.String(extraKey),
			Values: []string{extraVal},
		})
	}
	for k, v := range a.cfg.TagFilters {
		filters = append(filters, ec2types.Filter{
			Name:   aws.String("tag:" + k),
			Values: []string{v},
		})
	}
	return filters
}
