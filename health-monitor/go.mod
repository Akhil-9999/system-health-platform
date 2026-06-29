module github.com/akhil/system-health/health-monitor

go 1.22

require (
	github.com/aws/aws-sdk-go-v2 v1.27.0
	github.com/aws/aws-sdk-go-v2/config v1.27.11
	github.com/aws/aws-sdk-go-v2/service/cloudwatch v1.38.5
	github.com/aws/aws-sdk-go-v2/service/ec2 v1.161.2
	github.com/aws/aws-sdk-go-v2/service/ecs v1.42.0
	github.com/aws/aws-sdk-go-v2/service/rds v1.76.0
	github.com/go-chi/chi/v5 v5.0.12
	github.com/prometheus/client_golang v1.19.1
	github.com/prometheus/common v0.53.0
	go.uber.org/zap v1.27.0
	gopkg.in/yaml.v3 v3.0.1
	k8s.io/client-go v0.30.0
	k8s.io/api v0.30.0
	k8s.io/apimachinery v0.30.0
)
