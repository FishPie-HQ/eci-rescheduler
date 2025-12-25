package config

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"go.uber.org/zap"
	"gopkg.in/yaml.v3"
)

// ReschedulerConfig 主配置结构
type ReschedulerConfig struct {
	APIVersion    string              `yaml:"apiVersion"`
	Kind          string              `yaml:"kind"`
	Global        GlobalConfig        `yaml:"global"`
	Nodes         NodesConfig         `yaml:"nodes"`
	Migration     MigrationConfig     `yaml:"migration"`
	Targets       []TargetConfig      `yaml:"targets"`
	Exclusions    ExclusionsConfig    `yaml:"exclusions"`
	Observability ObservabilityConfig `yaml:"observability"`
}

// GlobalConfig 全局配置
type GlobalConfig struct {
	CheckInterval time.Duration `yaml:"checkInterval"`
	DryRun        bool          `yaml:"dryRun"`
	LogLevel      string        `yaml:"logLevel"`
}

// NodesConfig 节点配置
type NodesConfig struct {
	ECINodeSelector map[string]string `yaml:"eciNodeSelector"`
	ECSNodeSelector map[string]string `yaml:"ecsNodeSelector"`
	NodePoolLabels  []string          `yaml:"nodePoolLabels"` // 用于指定节点池的标签键
	ResourceBuffer  ResourceBuffer    `yaml:"resourceBuffer"`
}

// ResourceBuffer 资源缓冲配置
type ResourceBuffer struct {
	CPU    string `yaml:"cpu"`
	Memory string `yaml:"memory"`
}

// MigrationConfig 迁移配置
type MigrationConfig struct {
	PodReadyTimeout           time.Duration `yaml:"podReadyTimeout"`
	CooldownPeriod            time.Duration `yaml:"cooldownPeriod"`
	MaxConcurrent             int           `yaml:"maxConcurrent"`
	MaxConcurrentPerNamespace int           `yaml:"maxConcurrentPerNamespace"`
	MinPodAge                 time.Duration `yaml:"minPodAge"`
	RetryInterval             time.Duration `yaml:"retryInterval"`
	MaxRetries                int           `yaml:"maxRetries"`
	RespectPDB                bool          `yaml:"respectPDB"`
	PDBWaitTimeout            time.Duration `yaml:"pdbWaitTimeout"`
	EnableStatefulSetSupport  bool          `yaml:"enableStatefulSetSupport"`
	PreferredNodePools        []string      `yaml:"preferredNodePools"` // 优先迁移到的节点池
}

// TargetConfig 目标配置
type TargetConfig struct {
	Namespace     string            `yaml:"namespace"`
	Deployments   []string          `yaml:"deployments"`
	StatefulSets  []string          `yaml:"statefulSets"`
	LabelSelector map[string]string `yaml:"labelSelector"`
}

// ExclusionsConfig 排除配置
type ExclusionsConfig struct {
	Namespaces     []string          `yaml:"namespaces"`
	PodLabels      map[string]string `yaml:"podLabels"`
	PodAnnotations map[string]string `yaml:"podAnnotations"`
}

// ObservabilityConfig 可观测性配置
type ObservabilityConfig struct {
	MetricsEnabled bool `yaml:"metricsEnabled"`
	MetricsPort    int  `yaml:"metricsPort"`
	EventsEnabled  bool `yaml:"eventsEnabled"`
	WebUIEnabled   bool `yaml:"webUIEnabled"`
	WebUIPort      int  `yaml:"webUIPort"`
}

// ConfigManager 配置管理器
type ConfigManager struct {
	configPath string
	config     *ReschedulerConfig
	mu         sync.RWMutex
	logger     *zap.Logger
	onChange   []func(*ReschedulerConfig)
}

// NewConfigManager 创建配置管理器
func NewConfigManager(configPath string, logger *zap.Logger) (*ConfigManager, error) {
	cm := &ConfigManager{
		configPath: configPath,
		logger:     logger,
		onChange:   make([]func(*ReschedulerConfig), 0),
	}

	if err := cm.loadConfig(); err != nil {
		return nil, err
	}

	return cm, nil
}

// loadConfig 加载配置文件
func (cm *ConfigManager) loadConfig() error {
	data, err := os.ReadFile(cm.configPath)
	if err != nil {
		return fmt.Errorf("failed to read config file: %w", err)
	}

	var config ReschedulerConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("failed to parse config file: %w", err)
	}

	// 设置默认值
	cm.setDefaults(&config)

	// 验证配置
	if err := cm.validateConfig(&config); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	cm.mu.Lock()
	cm.config = &config
	cm.mu.Unlock()

	cm.logger.Info("Configuration loaded successfully",
		zap.String("path", cm.configPath),
		zap.Duration("checkInterval", config.Global.CheckInterval),
		zap.Bool("dryRun", config.Global.DryRun),
	)

	return nil
}

// setDefaults 设置默认值
func (cm *ConfigManager) setDefaults(config *ReschedulerConfig) {
	if config.Global.CheckInterval == 0 {
		config.Global.CheckInterval = 5 * time.Minute
	}
	if config.Global.LogLevel == "" {
		config.Global.LogLevel = "info"
	}

	if config.Nodes.ECINodeSelector == nil {
		config.Nodes.ECINodeSelector = map[string]string{"type": "virtual-kubelet"}
	}
	if config.Nodes.ResourceBuffer.CPU == "" {
		config.Nodes.ResourceBuffer.CPU = "500m"
	}
	if config.Nodes.ResourceBuffer.Memory == "" {
		config.Nodes.ResourceBuffer.Memory = "512Mi"
	}

	if config.Migration.PodReadyTimeout == 0 {
		config.Migration.PodReadyTimeout = 5 * time.Minute
	}
	if config.Migration.CooldownPeriod == 0 {
		config.Migration.CooldownPeriod = 10 * time.Minute
	}
	if config.Migration.MaxConcurrent == 0 {
		config.Migration.MaxConcurrent = 3
	}
	if config.Migration.MaxConcurrentPerNamespace == 0 {
		config.Migration.MaxConcurrentPerNamespace = 2
	}
	if config.Migration.MinPodAge == 0 {
		config.Migration.MinPodAge = 30 * time.Minute
	}
	if config.Migration.RetryInterval == 0 {
		config.Migration.RetryInterval = 15 * time.Minute
	}
	if config.Migration.MaxRetries == 0 {
		config.Migration.MaxRetries = 3
	}
	if config.Migration.PDBWaitTimeout == 0 {
		config.Migration.PDBWaitTimeout = 5 * time.Minute
	}

	if config.Observability.MetricsPort == 0 {
		config.Observability.MetricsPort = 8080
	}
	if config.Observability.WebUIPort == 0 {
		config.Observability.WebUIPort = 8081
	}
}

// validateConfig 验证配置
func (cm *ConfigManager) validateConfig(config *ReschedulerConfig) error {
	if config.Global.CheckInterval < time.Minute {
		return fmt.Errorf("checkInterval must be at least 1 minute")
	}

	if config.Migration.MaxConcurrent < 1 {
		return fmt.Errorf("maxConcurrent must be at least 1")
	}

	if len(config.Targets) == 0 {
		return fmt.Errorf("at least one target must be specified")
	}

	for i, target := range config.Targets {
		if target.Namespace == "" {
			return fmt.Errorf("target[%d]: namespace is required", i)
		}
	}

	return nil
}

// GetConfig 获取当前配置
func (cm *ConfigManager) GetConfig() *ReschedulerConfig {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.config
}

// OnChange 注册配置变更回调
func (cm *ConfigManager) OnChange(fn func(*ReschedulerConfig)) {
	cm.mu.Lock()
	cm.onChange = append(cm.onChange, fn)
	cm.mu.Unlock()
}

// WatchConfig 监听配置文件变化
func (cm *ConfigManager) WatchConfig() error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}

	go func() {
		defer watcher.Close()
		for {
			select {
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				if event.Op&fsnotify.Write == fsnotify.Write {
					cm.logger.Info("Config file changed, reloading...",
						zap.String("path", cm.configPath))

					if err := cm.loadConfig(); err != nil {
						cm.logger.Error("Failed to reload config",
							zap.Error(err))
					} else {
						// 通知所有监听器
						cm.mu.RLock()
						config := cm.config
						callbacks := cm.onChange
						cm.mu.RUnlock()

						for _, fn := range callbacks {
							fn(config)
						}
					}
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				cm.logger.Error("Config watcher error", zap.Error(err))
			}
		}
	}()

	return watcher.Add(cm.configPath)
}
