package collector

import (
	"context"

	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/eci-rescheduler/pkg/config"
)

// NodeInfo 节点信息
type NodeInfo struct {
	Node              *corev1.Node
	Name              string
	Labels            map[string]string
	Taints            []corev1.Taint
	AllocatableCPU    int64 // millicores
	AllocatableMemory int64 // bytes
	AllocatedCPU      int64 // millicores
	AllocatedMemory   int64 // bytes
	AvailableCPU      int64 // millicores
	AvailableMemory   int64 // bytes
	PodCount          int
	IsReady           bool
	IsSchedulable     bool
	NodePool          string // 节点池标识
}

// NodeCollector 节点采集器
type NodeCollector struct {
	client kubernetes.Interface
	config *config.ReschedulerConfig
	logger *zap.Logger
}

// NewNodeCollector 创建节点采集器
func NewNodeCollector(client kubernetes.Interface, cfg *config.ReschedulerConfig, logger *zap.Logger) *NodeCollector {
	return &NodeCollector{
		client: client,
		config: cfg,
		logger: logger,
	}
}

// UpdateConfig 更新配置
func (nc *NodeCollector) UpdateConfig(cfg *config.ReschedulerConfig) {
	nc.config = cfg
}

// CollectECSNodes 采集 ECS 节点信息
func (nc *NodeCollector) CollectECSNodes(ctx context.Context) ([]*NodeInfo, error) {
	// 获取所有节点
	nodeList, err := nc.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	// 获取所有 Pod（用于计算已分配资源）
	podList, err := nc.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{
		FieldSelector: "status.phase=Running",
	})
	if err != nil {
		return nil, err
	}

	// 按节点分组 Pod
	podsByNode := make(map[string][]corev1.Pod)
	for _, pod := range podList.Items {
		if pod.Spec.NodeName != "" {
			podsByNode[pod.Spec.NodeName] = append(podsByNode[pod.Spec.NodeName], pod)
		}
	}

	// 解析资源缓冲
	cpuBuffer := nc.parseCPU(nc.config.Nodes.ResourceBuffer.CPU)
	memBuffer := nc.parseMemory(nc.config.Nodes.ResourceBuffer.Memory)

	var nodes []*NodeInfo

	for i := range nodeList.Items {
		node := &nodeList.Items[i]

		// 排除 ECI 节点
		if nc.isECINode(node) {
			continue
		}

		// 检查节点状态
		isReady := nc.isNodeReady(node)
		isSchedulable := !node.Spec.Unschedulable

		if !isReady || !isSchedulable {
			nc.logger.Debug("Skipping node",
				zap.String("node", node.Name),
				zap.Bool("ready", isReady),
				zap.Bool("schedulable", isSchedulable))
			continue
		}

		// 计算资源
		allocatableCPU := node.Status.Allocatable.Cpu().MilliValue()
		allocatableMemory := node.Status.Allocatable.Memory().Value()

		allocatedCPU := int64(0)
		allocatedMemory := int64(0)

		nodePods := podsByNode[node.Name]
		for _, pod := range nodePods {
			for _, container := range pod.Spec.Containers {
				if container.Resources.Requests != nil {
					if cpu := container.Resources.Requests.Cpu(); cpu != nil {
						allocatedCPU += cpu.MilliValue()
					}
					if mem := container.Resources.Requests.Memory(); mem != nil {
						allocatedMemory += mem.Value()
					}
				}
			}
		}

		// 计算可用资源（减去缓冲）
		availableCPU := allocatableCPU - allocatedCPU - cpuBuffer
		availableMemory := allocatableMemory - allocatedMemory - memBuffer

		if availableCPU < 0 {
			availableCPU = 0
		}
		if availableMemory < 0 {
			availableMemory = 0
		}

		// 获取节点池标识
		nodePool := nc.getNodePool(node)

		nodeInfo := &NodeInfo{
			Node:              node,
			Name:              node.Name,
			Labels:            node.Labels,
			Taints:            node.Spec.Taints,
			AllocatableCPU:    allocatableCPU,
			AllocatableMemory: allocatableMemory,
			AllocatedCPU:      allocatedCPU,
			AllocatedMemory:   allocatedMemory,
			AvailableCPU:      availableCPU,
			AvailableMemory:   availableMemory,
			PodCount:          len(nodePods),
			IsReady:           isReady,
			IsSchedulable:     isSchedulable,
			NodePool:          nodePool,
		}

		nodes = append(nodes, nodeInfo)
	}

	nc.logger.Info("Collected ECS nodes",
		zap.Int("count", len(nodes)))

	return nodes, nil
}

// isECINode 判断是否是 ECI 节点
func (nc *NodeCollector) isECINode(node *corev1.Node) bool {
	for key, value := range nc.config.Nodes.ECINodeSelector {
		if nodeValue, ok := node.Labels[key]; ok && nodeValue == value {
			return true
		}
	}
	return false
}

// isNodeReady 检查节点是否就绪
func (nc *NodeCollector) isNodeReady(node *corev1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// getNodePool 获取节点池标识
func (nc *NodeCollector) getNodePool(node *corev1.Node) string {
	// 尝试从配置的节点池标签中获取
	for _, labelKey := range nc.config.Nodes.NodePoolLabels {
		if value, ok := node.Labels[labelKey]; ok {
			return value
		}
	}

	// 默认的阿里云节点池标签
	if value, ok := node.Labels["alibabacloud.com/nodepool-id"]; ok {
		return value
	}

	return ""
}

// parseCPU 解析 CPU 字符串
func (nc *NodeCollector) parseCPU(cpuStr string) int64 {
	if cpuStr == "" {
		return 0
	}
	quantity, err := resource.ParseQuantity(cpuStr)
	if err != nil {
		nc.logger.Warn("Failed to parse CPU quantity",
			zap.String("cpu", cpuStr),
			zap.Error(err))
		return 0
	}
	return quantity.MilliValue()
}

// parseMemory 解析内存字符串
func (nc *NodeCollector) parseMemory(memStr string) int64 {
	if memStr == "" {
		return 0
	}
	quantity, err := resource.ParseQuantity(memStr)
	if err != nil {
		nc.logger.Warn("Failed to parse memory quantity",
			zap.String("memory", memStr),
			zap.Error(err))
		return 0
	}
	return quantity.Value()
}

// GetTotalAvailableResources 获取所有 ECS 节点的可用资源总和
func (nc *NodeCollector) GetTotalAvailableResources(nodes []*NodeInfo) (int64, int64) {
	var totalCPU, totalMemory int64
	for _, node := range nodes {
		totalCPU += node.AvailableCPU
		totalMemory += node.AvailableMemory
	}
	return totalCPU, totalMemory
}
