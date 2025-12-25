package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Metrics 指标收集器
type Metrics struct {
	// Pod 相关指标
	ECIPodsTotal        *prometheus.GaugeVec
	MigrationCandidates *prometheus.GaugeVec

	// 迁移相关指标
	MigrationTotal    *prometheus.CounterVec
	MigrationDuration *prometheus.HistogramVec

	// 节点相关指标
	ECSAvailableCPU    *prometheus.GaugeVec
	ECSAvailableMemory *prometheus.GaugeVec
	ECSNodeCount       prometheus.Gauge

	// 检查周期指标
	CheckDuration *prometheus.HistogramVec
	CheckErrors   *prometheus.CounterVec

	// 控制器状态
	LeaderStatus prometheus.Gauge
}

// NewMetrics 创建指标收集器
func NewMetrics() *Metrics {
	return &Metrics{
		ECIPodsTotal: promauto.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "eci_rescheduler_eci_pods_total",
				Help: "Total number of pods running on ECI",
			},
			[]string{"namespace"},
		),

		MigrationCandidates: promauto.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "eci_rescheduler_migration_candidates",
				Help: "Number of pods that can be migrated to ECS",
			},
			[]string{"namespace"},
		),

		MigrationTotal: promauto.NewCounterVec(
			prometheus.CounterOpts{
				Name: "eci_rescheduler_migration_total",
				Help: "Total number of migration operations",
			},
			[]string{"namespace", "status"},
		),

		MigrationDuration: promauto.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "eci_rescheduler_migration_duration_seconds",
				Help:    "Duration of migration operations",
				Buckets: []float64{10, 30, 60, 120, 300, 600},
			},
			[]string{"namespace", "status"},
		),

		ECSAvailableCPU: promauto.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "eci_rescheduler_ecs_available_cpu_millicores",
				Help: "Available CPU on ECS nodes in millicores",
			},
			[]string{"node"},
		),

		ECSAvailableMemory: promauto.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "eci_rescheduler_ecs_available_memory_bytes",
				Help: "Available memory on ECS nodes in bytes",
			},
			[]string{"node"},
		),

		ECSNodeCount: promauto.NewGauge(
			prometheus.GaugeOpts{
				Name: "eci_rescheduler_ecs_node_count",
				Help: "Number of available ECS nodes",
			},
		),

		CheckDuration: promauto.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "eci_rescheduler_check_duration_seconds",
				Help:    "Duration of check cycle",
				Buckets: []float64{1, 5, 10, 30, 60, 120},
			},
			[]string{},
		),

		CheckErrors: promauto.NewCounterVec(
			prometheus.CounterOpts{
				Name: "eci_rescheduler_check_errors_total",
				Help: "Total number of check errors",
			},
			[]string{"type"},
		),

		LeaderStatus: promauto.NewGauge(
			prometheus.GaugeOpts{
				Name: "eci_rescheduler_leader_status",
				Help: "Whether this instance is the leader (1=leader, 0=follower)",
			},
		),
	}
}

// RecordECIPods 记录 ECI Pod 数量
func (m *Metrics) RecordECIPods(namespace string, count int) {
	m.ECIPodsTotal.WithLabelValues(namespace).Set(float64(count))
}

// RecordMigrationCandidates 记录可迁移 Pod 数量
func (m *Metrics) RecordMigrationCandidates(namespace string, count int) {
	m.MigrationCandidates.WithLabelValues(namespace).Set(float64(count))
}

// RecordMigration 记录迁移操作
func (m *Metrics) RecordMigration(namespace, status string, duration float64) {
	m.MigrationTotal.WithLabelValues(namespace, status).Inc()
	m.MigrationDuration.WithLabelValues(namespace, status).Observe(duration)
}

// RecordECSNode 记录 ECS 节点资源
func (m *Metrics) RecordECSNode(nodeName string, cpu, memory int64) {
	m.ECSAvailableCPU.WithLabelValues(nodeName).Set(float64(cpu))
	m.ECSAvailableMemory.WithLabelValues(nodeName).Set(float64(memory))
}

// RecordECSNodeCount 记录 ECS 节点数量
func (m *Metrics) RecordECSNodeCount(count int) {
	m.ECSNodeCount.Set(float64(count))
}

// RecordCheckDuration 记录检查周期耗时
func (m *Metrics) RecordCheckDuration(duration float64) {
	m.CheckDuration.WithLabelValues().Observe(duration)
}

// RecordCheckError 记录检查错误
func (m *Metrics) RecordCheckError(errorType string) {
	m.CheckErrors.WithLabelValues(errorType).Inc()
}

// SetLeaderStatus 设置 Leader 状态
func (m *Metrics) SetLeaderStatus(isLeader bool) {
	if isLeader {
		m.LeaderStatus.Set(1)
	} else {
		m.LeaderStatus.Set(0)
	}
}
