# ECI Rescheduler

[![Go Version](https://img.shields.io/badge/Go-1.21+-blue.svg)](https://golang.org)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

ECI Rescheduler 是一个 Kubernetes 控制器，用于自动将运行在 ECI（弹性容器实例）上的 Pod 迁移回 ECS（弹性计算服务）节点，以降低云资源成本。

## 背景

在阿里云 ACK 混合部署场景中，当 ECS 节点资源不足时，Pod 会被调度到 ECI 虚拟节点。但是，当 ECS 资源恢复空闲后，已运行在 ECI 上的 Pod 不会自动迁移回 ECS，导致持续产生 ECI 按量付费成本。

ECI Rescheduler 通过周期性检测 ECI 上的 Pod，当 ECS 节点有足够资源时（可设置预留资源缓冲），控制副本数，先 running 后 kill，安全地将 Pod 迁移回 ECS 节点。

## 特性

-  **自动迁移**：周期性检查 ECI Pod，自动迁移到 ECS 节点
-  **安全迁移**：先创建新 Pod，确认 Running 后再删除旧 Pod（受 [Koordinator Descheduler](https://help.aliyun.com/zh/ack/ack-managed-and-ack-dedicated/user-guide/koordinator-descheduler-and-kubernetes-descheduler?spm=5176.28197678_451203520.console-base_help.dexternal.5ac76446D2xFqz&scm=20140722.S_help%40%40%E6%96%87%E6%A1%A3%40%402807770.S_BB1%40bl%2BBB2%40bl%2BRQW%40ag0%2Bos0.ID_2807770-RL_KoordinatorDescheduler-LOC_console~UND~help-OR_ser-PAR1_213e056217654253885103899ef88b-V_4-P0_0-P1_0) 功能启发）
-  **PDB 支持**：尊重 PodDisruptionBudget，确保服务可用性
-  **多工作负载支持**：支持 Deployment 和 StatefulSet
-  **节点池支持**：支持指定优先迁移的目标节点池
-  **并发控制**：支持全局和 Namespace 级别的并发限制
-  **冷却机制**：避免频繁迁移同一工作负载
-  **高可用**：支持多副本部署，通过 Leader Election 保证一致性
-  **可观测性**：Prometheus 指标、结构化 JSON 日志、Web UI 仪表板
-  **配置热加载**：支持配置文件动态更新

### 应用场景
```
# 🐟场景 1：持续高负载 + 资源碎片化
T0: 16 Pod 在 ECS（资源满载）
T1: 负载激增 → HPA 扩容到 40 Pod
    - 24 个新 Pod 调度到 ECI（ECS 资源不足）
T2: 业务指标持续高位，不触发缩容
    - 但这时 ECS 可能有资源空闲（某些 Pod 实际使用率低）
    - ECI Pod 继续运行，持续产生费用
T3: 24 小时后 ECI 费用可能已经超过包年包月 ECS

# 🐟场景 2：资源释放后无法回收
T0: 40 Pod（16 ECS + 24 ECI），业务高峰
T1: 某个 ECS 节点上有其他应用下线，释放了大量资源
T2: 你的 ECI Pod 本可以迁移到这个节点
T3: 但因为业务指标仍然高，HPA 不触发缩容
    - ResourcePolicy 只在创建新 Pod 时生效
    - 已有的 ECI Pod 不会迁移
    
# 🐟场景 3：滚动更新后的问题
T0: 应用更新，触发 Rolling Update
T1: 新 Pod 创建时遵循 ResourcePolicy 优先 ECS
T2: 但如果当时 ECS 资源紧张，新 Pod 可能仍然调度到 ECI
T3: 更新完成后，ECS 资源可能已经空闲（旧 Pod 删除了）
    - 但刚创建的 ECI Pod 不会重新调度
```

## 架构

![img.png](images/架构.png)

## 迁移流程

### Deployment Pod 迁移

```
1. 检查 Deployment 状态（确认可用）
          ↓
2. 检查 PDB（等待允许中断）
          ↓
3. 增加 Deployment 副本数 +1
          ↓
4. 等待新 Pod 在 ECS 上就绪
          ↓
5. 验证新 Pod 确实在 ECS 节点
          ↓
6. 删除旧的 ECI Pod
          ↓
7. 恢复 Deployment 原始副本数
```

### StatefulSet Pod 迁移

```
1. 检查 StatefulSet 状态（确认可用）
          ↓
2. 检查 PDB（等待允许中断）
          ↓
3. 删除 ECI Pod（StatefulSet 自动重建）
          ↓
4. 等待新 Pod 就绪并验证在 ECS 节点
```

## 快速开始

### 环境要求

- Go 1.21+
- Make
- Docker 17.05+
- kubectl（配置好集群访问）

### 部署使用

#### 1. 修改配置

编辑 `deploy/configmap.yaml`，根据实际需求修改配置，参考示例本仓库 `config.yaml`：

```yaml
targets:
  - namespace: <your-namespace>
    deployments:
      - <your-deployment-1>
      - <your-deployment-2>
    statefulSets:
      - <your-statefulset-1>
```

#### 3. 构建并推送镜像

```bash
# 设置镜像仓库地址
export REGISTRY=<your-registry.com>/<your-namespace>

# 构建并推送镜像
make docker-build-push
```

#### 4. 更新 Deployment 镜像地址

编辑 `deploy/deployment.yaml`，更新镜像地址：

```yaml
image: <your-registry.com>/<your-namespace>/eci-rescheduler:latest
```

#### 5. 部署到集群

手动部署：

```bash
# 根据根据实际需求更改文件内信息
kubectl apply -f deploy/rbac.yaml
kubectl apply -f deploy/configmap.yaml
kubectl apply -f deploy/deployment.yaml
```

### 验证部署

```bash
# 检查 Pod 状态
kubectl get pods -n <部署命名空间>

# 查看日志
kubectl logs -f -n <部署命名空间> -l app.kubernetes.io/name=eci-rescheduler

# 访问 Web UI（需要 port-forward）
kubectl port-forward -n <部署命名空间> svc/eci-rescheduler 8082:8082
# 然后访问 http://localhost:8082
# 或是设置 Ingress，或是 nginx 配置项中 proxy pass <svc:8082>
```

## 配置说明



### 配置项说明

| 配置项 | 类型 | 默认值 | 说明 |
|--------|------|--------|------|
| `global.checkInterval` | Duration | 5m | 检查周期 |
| `global.dryRun` | bool | false | 干跑模式，只检查不执行迁移 |
| `global.logLevel` | string | info | 日志级别 |
| `migration.podReadyTimeout` | Duration | 5m | 等待新 Pod 就绪的超时时间 |
| `migration.cooldownPeriod` | Duration | 10m | 同一工作负载两次迁移的最小间隔 |
| `migration.maxConcurrent` | int | 3 | 全局最大并发迁移数 |
| `migration.minPodAge` | Duration | 30m | Pod 最小运行时间，小于此值不参与迁移 |
| `migration.respectPDB` | bool | true | 是否检查 PodDisruptionBudget |
| `migration.preferredNodePools` | []string | [] | 优先迁移到的节点池列表 |

## 监控

### Prometheus 指标

| 指标名称 | 类型 | 说明 |
|---------|------|------|
| `eci_rescheduler_eci_pods_total` | Gauge | ECI 上的 Pod 总数 |
| `eci_rescheduler_migration_candidates` | Gauge | 可迁移的候选 Pod 数 |
| `eci_rescheduler_migration_total` | Counter | 迁移操作总数 |
| `eci_rescheduler_migration_duration_seconds` | Histogram | 迁移耗时分布 |
| `eci_rescheduler_ecs_available_cpu_millicores` | Gauge | ECS 节点可用 CPU |
| `eci_rescheduler_ecs_available_memory_bytes` | Gauge | ECS 节点可用内存 |
| `eci_rescheduler_check_duration_seconds` | Histogram | 检查周期耗时 |
| `eci_rescheduler_leader_status` | Gauge | Leader 状态 |

### Grafana Dashboard

可以使用以下 PromQL 查询创建 Grafana 仪表板：

```promql
# ECI Pod 数量趋势
sum(eci_rescheduler_eci_pods_total) by (namespace)

# 迁移成功率
sum(rate(eci_rescheduler_migration_total{status="succeeded"}[1h])) / 
sum(rate(eci_rescheduler_migration_total[1h]))

# 平均迁移耗时
histogram_quantile(0.95, sum(rate(eci_rescheduler_migration_duration_seconds_bucket[1h])) by (le))

# ECS 可用资源
sum(eci_rescheduler_ecs_available_cpu_millicores) / 1000
sum(eci_rescheduler_ecs_available_memory_bytes) / 1024 / 1024 / 1024
```


## Web UI

ECI Rescheduler 提供了一个简单的 Web UI 用于查看迁移状态。


Web UI 功能：
- 查看当前 ECI 上的 Pod 列表
- 查看 ECS 节点资源状态
- 查看活跃迁移和迁移历史
- 查看当前配置

![img.png](images/web%20页面.png)



## 常见问题

### Q: 迁移后 Pod 还是被调度到了 ECI？

A: 这可能是因为 ECS 节点资源在迁移过程中被其他 Pod 占用。ECI Rescheduler 会检测这种情况并自动回滚，避免无效迁移。建议：
1. 增加 `resourceBuffer` 配置，预留更多资源
2. 检查节点上是否有其他高优先级的 Pod 调度
3. 检查 nodeselector

### Q: 为什么某些 Pod 没有被迁移？

A: 可能的原因：
1. Pod 运行时间小于 `minPodAge`
2. Pod 带有排除标签或注解
3. 正在冷却期内
4. 达到并发迁移限制
5. ECS 节点资源不足
6. PDB 不允许中断

可以通过查看日志了解详细原因：

```bash
kubectl logs -n <部署命名空间> -l app.kubernetes.io/name=eci-rescheduler | grep "Cannot migrate"
```

### Q: 如何临时排除某个 Pod？

A: 给 Pod 添加排除注解：

```bash
kubectl annotate pod <pod-name> eci-rescheduler/skip=true -n <命名空间>
```

或给工作负载添加标签：

```bash
kubectl label deployment <deployment-name> eci-rescheduler/exclude=true -n <命名空间>
```

### Q: 如何在不重启的情况下更新配置？

A: 直接更新 ConfigMap，控制器会自动检测并重新加载：

```bash
kubectl edit configmap -n eci-rescheduler-system eci-rescheduler-config
```


## 相关链接

- [Koordinator Descheduler与Kubernetes Descheduler的对比说明](https://help.aliyun.com/zh/ack/ack-managed-and-ack-dedicated/user-guide/koordinator-descheduler-and-kubernetes-descheduler?spm=5176.28197678_451203520.console-base_help.dexternal.5ac76446D2xFqz&scm=20140722.S_help%40%40%E6%96%87%E6%A1%A3%40%402807770.S_BB1%40bl%2BBB2%40bl%2BRQW%40ag0%2Bos0.ID_2807770-RL_KoordinatorDescheduler-LOC_console~UND~help-OR_ser-PAR1_213e056217654253885103899ef88b-V_4-P0_0-P1_0)
- [Kubernetes 调度器](https://kubernetes.io/docs/concepts/scheduling-eviction/kube-scheduler/)
