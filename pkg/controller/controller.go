package controller

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	"github.com/eci-rescheduler/pkg/collector"
	"github.com/eci-rescheduler/pkg/config"
	"github.com/eci-rescheduler/pkg/metrics"
	"github.com/eci-rescheduler/pkg/migrator"
	"github.com/eci-rescheduler/pkg/scheduler"
	"github.com/eci-rescheduler/pkg/web"
)

// Controller 控制器
type Controller struct {
	client        kubernetes.Interface
	configManager *config.ConfigManager
	podCollector  *collector.PodCollector
	nodeCollector *collector.NodeCollector
	scheduler     *scheduler.Scheduler
	migrator      *migrator.Migrator
	metrics       *metrics.Metrics
	webServer     *web.Server
	logger        *zap.Logger

	// 缓存数据
	mu       sync.RWMutex
	eciPods  []*collector.PodInfo
	ecsNodes []*collector.NodeInfo

	// 控制
	stopCh   chan struct{}
	isLeader bool
}

// Options 控制器选项
type Options struct {
	ConfigPath     string
	KubeConfig     string
	LeaderElect    bool
	LeaderLockName string
	LeaderLockNS   string
	MetricsAddr    string
	HealthAddr     string
}

// NewController 创建控制器
func NewController(opts Options) (*Controller, error) {
	// 创建日志记录器
	logger := createLogger("info")

	// 加载配置
	configManager, err := config.NewConfigManager(opts.ConfigPath, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	cfg := configManager.GetConfig()

	// 更新日志级别
	logger = createLogger(cfg.Global.LogLevel)

	// 创建 Kubernetes 客户端
	client, err := createKubeClient(opts.KubeConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	// 创建指标收集器
	metricsCollector := metrics.NewMetrics()

	// 创建各组件
	podCollector := collector.NewPodCollector(client, cfg, logger)
	nodeCollector := collector.NewNodeCollector(client, cfg, logger)
	sched := scheduler.NewScheduler(cfg, logger)
	mig := migrator.NewMigrator(client, cfg, logger)

	c := &Controller{
		client:        client,
		configManager: configManager,
		podCollector:  podCollector,
		nodeCollector: nodeCollector,
		scheduler:     sched,
		migrator:      mig,
		metrics:       metricsCollector,
		logger:        logger,
		stopCh:        make(chan struct{}),
	}

	// 创建 Web 服务器
	if cfg.Observability.WebUIEnabled {
		c.webServer = web.NewServer(cfg.Observability.WebUIPort, logger, c)
	}

	// 配置热加载回调
	configManager.OnChange(func(newCfg *config.ReschedulerConfig) {
		c.logger.Info("Configuration changed, updating components")
		c.podCollector.UpdateConfig(newCfg)
		c.nodeCollector.UpdateConfig(newCfg)
		c.scheduler.UpdateConfig(newCfg)
		c.migrator.UpdateConfig(newCfg)
	})

	return c, nil
}

// Run 运行控制器
func (c *Controller) Run(opts Options) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 处理信号
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		c.logger.Info("Received signal, shutting down",
			zap.String("signal", sig.String()))
		cancel()
		close(c.stopCh)
	}()

	// 启动指标服务
	if c.configManager.GetConfig().Observability.MetricsEnabled {
		go c.startMetricsServer(opts.MetricsAddr)
	}

	// 启动健康检查服务
	go c.startHealthServer(opts.HealthAddr)

	// 启动 Web UI
	if c.webServer != nil {
		if err := c.webServer.Start(); err != nil {
			c.logger.Error("Failed to start web server", zap.Error(err))
		}
	}

	// 启动配置文件监听
	if err := c.configManager.WatchConfig(); err != nil {
		c.logger.Warn("Failed to watch config file", zap.Error(err))
	}

	// Leader Election
	if opts.LeaderElect {
		return c.runWithLeaderElection(ctx, opts)
	}

	return c.runLoop(ctx)
}

// runWithLeaderElection 带 Leader Election 运行
func (c *Controller) runWithLeaderElection(ctx context.Context, opts Options) error {
	id, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("failed to get hostname: %w", err)
	}

	lock := &resourcelock.LeaseLock{
		LeaseMeta: metav1.ObjectMeta{
			Name:      opts.LeaderLockName,
			Namespace: opts.LeaderLockNS,
		},
		Client: c.client.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{
			Identity: id,
		},
	}

	leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
		Lock:            lock,
		ReleaseOnCancel: true,
		LeaseDuration:   15 * time.Second,
		RenewDeadline:   10 * time.Second,
		RetryPeriod:     2 * time.Second,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(ctx context.Context) {
				c.logger.Info("Started leading")
				c.isLeader = true
				c.metrics.SetLeaderStatus(true)
				if err := c.runLoop(ctx); err != nil {
					c.logger.Error("Run loop error", zap.Error(err))
				}
			},
			OnStoppedLeading: func() {
				c.logger.Info("Stopped leading")
				c.isLeader = false
				c.metrics.SetLeaderStatus(false)
			},
			OnNewLeader: func(identity string) {
				if identity != id {
					c.logger.Info("New leader elected",
						zap.String("leader", identity))
				}
			},
		},
	})

	return nil
}

// runLoop 主循环
func (c *Controller) runLoop(ctx context.Context) error {
	cfg := c.configManager.GetConfig()
	ticker := time.NewTicker(cfg.Global.CheckInterval)
	defer ticker.Stop()

	// 立即执行一次
	c.reconcile(ctx)

	for {
		select {
		case <-ctx.Done():
			c.logger.Info("Context cancelled, stopping run loop")
			return nil
		case <-c.stopCh:
			c.logger.Info("Stop channel closed, stopping run loop")
			return nil
		case <-ticker.C:
			c.reconcile(ctx)
		}
	}
}

// reconcile 调和逻辑
func (c *Controller) reconcile(ctx context.Context) {
	startTime := time.Now()
	c.logger.Info("Starting reconcile cycle")

	// 1. 采集 ECI Pods
	eciPods, err := c.podCollector.CollectECIPods(ctx)
	if err != nil {
		c.logger.Error("Failed to collect ECI pods", zap.Error(err))
		c.metrics.RecordCheckError("pod_collection")
		return
	}

	// 更新缓存
	c.mu.Lock()
	c.eciPods = eciPods
	c.mu.Unlock()

	// 更新指标
	podsByNS := make(map[string]int)
	for _, pod := range eciPods {
		podsByNS[pod.Namespace]++
	}
	for ns, count := range podsByNS {
		c.metrics.RecordECIPods(ns, count)
	}

	if len(eciPods) == 0 {
		c.logger.Info("No ECI pods to migrate")
		c.metrics.RecordCheckDuration(time.Since(startTime).Seconds())
		return
	}

	// 2. 采集 ECS 节点
	ecsNodes, err := c.nodeCollector.CollectECSNodes(ctx)
	if err != nil {
		c.logger.Error("Failed to collect ECS nodes", zap.Error(err))
		c.metrics.RecordCheckError("node_collection")
		return
	}

	// 更新缓存
	c.mu.Lock()
	c.ecsNodes = ecsNodes
	c.mu.Unlock()

	// 更新指标
	c.metrics.RecordECSNodeCount(len(ecsNodes))
	for _, node := range ecsNodes {
		c.metrics.RecordECSNode(node.Name, node.AvailableCPU, node.AvailableMemory)
	}

	if len(ecsNodes) == 0 {
		c.logger.Warn("No available ECS nodes")
		return
	}

	// 3. 检查每个 ECI Pod 是否可以迁移
	candidatesByNS := make(map[string]int)
	for _, pod := range eciPods {
		// 检查是否可以开始新的迁移
		canMigrate, reason := c.migrator.CanMigrate(pod)
		if !canMigrate {
			c.logger.Debug("Cannot migrate pod",
				zap.String("pod", pod.Name),
				zap.String("reason", reason))
			continue
		}

		// 按优先节点池过滤（如果配置了）
		targetNodes := ecsNodes
		cfg := c.configManager.GetConfig()
		if len(cfg.Migration.PreferredNodePools) > 0 {
			filtered := c.scheduler.FilterNodesByPool(ecsNodes, cfg.Migration.PreferredNodePools)
			if len(filtered) > 0 {
				targetNodes = filtered
			}
		}

		// 检查调度可行性
		result := c.scheduler.CanScheduleToECS(pod, targetNodes)
		if !result.CanSchedule {
			c.logger.Debug("Pod cannot be scheduled to ECS",
				zap.String("pod", pod.Name),
				zap.String("reason", result.Reason))
			continue
		}

		candidatesByNS[pod.Namespace]++

		c.logger.Info("Found migration candidate",
			zap.String("namespace", pod.Namespace),
			zap.String("pod", pod.Name),
			zap.String("targetNode", result.TargetNode.Name),
			zap.Int("score", result.Score))

		// 4. 执行迁移
		record, err := c.migrator.Migrate(ctx, pod, result.TargetNode)
		if err != nil {
			c.logger.Error("Migration failed",
				zap.String("pod", pod.Name),
				zap.Error(err))
			c.metrics.RecordMigration(pod.Namespace, "failed", record.Duration.Seconds())
		} else {
			c.metrics.RecordMigration(pod.Namespace, "succeeded", record.Duration.Seconds())
		}

		// 重新采集节点资源（因为资源分配可能已变化）
		ecsNodes, _ = c.nodeCollector.CollectECSNodes(ctx)
		c.mu.Lock()
		c.ecsNodes = ecsNodes
		c.mu.Unlock()
	}

	// 更新候选指标
	for ns, count := range candidatesByNS {
		c.metrics.RecordMigrationCandidates(ns, count)
	}

	duration := time.Since(startTime)
	c.metrics.RecordCheckDuration(duration.Seconds())
	c.logger.Info("Reconcile cycle completed",
		zap.Duration("duration", duration))
}

// startMetricsServer 启动指标服务
func (c *Controller) startMetricsServer(addr string) {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())

	server := &http.Server{
		Addr:    addr,
		Handler: mux,
	}

	c.logger.Info("Starting metrics server",
		zap.String("addr", addr))

	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		c.logger.Error("Metrics server error", zap.Error(err))
	}
}

// startHealthServer 启动健康检查服务
func (c *Controller) startHealthServer(addr string) {
	mux := http.NewServeMux()

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		// 检查是否可以访问 API Server
		_, err := c.client.Discovery().ServerVersion()
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("not ready"))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	server := &http.Server{
		Addr:    addr,
		Handler: mux,
	}

	c.logger.Info("Starting health server",
		zap.String("addr", addr))

	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		c.logger.Error("Health server error", zap.Error(err))
	}
}

// DataProvider 接口实现
func (c *Controller) GetECIPods() []*collector.PodInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.eciPods
}

func (c *Controller) GetECSNodes() []*collector.NodeInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ecsNodes
}

func (c *Controller) GetMigrationHistory() []*migrator.MigrationRecord {
	return c.migrator.GetHistory()
}

func (c *Controller) GetActiveMigrations() []*migrator.MigrationRecord {
	return c.migrator.GetActiveMigrations()
}

func (c *Controller) GetStats() map[string]interface{} {
	stats := c.migrator.GetStats()
	stats["isLeader"] = c.isLeader
	return stats
}

func (c *Controller) GetConfig() *config.ReschedulerConfig {
	return c.configManager.GetConfig()
}

// createKubeClient 创建 Kubernetes 客户端
func createKubeClient(kubeconfig string) (kubernetes.Interface, error) {
	var cfg *rest.Config
	var err error

	if kubeconfig != "" {
		cfg, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	} else {
		cfg, err = rest.InClusterConfig()
	}

	if err != nil {
		return nil, err
	}

	return kubernetes.NewForConfig(cfg)
}

// createLogger 创建日志记录器
func createLogger(level string) *zap.Logger {
	var zapLevel zapcore.Level
	switch level {
	case "debug":
		zapLevel = zapcore.DebugLevel
	case "info":
		zapLevel = zapcore.InfoLevel
	case "warn":
		zapLevel = zapcore.WarnLevel
	case "error":
		zapLevel = zapcore.ErrorLevel
	default:
		zapLevel = zapcore.InfoLevel
	}

	config := zap.Config{
		Level:       zap.NewAtomicLevelAt(zapLevel),
		Development: false,
		Encoding:    "json",
		EncoderConfig: zapcore.EncoderConfig{
			TimeKey:        "ts",
			LevelKey:       "level",
			NameKey:        "logger",
			CallerKey:      "caller",
			FunctionKey:    zapcore.OmitKey,
			MessageKey:     "msg",
			StacktraceKey:  "stacktrace",
			LineEnding:     zapcore.DefaultLineEnding,
			EncodeLevel:    zapcore.LowercaseLevelEncoder,
			EncodeTime:     zapcore.ISO8601TimeEncoder,
			EncodeDuration: zapcore.SecondsDurationEncoder,
			EncodeCaller:   zapcore.ShortCallerEncoder,
		},
		OutputPaths:      []string{"stdout"},
		ErrorOutputPaths: []string{"stderr"},
	}

	logger, _ := config.Build()
	return logger
}
