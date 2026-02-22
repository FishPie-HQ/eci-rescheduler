# Kubernetes 组件详解

## 一、Kubernetes 整体架构

Kubernetes（简称 K8s）是一个容器编排平台，其架构分为两大部分：**控制平面（Control Plane）** 和 **工作节点（Worker Node）**。

---

## 二、控制平面组件（Control Plane）

控制平面负责集群的全局决策（如调度）以及检测和响应集群事件。

### 1. kube-apiserver

- **作用**：Kubernetes API 的前端入口，所有组件之间的通信都通过它完成
- **工作原理**：
  - 接收 RESTful 请求（kubectl、其他组件、外部客户端）
  - 对请求进行认证（Authentication）、授权（Authorization）、准入控制（Admission Control）
  - 将资源对象的状态持久化到 etcd
- **价值**：统一的通信枢纽，确保安全性和一致性

### 2. etcd

- **作用**：分布式键值存储，保存集群的所有配置数据和状态信息
- **工作原理**：
  - 使用 Raft 一致性算法保证数据在多节点间的强一致性
  - 只有 kube-apiserver 直接与其通信
  - 存储内容包括：Pod 定义、Service 配置、ConfigMap、Secret 等
- **价值**：集群的"唯一真相来源"（Single Source of Truth），丢失 etcd 数据等于丢失整个集群状态

### 3. kube-scheduler

- **作用**：负责将新创建的、尚未分配节点的 Pod 调度到合适的 Node 上
- **工作原理**：
  - **过滤阶段（Filtering）**：排除不满足条件的节点（资源不足、污点不匹配、亲和性不满足等）
  - **打分阶段（Scoring）**：对剩余节点打分，选出最优节点
  - 考虑因素：资源请求/限制、节点亲和性、Pod 反亲和性、数据局部性等
- **价值**：智能资源分配，最大化集群利用率

### 4. kube-controller-manager

- **作用**：运行各种控制器，通过控制循环（Control Loop）将集群的实际状态调整为期望状态
- **核心控制器**：
  - **Deployment Controller**：管理 ReplicaSet 的创建与更新
  - **ReplicaSet Controller**：确保 Pod 副本数符合预期
  - **Node Controller**：监控节点健康状态
  - **Job Controller**：管理一次性任务
  - **ServiceAccount Controller**：为命名空间创建默认服务账号
- **工作原理**：持续 Watch apiserver，检测实际状态与期望状态的差异，执行调谐（Reconciliation）
- **价值**：自动化运维的核心，实现"声明式管理"

### 5. cloud-controller-manager

- **作用**：将 Kubernetes 与特定云厂商（AWS、GCP、Azure 等）的 API 对接
- **工作原理**：处理与云平台相关的逻辑，如负载均衡器的创建、存储卷的挂载、节点的注册
- **价值**：解耦云厂商逻辑，使核心代码保持通用

---

## 三、工作节点组件（Worker Node）

每个工作节点上运行以下组件，负责维护 Pod 并提供运行时环境。

### 1. kubelet

- **作用**：节点上的"代理人"，确保容器在 Pod 中正常运行
- **工作原理**：
  - 从 apiserver 获取 PodSpec（Pod 规格定义）
  - 调用容器运行时（通过 CRI 接口）创建/销毁容器
  - 定期执行健康检查（Liveness Probe、Readiness Probe、Startup Probe）
  - 向 apiserver 汇报节点和 Pod 的状态
- **价值**：节点级别的生命周期管理者

### 2. kube-proxy

- **作用**：维护节点上的网络规则，实现 Service 的网络抽象
- **工作原理**：
  - **iptables 模式**：为每个 Service 创建 iptables 规则，做 DNAT 转发
  - **IPVS 模式**：使用 Linux 内核 IPVS 模块，性能更优，支持更多负载均衡算法（轮询、最少连接、哈希等）
  - 监听 apiserver 中 Service 和 Endpoint 的变化，动态更新规则
- **价值**：让客户端通过虚拟 IP（ClusterIP）透明地访问后端 Pod 集合

### 3. 容器运行时（Container Runtime）

- **作用**：实际运行容器的底层软件
- **常见实现**：containerd、CRI-O
- **工作原理**：通过 CRI（Container Runtime Interface）与 kubelet 交互，管理容器镜像的拉取和容器的生命周期
- **价值**：可插拔的运行时设计，不绑定任何特定实现

---

## 四、附加组件（Add-ons）

| 组件 | 作用 |
|---|---|
| **CoreDNS** | 集群内 DNS 服务，将 Service 名称解析为 ClusterIP |
| **Ingress Controller** | 管理集群外部流量的 HTTP/HTTPS 路由（如 Nginx Ingress） |
| **Metrics Server** | 收集资源使用数据，支撑 HPA 自动扩缩容 |
| **Dashboard** | Web 可视化管理界面 |
| **CNI 插件** | 提供 Pod 网络互通能力（如 Calico、Flannel、Cilium） |

---

## 五、请求流转示例

以创建一个 Deployment 为例：

```
kubectl apply -f deployment.yaml
        │
        ▼
  ┌─────────────┐
  │ kube-apiserver │  ← 认证、授权、准入控制
  └──────┬────────┘
         │ 写入
         ▼
     ┌───────┐
     │ etcd  │  ← 持久化 Deployment 对象
     └───────┘
         │ watch 通知
         ▼
  ┌──────────────────────┐
  │ controller-manager   │  ← Deployment Controller 创建 ReplicaSet
  │ (Deployment Controller)│     ReplicaSet Controller 创建 Pod
  └──────────┬───────────┘
             │ 未调度的 Pod
             ▼
    ┌────────────────┐
    │ kube-scheduler │  ← 选择最优节点，绑定 Pod 到 Node
    └───────┬────────┘
            │ 调度结果写入 apiserver
            ▼
      ┌──────────┐
      │ kubelet  │  ← 在目标节点拉取镜像、启动容器
      └──────────┘
```

---

## 六、核心设计理念

1. **声明式 API**：用户描述"期望状态"，系统自动调谐至目标状态
2. **控制循环（Reconciliation Loop）**：不断对比实际状态与期望状态，自动修复偏差
3. **松耦合**：各组件通过 apiserver 通信，互不直接依赖
4. **可扩展性**：CRI、CNI、CSI 等接口允许插件化扩展

这套架构使 Kubernetes 具备了**自愈能力、弹性伸缩、滚动更新、服务发现**等核心能力，成为云原生时代事实上的基础设施标准。
