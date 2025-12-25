package scheduler

import (
	"sort"

	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"

	"github.com/eci-rescheduler/pkg/collector"
	"github.com/eci-rescheduler/pkg/config"
)

// ScheduleResult 调度结果
type ScheduleResult struct {
	CanSchedule bool
	TargetNode  *collector.NodeInfo
	Reason      string
	Score       int
}

// Scheduler 调度器
type Scheduler struct {
	config *config.ReschedulerConfig
	logger *zap.Logger
}

// NewScheduler 创建调度器
func NewScheduler(cfg *config.ReschedulerConfig, logger *zap.Logger) *Scheduler {
	return &Scheduler{
		config: cfg,
		logger: logger,
	}
}

// UpdateConfig 更新配置
func (s *Scheduler) UpdateConfig(cfg *config.ReschedulerConfig) {
	s.config = cfg
}

// CanScheduleToECS 判断 Pod 是否可以调度到 ECS
func (s *Scheduler) CanScheduleToECS(pod *collector.PodInfo, nodes []*collector.NodeInfo) *ScheduleResult {
	if len(nodes) == 0 {
		return &ScheduleResult{
			CanSchedule: false,
			Reason:      "no available ECS nodes",
		}
	}

	// 过滤可用节点
	var candidates []*candidateNode
	for _, node := range nodes {
		result := s.checkNodeFeasibility(pod, node)
		if result.feasible {
			candidates = append(candidates, &candidateNode{
				node:  node,
				score: result.score,
			})
		} else {
			s.logger.Debug("Node not feasible",
				zap.String("pod", pod.Name),
				zap.String("node", node.Name),
				zap.String("reason", result.reason))
		}
	}

	if len(candidates) == 0 {
		return &ScheduleResult{
			CanSchedule: false,
			Reason:      "no node meets scheduling requirements",
		}
	}

	// 按分数排序，选择最佳节点
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].score > candidates[j].score
	})

	best := candidates[0]
	return &ScheduleResult{
		CanSchedule: true,
		TargetNode:  best.node,
		Score:       best.score,
		Reason:      "found suitable node",
	}
}

type candidateNode struct {
	node  *collector.NodeInfo
	score int
}

type feasibilityResult struct {
	feasible bool
	score    int
	reason   string
}

// checkNodeFeasibility 检查节点是否满足 Pod 调度要求
func (s *Scheduler) checkNodeFeasibility(pod *collector.PodInfo, node *collector.NodeInfo) feasibilityResult {
	// 1. 检查资源
	if !s.checkResources(pod, node) {
		return feasibilityResult{
			feasible: false,
			reason:   "insufficient resources",
		}
	}

	// 2. 检查 NodeSelector
	if !s.checkNodeSelector(pod, node) {
		return feasibilityResult{
			feasible: false,
			reason:   "nodeSelector not matched",
		}
	}

	// 3. 检查 Tolerations
	if !s.checkTolerations(pod, node) {
		return feasibilityResult{
			feasible: false,
			reason:   "tolerations not satisfied",
		}
	}

	// 4. 检查 NodeAffinity
	if !s.checkNodeAffinity(pod, node) {
		return feasibilityResult{
			feasible: false,
			reason:   "nodeAffinity not satisfied",
		}
	}

	// 5. 检查优先节点池
	score := s.calculateScore(pod, node)

	return feasibilityResult{
		feasible: true,
		score:    score,
	}
}

// checkResources 检查资源是否充足
func (s *Scheduler) checkResources(pod *collector.PodInfo, node *collector.NodeInfo) bool {
	return node.AvailableCPU >= pod.CPURequest && node.AvailableMemory >= pod.MemoryRequest
}

// checkNodeSelector 检查 NodeSelector
func (s *Scheduler) checkNodeSelector(pod *collector.PodInfo, node *collector.NodeInfo) bool {
	if pod.NodeSelector == nil {
		return true
	}

	for key, value := range pod.NodeSelector {
		// 跳过 ECI 相关的 selector
		if key == "type" && value == "virtual-kubelet" {
			continue
		}
		if key == "alibabacloud.com/eci" {
			continue
		}

		if nodeValue, ok := node.Labels[key]; !ok || nodeValue != value {
			return false
		}
	}

	return true
}

// checkTolerations 检查 Tolerations
func (s *Scheduler) checkTolerations(pod *collector.PodInfo, node *collector.NodeInfo) bool {
	for _, taint := range node.Taints {
		// NoSchedule 和 NoExecute 需要容忍
		if taint.Effect == corev1.TaintEffectNoSchedule || taint.Effect == corev1.TaintEffectNoExecute {
			if !s.toleratesTaint(pod.Tolerations, taint) {
				return false
			}
		}
	}
	return true
}

// toleratesTaint 检查是否容忍污点
func (s *Scheduler) toleratesTaint(tolerations []corev1.Toleration, taint corev1.Taint) bool {
	for _, toleration := range tolerations {
		if s.tolerationMatchesTaint(toleration, taint) {
			return true
		}
	}
	return false
}

// tolerationMatchesTaint 检查容忍是否匹配污点
func (s *Scheduler) tolerationMatchesTaint(toleration corev1.Toleration, taint corev1.Taint) bool {
	// 空 key 配合 Exists operator 匹配所有
	if toleration.Key == "" && toleration.Operator == corev1.TolerationOpExists {
		return true
	}

	// Key 必须匹配
	if toleration.Key != taint.Key {
		return false
	}

	// Effect 必须匹配（空 effect 匹配所有）
	if toleration.Effect != "" && toleration.Effect != taint.Effect {
		return false
	}

	// Operator 处理
	switch toleration.Operator {
	case corev1.TolerationOpExists:
		return true
	case corev1.TolerationOpEqual, "":
		return toleration.Value == taint.Value
	}

	return false
}

// checkNodeAffinity 检查 NodeAffinity
func (s *Scheduler) checkNodeAffinity(pod *collector.PodInfo, node *collector.NodeInfo) bool {
	if pod.Affinity == nil || pod.Affinity.NodeAffinity == nil {
		return true
	}

	affinity := pod.Affinity.NodeAffinity

	// 检查硬性要求
	if affinity.RequiredDuringSchedulingIgnoredDuringExecution != nil {
		if !s.matchNodeSelectorTerms(affinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms, node) {
			return false
		}
	}

	return true
}

// matchNodeSelectorTerms 检查是否匹配节点选择器条件
func (s *Scheduler) matchNodeSelectorTerms(terms []corev1.NodeSelectorTerm, node *collector.NodeInfo) bool {
	// 只要匹配一个 term 即可（OR 关系）
	for _, term := range terms {
		if s.matchNodeSelectorTerm(term, node) {
			return true
		}
	}
	return len(terms) == 0
}

// matchNodeSelectorTerm 检查单个 term
func (s *Scheduler) matchNodeSelectorTerm(term corev1.NodeSelectorTerm, node *collector.NodeInfo) bool {
	// 所有 matchExpressions 都必须满足（AND 关系）
	for _, expr := range term.MatchExpressions {
		if !s.matchLabelExpression(expr, node.Labels) {
			return false
		}
	}
	return true
}

// matchLabelExpression 检查标签表达式
func (s *Scheduler) matchLabelExpression(expr corev1.NodeSelectorRequirement, labels map[string]string) bool {
	value, exists := labels[expr.Key]

	switch expr.Operator {
	case corev1.NodeSelectorOpIn:
		if !exists {
			return false
		}
		for _, v := range expr.Values {
			if v == value {
				return true
			}
		}
		return false

	case corev1.NodeSelectorOpNotIn:
		if !exists {
			return true
		}
		for _, v := range expr.Values {
			if v == value {
				return false
			}
		}
		return true

	case corev1.NodeSelectorOpExists:
		return exists

	case corev1.NodeSelectorOpDoesNotExist:
		return !exists

	case corev1.NodeSelectorOpGt, corev1.NodeSelectorOpLt:
		// 暂不支持
		return true
	}

	return false
}

// calculateScore 计算节点分数
func (s *Scheduler) calculateScore(pod *collector.PodInfo, node *collector.NodeInfo) int {
	score := 0

	// 1. 资源得分（可用资源越多越好）
	cpuScore := int(node.AvailableCPU / 100)                    // 每 100m 得 1 分
	memScore := int(node.AvailableMemory / (1024 * 1024 * 100)) // 每 100Mi 得 1 分
	score += cpuScore + memScore

	// 2. 优先节点池得分
	if len(s.config.Migration.PreferredNodePools) > 0 {
		for i, pool := range s.config.Migration.PreferredNodePools {
			if node.NodePool == pool {
				score += (len(s.config.Migration.PreferredNodePools) - i) * 100
				break
			}
		}
	}

	// 3. Pod 数量得分（Pod 越少越好，便于均衡）
	score -= node.PodCount

	// 4. NodeAffinity preferred 得分
	if pod.Affinity != nil && pod.Affinity.NodeAffinity != nil {
		preferred := pod.Affinity.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution
		for _, pref := range preferred {
			if s.matchNodeSelectorTerm(pref.Preference, node) {
				score += int(pref.Weight)
			}
		}
	}

	return score
}

// FilterNodesByPool 按节点池过滤节点
func (s *Scheduler) FilterNodesByPool(nodes []*collector.NodeInfo, pools []string) []*collector.NodeInfo {
	if len(pools) == 0 {
		return nodes
	}

	poolSet := make(map[string]bool)
	for _, pool := range pools {
		poolSet[pool] = true
	}

	var filtered []*collector.NodeInfo
	for _, node := range nodes {
		if poolSet[node.NodePool] {
			filtered = append(filtered, node)
		}
	}

	return filtered
}
