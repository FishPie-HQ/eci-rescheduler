package migrator

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"github.com/eci-rescheduler/pkg/collector"
	"github.com/eci-rescheduler/pkg/config"
)

// MigrationStatus 迁移状态
type MigrationStatus string

const (
	MigrationPending    MigrationStatus = "Pending"
	MigrationInProgress MigrationStatus = "InProgress"
	MigrationSucceeded  MigrationStatus = "Succeeded"
	MigrationFailed     MigrationStatus = "Failed"
	MigrationRolledBack MigrationStatus = "RolledBack"
)

// MigrationRecord 迁移记录
type MigrationRecord struct {
	ID         string          `json:"id"`
	Namespace  string          `json:"namespace"`
	PodName    string          `json:"podName"`
	OwnerKind  string          `json:"ownerKind"`
	OwnerName  string          `json:"ownerName"`
	SourceNode string          `json:"sourceNode"`
	TargetNode string          `json:"targetNode"`
	Status     MigrationStatus `json:"status"`
	StartTime  time.Time       `json:"startTime"`
	EndTime    time.Time       `json:"endTime,omitempty"`
	Duration   time.Duration   `json:"duration,omitempty"`
	Error      string          `json:"error,omitempty"`
	NewPodName string          `json:"newPodName,omitempty"`
	RetryCount int             `json:"retryCount"`
}

// Migrator 迁移器
type Migrator struct {
	client kubernetes.Interface
	config *config.ReschedulerConfig
	logger *zap.Logger

	// 并发控制
	mu               sync.Mutex
	activeMigrations map[string]*MigrationRecord // key: namespace/ownerName
	migrationsByNS   map[string]int              // namespace -> count
	totalActive      int

	// 冷却控制
	cooldowns map[string]time.Time // key: namespace/ownerName -> cooldown until

	// 历史记录
	historyMu  sync.RWMutex
	history    []*MigrationRecord
	maxHistory int
}

// NewMigrator 创建迁移器
func NewMigrator(client kubernetes.Interface, cfg *config.ReschedulerConfig, logger *zap.Logger) *Migrator {
	return &Migrator{
		client:           client,
		config:           cfg,
		logger:           logger,
		activeMigrations: make(map[string]*MigrationRecord),
		migrationsByNS:   make(map[string]int),
		cooldowns:        make(map[string]time.Time),
		history:          make([]*MigrationRecord, 0),
		maxHistory:       1000,
	}
}

// UpdateConfig 更新配置
func (m *Migrator) UpdateConfig(cfg *config.ReschedulerConfig) {
	m.config = cfg
}

// CanMigrate 检查是否可以开始新的迁移
func (m *Migrator) CanMigrate(pod *collector.PodInfo) (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := fmt.Sprintf("%s/%s", pod.Namespace, pod.OwnerName)

	// 检查是否已有该工作负载的迁移在进行
	if _, exists := m.activeMigrations[key]; exists {
		return false, "migration already in progress for this workload"
	}

	// 检查全局并发限制
	if m.totalActive >= m.config.Migration.MaxConcurrent {
		return false, fmt.Sprintf("max concurrent migrations reached (%d)", m.config.Migration.MaxConcurrent)
	}

	// 检查 namespace 并发限制
	if m.migrationsByNS[pod.Namespace] >= m.config.Migration.MaxConcurrentPerNamespace {
		return false, fmt.Sprintf("max concurrent migrations per namespace reached (%d)", m.config.Migration.MaxConcurrentPerNamespace)
	}

	// 检查冷却期
	if cooldownUntil, exists := m.cooldowns[key]; exists {
		if time.Now().Before(cooldownUntil) {
			return false, fmt.Sprintf("in cooldown period until %s", cooldownUntil.Format(time.RFC3339))
		}
	}

	return true, ""
}

// Migrate 执行迁移
func (m *Migrator) Migrate(ctx context.Context, pod *collector.PodInfo, targetNode *collector.NodeInfo) (*MigrationRecord, error) {
	record := &MigrationRecord{
		ID:         fmt.Sprintf("%s-%s-%d", pod.Namespace, pod.Name, time.Now().UnixNano()),
		Namespace:  pod.Namespace,
		PodName:    pod.Name,
		OwnerKind:  pod.OwnerKind,
		OwnerName:  pod.OwnerName,
		SourceNode: pod.NodeName,
		TargetNode: targetNode.Name,
		Status:     MigrationPending,
		StartTime:  time.Now(),
	}

	key := fmt.Sprintf("%s/%s", pod.Namespace, pod.OwnerName)

	// 注册活跃迁移
	m.mu.Lock()
	m.activeMigrations[key] = record
	m.migrationsByNS[pod.Namespace]++
	m.totalActive++
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.activeMigrations, key)
		m.migrationsByNS[pod.Namespace]--
		m.totalActive--
		// 设置冷却期
		m.cooldowns[key] = time.Now().Add(m.config.Migration.CooldownPeriod)
		m.mu.Unlock()

		// 添加到历史记录
		m.addToHistory(record)
	}()

	record.Status = MigrationInProgress

	m.logger.Info("Starting migration",
		zap.String("namespace", pod.Namespace),
		zap.String("pod", pod.Name),
		zap.String("owner", pod.OwnerName),
		zap.String("ownerKind", pod.OwnerKind),
		zap.String("sourceNode", pod.NodeName),
		zap.String("targetNode", targetNode.Name))

	var err error
	if pod.OwnerKind == "Deployment" {
		err = m.migrateDeploymentPod(ctx, pod, record)
	} else if pod.OwnerKind == "StatefulSet" {
		err = m.migrateStatefulSetPod(ctx, pod, record)
	} else {
		err = fmt.Errorf("unsupported owner kind: %s", pod.OwnerKind)
	}

	record.EndTime = time.Now()
	record.Duration = record.EndTime.Sub(record.StartTime)

	if err != nil {
		record.Status = MigrationFailed
		record.Error = err.Error()
		m.logger.Error("Migration failed",
			zap.String("namespace", pod.Namespace),
			zap.String("pod", pod.Name),
			zap.Error(err))
		return record, err
	}

	record.Status = MigrationSucceeded
	m.logger.Info("Migration succeeded",
		zap.String("namespace", pod.Namespace),
		zap.String("pod", pod.Name),
		zap.String("newPod", record.NewPodName),
		zap.Duration("duration", record.Duration))

	return record, nil
}

// migrateDeploymentPod 迁移 Deployment 管理的 Pod
func (m *Migrator) migrateDeploymentPod(ctx context.Context, pod *collector.PodInfo, record *MigrationRecord) error {
	// 1. 检查 PDB
	if m.config.Migration.RespectPDB {
		if err := m.waitForPDBAllowance(ctx, pod); err != nil {
			return fmt.Errorf("PDB check failed: %w", err)
		}
	}

	// 2. 获取当前 Deployment
	deployment, err := m.client.AppsV1().Deployments(pod.Namespace).Get(ctx, pod.OwnerName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get deployment: %w", err)
	}

	// 检查 Deployment 状态
	if deployment.Status.AvailableReplicas < *deployment.Spec.Replicas {
		return fmt.Errorf("deployment not fully available")
	}

	originalReplicas := *deployment.Spec.Replicas

	// 3. 如果是 DryRun 模式，直接返回
	if m.config.Global.DryRun {
		m.logger.Info("DryRun: would migrate pod",
			zap.String("pod", pod.Name),
			zap.Int32("originalReplicas", originalReplicas))
		return nil
	}

	// 4. 增加副本数
	newReplicas := originalReplicas + 1
	if err := m.scaleDeployment(ctx, deployment, newReplicas); err != nil {
		return fmt.Errorf("failed to scale up deployment: %w", err)
	}

	m.logger.Info("Scaled up deployment",
		zap.String("deployment", deployment.Name),
		zap.Int32("replicas", newReplicas))

	// 5. 等待新 Pod 就绪
	newPodName, err := m.waitForNewPodReady(ctx, pod, deployment, originalReplicas)
	if err != nil {
		// 回滚
		m.logger.Warn("Rolling back due to new pod not ready",
			zap.Error(err))
		if rollbackErr := m.scaleDeployment(ctx, deployment, originalReplicas); rollbackErr != nil {
			m.logger.Error("Failed to rollback deployment scale",
				zap.Error(rollbackErr))
		}
		record.Status = MigrationRolledBack
		return fmt.Errorf("new pod not ready: %w", err)
	}

	record.NewPodName = newPodName
	m.logger.Info("New pod is ready",
		zap.String("newPod", newPodName))

	// 6. 检查新 Pod 是否在 ECS 上
	newPod, err := m.client.CoreV1().Pods(pod.Namespace).Get(ctx, newPodName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get new pod: %w", err)
	}

	if m.isECINode(newPod.Spec.NodeName) {
		// 新 Pod 还是在 ECI 上，需要回滚
		m.logger.Warn("New pod scheduled to ECI, rolling back",
			zap.String("newPod", newPodName),
			zap.String("node", newPod.Spec.NodeName))

		// 删除新创建的 Pod
		if err := m.client.CoreV1().Pods(pod.Namespace).Delete(ctx, newPodName, metav1.DeleteOptions{}); err != nil {
			m.logger.Error("Failed to delete new ECI pod", zap.Error(err))
		}

		// 恢复副本数
		if err := m.scaleDeployment(ctx, deployment, originalReplicas); err != nil {
			m.logger.Error("Failed to rollback deployment scale", zap.Error(err))
		}

		record.Status = MigrationRolledBack
		return fmt.Errorf("new pod scheduled to ECI instead of ECS")
	}

	// 7. 删除旧的 ECI Pod
	if err := m.client.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{}); err != nil {
		if !errors.IsNotFound(err) {
			m.logger.Warn("Failed to delete old pod",
				zap.String("pod", pod.Name),
				zap.Error(err))
		}
	}

	// 8. 恢复原始副本数
	// 等待一下让 Deployment Controller 处理
	time.Sleep(2 * time.Second)

	if err := m.scaleDeployment(ctx, deployment, originalReplicas); err != nil {
		m.logger.Warn("Failed to restore deployment replicas",
			zap.Error(err))
		// 不返回错误，因为迁移已经成功
	}

	return nil
}

// migrateStatefulSetPod 迁移 StatefulSet 管理的 Pod
func (m *Migrator) migrateStatefulSetPod(ctx context.Context, pod *collector.PodInfo, record *MigrationRecord) error {
	// StatefulSet 的迁移策略不同：直接删除 Pod，让 StatefulSet 重建
	// 因为 StatefulSet Pod 有稳定的身份标识

	// 1. 检查 PDB
	if m.config.Migration.RespectPDB {
		if err := m.waitForPDBAllowance(ctx, pod); err != nil {
			return fmt.Errorf("PDB check failed: %w", err)
		}
	}

	// 2. 获取 StatefulSet
	sts, err := m.client.AppsV1().StatefulSets(pod.Namespace).Get(ctx, pod.OwnerName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get statefulset: %w", err)
	}

	// 检查 StatefulSet 状态
	if sts.Status.ReadyReplicas < *sts.Spec.Replicas {
		return fmt.Errorf("statefulset not fully ready")
	}

	// 3. 如果是 DryRun 模式，直接返回
	if m.config.Global.DryRun {
		m.logger.Info("DryRun: would migrate statefulset pod",
			zap.String("pod", pod.Name))
		return nil
	}

	// 4. 删除 Pod（StatefulSet 会自动重建同名 Pod）
	if err := m.client.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{}); err != nil {
		return fmt.Errorf("failed to delete pod: %w", err)
	}

	m.logger.Info("Deleted StatefulSet pod for recreation",
		zap.String("pod", pod.Name))

	// 5. 等待新 Pod 就绪
	err = wait.PollUntilContextTimeout(ctx, 5*time.Second, m.config.Migration.PodReadyTimeout, true, func(ctx context.Context) (bool, error) {
		newPod, err := m.client.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			if errors.IsNotFound(err) {
				return false, nil // Pod 还未创建
			}
			return false, err
		}

		// 检查 Pod 是否就绪
		if newPod.Status.Phase != corev1.PodRunning {
			return false, nil
		}

		for _, condition := range newPod.Status.Conditions {
			if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
				// 检查是否在 ECS 上
				if m.isECINode(newPod.Spec.NodeName) {
					// 仍然在 ECI 上，继续等待或超时
					m.logger.Debug("Recreated pod still on ECI",
						zap.String("pod", pod.Name),
						zap.String("node", newPod.Spec.NodeName))
					return true, fmt.Errorf("recreated pod still on ECI")
				}
				record.NewPodName = newPod.Name
				return true, nil
			}
		}

		return false, nil
	})

	if err != nil {
		return fmt.Errorf("waiting for pod recreation failed: %w", err)
	}

	return nil
}

// scaleDeployment 扩缩容 Deployment
func (m *Migrator) scaleDeployment(ctx context.Context, deployment *appsv1.Deployment, replicas int32) error {
	patch := fmt.Sprintf(`{"spec":{"replicas":%d}}`, replicas)
	_, err := m.client.AppsV1().Deployments(deployment.Namespace).Patch(
		ctx,
		deployment.Name,
		types.MergePatchType,
		[]byte(patch),
		metav1.PatchOptions{},
	)
	return err
}

// waitForNewPodReady 等待新 Pod 就绪
func (m *Migrator) waitForNewPodReady(ctx context.Context, oldPod *collector.PodInfo, deployment *appsv1.Deployment, originalReplicas int32) (string, error) {
	var newPodName string

	err := wait.PollUntilContextTimeout(ctx, 5*time.Second, m.config.Migration.PodReadyTimeout, true, func(ctx context.Context) (bool, error) {
		pods, err := m.client.CoreV1().Pods(deployment.Namespace).List(ctx, metav1.ListOptions{
			LabelSelector: metav1.FormatLabelSelector(deployment.Spec.Selector),
		})
		if err != nil {
			return false, err
		}

		// 查找新创建的、正在运行的 Pod
		readyCount := int32(0)
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp != nil {
				continue
			}

			// 检查是否就绪
			isReady := false
			if pod.Status.Phase == corev1.PodRunning {
				for _, condition := range pod.Status.Conditions {
					if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
						isReady = true
						readyCount++
						break
					}
				}
			}

			// 找到新 Pod（不是原来的 ECI Pod）
			if isReady && pod.Name != oldPod.Name && newPodName == "" {
				// 检查是否是最近创建的
				if time.Since(pod.CreationTimestamp.Time) < m.config.Migration.PodReadyTimeout {
					newPodName = pod.Name
				}
			}
		}

		// 需要有 originalReplicas + 1 个就绪的 Pod
		return readyCount > originalReplicas && newPodName != "", nil
	})

	return newPodName, err
}

// waitForPDBAllowance 等待 PDB 允许中断
func (m *Migrator) waitForPDBAllowance(ctx context.Context, pod *collector.PodInfo) error {
	return wait.PollUntilContextTimeout(ctx, 5*time.Second, m.config.Migration.PDBWaitTimeout, true, func(ctx context.Context) (bool, error) {
		pdbs, err := m.client.PolicyV1().PodDisruptionBudgets(pod.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}

		// 检查是否有 PDB 匹配此 Pod
		for _, pdb := range pdbs.Items {
			if m.pdbMatchesPod(&pdb, pod) {
				if pdb.Status.DisruptionsAllowed <= 0 {
					m.logger.Debug("PDB does not allow disruption",
						zap.String("pdb", pdb.Name),
						zap.Int32("allowed", pdb.Status.DisruptionsAllowed))
					return false, nil
				}
			}
		}

		return true, nil
	})
}

// pdbMatchesPod 检查 PDB 是否匹配 Pod
func (m *Migrator) pdbMatchesPod(pdb *policyv1.PodDisruptionBudget, pod *collector.PodInfo) bool {
	if pdb.Spec.Selector == nil {
		return false
	}

	selector, err := metav1.LabelSelectorAsSelector(pdb.Spec.Selector)
	if err != nil {
		return false
	}

	return selector.Matches(labelSet(pod.Labels))
}

// isECINode 判断是否是 ECI 节点
func (m *Migrator) isECINode(nodeName string) bool {
	for key, value := range m.config.Nodes.ECINodeSelector {
		// 简单判断：节点名包含 virtual-kubelet
		if key == "type" && value == "virtual-kubelet" {
			return containsVirtualKubelet(nodeName)
		}
	}
	return false
}

func containsVirtualKubelet(nodeName string) bool {
	return len(nodeName) >= 15 && nodeName[:15] == "virtual-kubelet"
}

// addToHistory 添加到历史记录
func (m *Migrator) addToHistory(record *MigrationRecord) {
	m.historyMu.Lock()
	defer m.historyMu.Unlock()

	m.history = append(m.history, record)

	// 保持最大记录数
	if len(m.history) > m.maxHistory {
		m.history = m.history[len(m.history)-m.maxHistory:]
	}
}

// GetHistory 获取迁移历史
func (m *Migrator) GetHistory() []*MigrationRecord {
	m.historyMu.RLock()
	defer m.historyMu.RUnlock()

	result := make([]*MigrationRecord, len(m.history))
	copy(result, m.history)
	return result
}

// GetActiveMigrations 获取活跃迁移
func (m *Migrator) GetActiveMigrations() []*MigrationRecord {
	m.mu.Lock()
	defer m.mu.Unlock()

	result := make([]*MigrationRecord, 0, len(m.activeMigrations))
	for _, record := range m.activeMigrations {
		result = append(result, record)
	}
	return result
}

// GetStats 获取统计信息
func (m *Migrator) GetStats() map[string]interface{} {
	m.mu.Lock()
	m.historyMu.RLock()
	defer m.mu.Unlock()
	defer m.historyMu.RUnlock()

	succeeded := 0
	failed := 0
	for _, record := range m.history {
		if record.Status == MigrationSucceeded {
			succeeded++
		} else if record.Status == MigrationFailed {
			failed++
		}
	}

	return map[string]interface{}{
		"activeMigrations": m.totalActive,
		"totalSucceeded":   succeeded,
		"totalFailed":      failed,
		"historyCount":     len(m.history),
	}
}

// labelSet 实现 labels.Labels 接口
type labelSet map[string]string

func (ls labelSet) Has(label string) bool {
	_, ok := ls[label]
	return ok
}

func (ls labelSet) Get(label string) string {
	return ls[label]
}
