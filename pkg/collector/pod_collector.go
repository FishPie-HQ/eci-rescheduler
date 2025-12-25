package collector

import (
	"context"
	"sort"
	"time"

	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/eci-rescheduler/pkg/config"
)

// PodInfo Pod 信息
type PodInfo struct {
	Pod           *corev1.Pod
	Namespace     string
	Name          string
	NodeName      string
	OwnerKind     string // Deployment or StatefulSet
	OwnerName     string
	Labels        map[string]string
	Annotations   map[string]string
	CPURequest    int64 // millicores
	MemoryRequest int64 // bytes
	CPULimit      int64
	MemoryLimit   int64
	NodeSelector  map[string]string
	Affinity      *corev1.Affinity
	Tolerations   []corev1.Toleration
	RunningTime   time.Duration
	Phase         corev1.PodPhase
	IsReady       bool
}

// PodCollector Pod 采集器
type PodCollector struct {
	client kubernetes.Interface
	config *config.ReschedulerConfig
	logger *zap.Logger
}

// NewPodCollector 创建 Pod 采集器
func NewPodCollector(client kubernetes.Interface, cfg *config.ReschedulerConfig, logger *zap.Logger) *PodCollector {
	return &PodCollector{
		client: client,
		config: cfg,
		logger: logger,
	}
}

// UpdateConfig 更新配置
func (pc *PodCollector) UpdateConfig(cfg *config.ReschedulerConfig) {
	pc.config = cfg
}

// CollectECIPods 采集运行在 ECI 上的 Pod
func (pc *PodCollector) CollectECIPods(ctx context.Context) ([]*PodInfo, error) {
	var allPods []*PodInfo

	// 首先获取所有 ECI 节点
	eciNodes, err := pc.getECINodes(ctx)
	if err != nil {
		return nil, err
	}

	eciNodeNames := make(map[string]bool)
	for _, node := range eciNodes {
		eciNodeNames[node.Name] = true
	}

	// 遍历目标 namespace
	for _, target := range pc.config.Targets {
		pods, err := pc.collectPodsFromNamespace(ctx, target, eciNodeNames)
		if err != nil {
			pc.logger.Error("Failed to collect pods from namespace",
				zap.String("namespace", target.Namespace),
				zap.Error(err))
			continue
		}
		allPods = append(allPods, pods...)
	}

	// 按运行时间排序（最长的在前面）
	sort.Slice(allPods, func(i, j int) bool {
		return allPods[i].RunningTime > allPods[j].RunningTime
	})

	pc.logger.Info("Collected ECI pods",
		zap.Int("count", len(allPods)))

	return allPods, nil
}

// getECINodes 获取 ECI 虚拟节点
func (pc *PodCollector) getECINodes(ctx context.Context) ([]corev1.Node, error) {
	nodeList, err := pc.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	var eciNodes []corev1.Node
	for _, node := range nodeList.Items {
		if pc.isECINode(&node) {
			eciNodes = append(eciNodes, node)
		}
	}

	return eciNodes, nil
}

// isECINode 判断是否是 ECI 节点
func (pc *PodCollector) isECINode(node *corev1.Node) bool {
	for key, value := range pc.config.Nodes.ECINodeSelector {
		if nodeValue, ok := node.Labels[key]; !ok || nodeValue != value {
			return false
		}
	}
	return true
}

// collectPodsFromNamespace 从指定 namespace 采集 Pod
func (pc *PodCollector) collectPodsFromNamespace(ctx context.Context, target config.TargetConfig, eciNodeNames map[string]bool) ([]*PodInfo, error) {
	listOptions := metav1.ListOptions{}

	// 如果配置了标签选择器
	if len(target.LabelSelector) > 0 {
		selector := ""
		for k, v := range target.LabelSelector {
			if selector != "" {
				selector += ","
			}
			selector += k + "=" + v
		}
		listOptions.LabelSelector = selector
	}

	podList, err := pc.client.CoreV1().Pods(target.Namespace).List(ctx, listOptions)
	if err != nil {
		return nil, err
	}

	var pods []*PodInfo

	for i := range podList.Items {
		pod := &podList.Items[i]

		// 检查是否在 ECI 节点上
		if !eciNodeNames[pod.Spec.NodeName] {
			continue
		}

		// 检查是否应该排除
		if pc.shouldExclude(pod) {
			continue
		}

		// 获取 Owner 信息
		ownerKind, ownerName := pc.getOwnerInfo(pod)
		if ownerKind == "" {
			continue // 只处理有 owner 的 Pod
		}

		// 检查是否在目标列表中
		if !pc.isTargetWorkload(target, ownerKind, ownerName) {
			continue
		}

		// 检查 Pod 状态
		if pod.Status.Phase != corev1.PodRunning {
			continue
		}

		// 检查是否正在删除
		if pod.DeletionTimestamp != nil {
			continue
		}

		// 计算运行时间
		runningTime := time.Since(pod.Status.StartTime.Time)
		if runningTime < pc.config.Migration.MinPodAge {
			continue
		}

		podInfo := &PodInfo{
			Pod:          pod,
			Namespace:    pod.Namespace,
			Name:         pod.Name,
			NodeName:     pod.Spec.NodeName,
			OwnerKind:    ownerKind,
			OwnerName:    ownerName,
			Labels:       pod.Labels,
			Annotations:  pod.Annotations,
			NodeSelector: pod.Spec.NodeSelector,
			Affinity:     pod.Spec.Affinity,
			Tolerations:  pod.Spec.Tolerations,
			RunningTime:  runningTime,
			Phase:        pod.Status.Phase,
			IsReady:      pc.isPodReady(pod),
		}

		// 计算资源请求
		for _, container := range pod.Spec.Containers {
			if container.Resources.Requests != nil {
				if cpu := container.Resources.Requests.Cpu(); cpu != nil {
					podInfo.CPURequest += cpu.MilliValue()
				}
				if mem := container.Resources.Requests.Memory(); mem != nil {
					podInfo.MemoryRequest += mem.Value()
				}
			}
			if container.Resources.Limits != nil {
				if cpu := container.Resources.Limits.Cpu(); cpu != nil {
					podInfo.CPULimit += cpu.MilliValue()
				}
				if mem := container.Resources.Limits.Memory(); mem != nil {
					podInfo.MemoryLimit += mem.Value()
				}
			}
		}

		pods = append(pods, podInfo)
	}

	return pods, nil
}

// getOwnerInfo 获取 Pod 的 Owner 信息
func (pc *PodCollector) getOwnerInfo(pod *corev1.Pod) (string, string) {
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "ReplicaSet" {
			// ReplicaSet 通常由 Deployment 管理
			// 需要进一步查询 ReplicaSet 的 owner
			return "Deployment", pc.getDeploymentNameFromRS(owner.Name)
		}
		if owner.Kind == "StatefulSet" {
			return "StatefulSet", owner.Name
		}
	}
	return "", ""
}

// getDeploymentNameFromRS 从 ReplicaSet 名称获取 Deployment 名称
func (pc *PodCollector) getDeploymentNameFromRS(rsName string) string {
	// ReplicaSet 名称格式: <deployment-name>-<hash>
	// 简单处理：去掉最后一个 -hash 部分
	for i := len(rsName) - 1; i >= 0; i-- {
		if rsName[i] == '-' {
			return rsName[:i]
		}
	}
	return rsName
}

// shouldExclude 检查 Pod 是否应该被排除
func (pc *PodCollector) shouldExclude(pod *corev1.Pod) bool {
	// 检查 namespace 排除列表
	for _, ns := range pc.config.Exclusions.Namespaces {
		if pod.Namespace == ns {
			return true
		}
	}

	// 检查标签排除
	for key, value := range pc.config.Exclusions.PodLabels {
		if podValue, ok := pod.Labels[key]; ok && podValue == value {
			return true
		}
	}

	// 检查注解排除
	for key, value := range pc.config.Exclusions.PodAnnotations {
		if podValue, ok := pod.Annotations[key]; ok && podValue == value {
			return true
		}
	}

	return false
}

// isTargetWorkload 检查是否是目标工作负载
func (pc *PodCollector) isTargetWorkload(target config.TargetConfig, ownerKind, ownerName string) bool {
	// 如果没有指定具体的 deployment/statefulset，则匹配该 namespace 下所有
	if len(target.Deployments) == 0 && len(target.StatefulSets) == 0 && len(target.LabelSelector) > 0 {
		return true
	}

	if len(target.Deployments) == 0 && len(target.StatefulSets) == 0 {
		return true
	}

	if ownerKind == "Deployment" {
		for _, name := range target.Deployments {
			if name == ownerName {
				return true
			}
		}
	}

	if ownerKind == "StatefulSet" && pc.config.Migration.EnableStatefulSetSupport {
		for _, name := range target.StatefulSets {
			if name == ownerName {
				return true
			}
		}
	}

	return false
}

// isPodReady 检查 Pod 是否就绪
func (pc *PodCollector) isPodReady(pod *corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}
