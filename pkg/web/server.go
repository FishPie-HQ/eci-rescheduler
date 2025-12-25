package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/eci-rescheduler/pkg/collector"
	"github.com/eci-rescheduler/pkg/config"
	"github.com/eci-rescheduler/pkg/migrator"
)

// DataProvider 数据提供接口
type DataProvider interface {
	GetECIPods() []*collector.PodInfo
	GetECSNodes() []*collector.NodeInfo
	GetMigrationHistory() []*migrator.MigrationRecord
	GetActiveMigrations() []*migrator.MigrationRecord
	GetStats() map[string]interface{}
	GetConfig() *config.ReschedulerConfig
}

// Server Web 服务器
type Server struct {
	port     int
	logger   *zap.Logger
	provider DataProvider
	server   *http.Server
}

// NewServer 创建 Web 服务器
func NewServer(port int, logger *zap.Logger, provider DataProvider) *Server {
	return &Server{
		port:     port,
		logger:   logger,
		provider: provider,
	}
}

// Start 启动服务器
func (s *Server) Start() error {
	mux := http.NewServeMux()

	// 静态文件和模板
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/pods", s.handlePods)
	mux.HandleFunc("/api/nodes", s.handleNodes)
	mux.HandleFunc("/api/migrations", s.handleMigrations)
	mux.HandleFunc("/api/stats", s.handleStats)
	mux.HandleFunc("/api/config", s.handleConfig)

	s.server = &http.Server{
		Addr:    fmt.Sprintf(":%d", s.port),
		Handler: mux,
	}

	s.logger.Info("Starting web UI server",
		zap.Int("port", s.port))

	go func() {
		if err := s.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			s.logger.Error("Web server error", zap.Error(err))
		}
	}()

	return nil
}

// Stop 停止服务器
func (s *Server) Stop(ctx context.Context) error {
	if s.server != nil {
		return s.server.Shutdown(ctx)
	}
	return nil
}

// handleIndex 处理首页请求
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	tmpl := template.Must(template.New("index.html").Parse(indexTemplate))

	data := struct {
		Title string
	}{
		Title: "ECI Rescheduler Dashboard",
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.Execute(w, data); err != nil {
		s.logger.Error("Template execution error", zap.Error(err))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// handlePods 处理 Pod 列表请求
func (s *Server) handlePods(w http.ResponseWriter, r *http.Request) {
	pods := s.provider.GetECIPods()

	type PodResponse struct {
		Namespace     string `json:"namespace"`
		Name          string `json:"name"`
		OwnerKind     string `json:"ownerKind"`
		OwnerName     string `json:"ownerName"`
		NodeName      string `json:"nodeName"`
		CPURequest    string `json:"cpuRequest"`
		MemoryRequest string `json:"memoryRequest"`
		RunningTime   string `json:"runningTime"`
		Status        string `json:"status"`
	}

	response := make([]PodResponse, 0, len(pods))
	for _, pod := range pods {
		response = append(response, PodResponse{
			Namespace:     pod.Namespace,
			Name:          pod.Name,
			OwnerKind:     pod.OwnerKind,
			OwnerName:     pod.OwnerName,
			NodeName:      pod.NodeName,
			CPURequest:    fmt.Sprintf("%dm", pod.CPURequest),
			MemoryRequest: formatMemory(pod.MemoryRequest),
			RunningTime:   formatDuration(pod.RunningTime),
			Status:        string(pod.Phase),
		})
	}

	s.writeJSON(w, response)
}

// handleNodes 处理节点列表请求
func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	nodes := s.provider.GetECSNodes()

	type NodeResponse struct {
		Name              string `json:"name"`
		NodePool          string `json:"nodePool"`
		AllocatableCPU    string `json:"allocatableCpu"`
		AllocatableMemory string `json:"allocatableMemory"`
		AvailableCPU      string `json:"availableCpu"`
		AvailableMemory   string `json:"availableMemory"`
		PodCount          int    `json:"podCount"`
		Status            string `json:"status"`
	}

	response := make([]NodeResponse, 0, len(nodes))
	for _, node := range nodes {
		status := "Ready"
		if !node.IsReady {
			status = "NotReady"
		} else if !node.IsSchedulable {
			status = "Unschedulable"
		}

		response = append(response, NodeResponse{
			Name:              node.Name,
			NodePool:          node.NodePool,
			AllocatableCPU:    fmt.Sprintf("%dm", node.AllocatableCPU),
			AllocatableMemory: formatMemory(node.AllocatableMemory),
			AvailableCPU:      fmt.Sprintf("%dm", node.AvailableCPU),
			AvailableMemory:   formatMemory(node.AvailableMemory),
			PodCount:          node.PodCount,
			Status:            status,
		})
	}

	s.writeJSON(w, response)
}

// handleMigrations 处理迁移记录请求
func (s *Server) handleMigrations(w http.ResponseWriter, r *http.Request) {
	active := s.provider.GetActiveMigrations()
	history := s.provider.GetMigrationHistory()

	type MigrationResponse struct {
		ID         string `json:"id"`
		Namespace  string `json:"namespace"`
		PodName    string `json:"podName"`
		OwnerKind  string `json:"ownerKind"`
		OwnerName  string `json:"ownerName"`
		SourceNode string `json:"sourceNode"`
		TargetNode string `json:"targetNode"`
		Status     string `json:"status"`
		StartTime  string `json:"startTime"`
		Duration   string `json:"duration,omitempty"`
		Error      string `json:"error,omitempty"`
	}

	response := struct {
		Active  []MigrationResponse `json:"active"`
		History []MigrationResponse `json:"history"`
	}{
		Active:  make([]MigrationResponse, 0),
		History: make([]MigrationResponse, 0),
	}

	for _, m := range active {
		response.Active = append(response.Active, MigrationResponse{
			ID:         m.ID,
			Namespace:  m.Namespace,
			PodName:    m.PodName,
			OwnerKind:  m.OwnerKind,
			OwnerName:  m.OwnerName,
			SourceNode: m.SourceNode,
			TargetNode: m.TargetNode,
			Status:     string(m.Status),
			StartTime:  m.StartTime.Format(time.RFC3339),
		})
	}

	// 返回最近的 100 条历史记录
	historyLimit := 100
	startIdx := 0
	if len(history) > historyLimit {
		startIdx = len(history) - historyLimit
	}

	for i := len(history) - 1; i >= startIdx; i-- {
		m := history[i]
		response.History = append(response.History, MigrationResponse{
			ID:         m.ID,
			Namespace:  m.Namespace,
			PodName:    m.PodName,
			OwnerKind:  m.OwnerKind,
			OwnerName:  m.OwnerName,
			SourceNode: m.SourceNode,
			TargetNode: m.TargetNode,
			Status:     string(m.Status),
			StartTime:  m.StartTime.Format(time.RFC3339),
			Duration:   formatDuration(m.Duration),
			Error:      m.Error,
		})
	}

	s.writeJSON(w, response)
}

// handleStats 处理统计信息请求
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	stats := s.provider.GetStats()
	s.writeJSON(w, stats)
}

// handleConfig 处理配置请求
func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.provider.GetConfig()

	// 只返回部分配置信息
	response := struct {
		CheckInterval string   `json:"checkInterval"`
		DryRun        bool     `json:"dryRun"`
		MaxConcurrent int      `json:"maxConcurrent"`
		Targets       []string `json:"targets"`
	}{
		CheckInterval: cfg.Global.CheckInterval.String(),
		DryRun:        cfg.Global.DryRun,
		MaxConcurrent: cfg.Migration.MaxConcurrent,
		Targets:       make([]string, 0),
	}

	for _, target := range cfg.Targets {
		response.Targets = append(response.Targets, target.Namespace)
	}

	s.writeJSON(w, response)
}

// writeJSON 写入 JSON 响应
func (s *Server) writeJSON(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(data); err != nil {
		s.logger.Error("JSON encoding error", zap.Error(err))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// formatMemory 格式化内存
func formatMemory(bytes int64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
	)

	switch {
	case bytes >= GB:
		return fmt.Sprintf("%.1fGi", float64(bytes)/float64(GB))
	case bytes >= MB:
		return fmt.Sprintf("%.1fMi", float64(bytes)/float64(MB))
	case bytes >= KB:
		return fmt.Sprintf("%.1fKi", float64(bytes)/float64(KB))
	default:
		return fmt.Sprintf("%dB", bytes)
	}
}

// formatDuration 格式化时长
func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

// indexTemplate HTML 模板
const indexTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>{{.Title}}</title>
    <style>
        * {
            margin: 0;
            padding: 0;
            box-sizing: border-box;
        }
        body {
            font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Oxygen, Ubuntu, sans-serif;
            background: #f5f5f5;
            color: #333;
            line-height: 1.6;
        }
        .container {
            max-width: 1400px;
            margin: 0 auto;
            padding: 20px;
        }
        header {
            background: linear-gradient(135deg, #667eea 0%, #764ba2 100%);
            color: white;
            padding: 30px 20px;
            margin-bottom: 20px;
            border-radius: 8px;
        }
        header h1 {
            font-size: 28px;
            margin-bottom: 10px;
        }
        .stats-grid {
            display: grid;
            grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
            gap: 20px;
            margin-bottom: 30px;
        }
        .stat-card {
            background: white;
            padding: 20px;
            border-radius: 8px;
            box-shadow: 0 2px 4px rgba(0,0,0,0.1);
        }
        .stat-card h3 {
            color: #666;
            font-size: 14px;
            margin-bottom: 10px;
        }
        .stat-card .value {
            font-size: 32px;
            font-weight: bold;
            color: #333;
        }
        .stat-card .value.success { color: #28a745; }
        .stat-card .value.warning { color: #ffc107; }
        .stat-card .value.danger { color: #dc3545; }
        .section {
            background: white;
            border-radius: 8px;
            box-shadow: 0 2px 4px rgba(0,0,0,0.1);
            margin-bottom: 20px;
            overflow: hidden;
        }
        .section-header {
            background: #f8f9fa;
            padding: 15px 20px;
            border-bottom: 1px solid #eee;
        }
        .section-header h2 {
            font-size: 18px;
            color: #333;
        }
        table {
            width: 100%;
            border-collapse: collapse;
        }
        th, td {
            padding: 12px 15px;
            text-align: left;
            border-bottom: 1px solid #eee;
        }
        th {
            background: #f8f9fa;
            font-weight: 600;
            color: #666;
        }
        tr:hover {
            background: #f8f9fa;
        }
        .badge {
            display: inline-block;
            padding: 4px 8px;
            border-radius: 4px;
            font-size: 12px;
            font-weight: 600;
        }
        .badge-success { background: #d4edda; color: #155724; }
        .badge-warning { background: #fff3cd; color: #856404; }
        .badge-danger { background: #f8d7da; color: #721c24; }
        .badge-info { background: #d1ecf1; color: #0c5460; }
        .badge-secondary { background: #e2e3e5; color: #383d41; }
        .tabs {
            display: flex;
            border-bottom: 2px solid #eee;
            padding: 0 20px;
        }
        .tab {
            padding: 15px 20px;
            cursor: pointer;
            border-bottom: 2px solid transparent;
            margin-bottom: -2px;
            color: #666;
        }
        .tab.active {
            color: #667eea;
            border-bottom-color: #667eea;
        }
        .tab-content {
            display: none;
        }
        .tab-content.active {
            display: block;
        }
        .config-item {
            padding: 10px 20px;
            border-bottom: 1px solid #eee;
        }
        .config-item:last-child {
            border-bottom: none;
        }
        .config-item label {
            font-weight: 600;
            color: #666;
            display: inline-block;
            width: 200px;
        }
        .refresh-btn {
            background: #667eea;
            color: white;
            border: none;
            padding: 8px 16px;
            border-radius: 4px;
            cursor: pointer;
            font-size: 14px;
        }
        .refresh-btn:hover {
            background: #5a6fd6;
        }
        .header-actions {
            display: flex;
            align-items: center;
            gap: 10px;
        }
        .auto-refresh {
            color: white;
            font-size: 14px;
        }
        .empty-state {
            padding: 40px;
            text-align: center;
            color: #666;
        }
    </style>
</head>
<body>
    <div class="container">
        <header>
            <div style="display: flex; justify-content: space-between; align-items: center;">
                <div>
                    <h1>🚀 ECI Rescheduler Dashboard</h1>
                    <p>Monitor and manage ECI to ECS pod migrations</p>
                </div>
                <div class="header-actions">
                    <label class="auto-refresh">
                        <input type="checkbox" id="autoRefresh" checked> Auto Refresh (30s)
                    </label>
                    <button class="refresh-btn" onclick="refreshAll()">🔄 Refresh</button>
                </div>
            </div>
        </header>

        <div class="stats-grid">
            <div class="stat-card">
                <h3>ECI Pods</h3>
                <div class="value" id="eciPodsCount">-</div>
            </div>
            <div class="stat-card">
                <h3>Available ECS Nodes</h3>
                <div class="value" id="ecsNodesCount">-</div>
            </div>
            <div class="stat-card">
                <h3>Active Migrations</h3>
                <div class="value warning" id="activeMigrations">-</div>
            </div>
            <div class="stat-card">
                <h3>Successful Migrations</h3>
                <div class="value success" id="successfulMigrations">-</div>
            </div>
            <div class="stat-card">
                <h3>Failed Migrations</h3>
                <div class="value danger" id="failedMigrations">-</div>
            </div>
        </div>

        <div class="section">
            <div class="tabs">
                <div class="tab active" data-tab="pods">ECI Pods</div>
                <div class="tab" data-tab="nodes">ECS Nodes</div>
                <div class="tab" data-tab="migrations">Migrations</div>
                <div class="tab" data-tab="config">Configuration</div>
            </div>

            <div id="pods" class="tab-content active">
                <table>
                    <thead>
                        <tr>
                            <th>Namespace</th>
                            <th>Pod Name</th>
                            <th>Owner</th>
                            <th>Node</th>
                            <th>CPU Request</th>
                            <th>Memory Request</th>
                            <th>Running Time</th>
                            <th>Status</th>
                        </tr>
                    </thead>
                    <tbody id="podsTable">
                    </tbody>
                </table>
            </div>

            <div id="nodes" class="tab-content">
                <table>
                    <thead>
                        <tr>
                            <th>Node Name</th>
                            <th>Node Pool</th>
                            <th>Available CPU</th>
                            <th>Available Memory</th>
                            <th>Pod Count</th>
                            <th>Status</th>
                        </tr>
                    </thead>
                    <tbody id="nodesTable">
                    </tbody>
                </table>
            </div>

            <div id="migrations" class="tab-content">
                <div class="section-header">
                    <h2>Active Migrations</h2>
                </div>
                <table>
                    <thead>
                        <tr>
                            <th>Namespace</th>
                            <th>Pod</th>
                            <th>Owner</th>
                            <th>Source → Target</th>
                            <th>Status</th>
                            <th>Started</th>
                        </tr>
                    </thead>
                    <tbody id="activeMigrationsTable">
                    </tbody>
                </table>

                <div class="section-header" style="margin-top: 20px;">
                    <h2>Migration History</h2>
                </div>
                <table>
                    <thead>
                        <tr>
                            <th>Namespace</th>
                            <th>Pod</th>
                            <th>Owner</th>
                            <th>Source → Target</th>
                            <th>Status</th>
                            <th>Duration</th>
                            <th>Time</th>
                        </tr>
                    </thead>
                    <tbody id="historyTable">
                    </tbody>
                </table>
            </div>

            <div id="config" class="tab-content">
                <div class="config-item">
                    <label>Check Interval:</label>
                    <span id="configCheckInterval">-</span>
                </div>
                <div class="config-item">
                    <label>Dry Run:</label>
                    <span id="configDryRun">-</span>
                </div>
                <div class="config-item">
                    <label>Max Concurrent:</label>
                    <span id="configMaxConcurrent">-</span>
                </div>
                <div class="config-item">
                    <label>Target Namespaces:</label>
                    <span id="configTargets">-</span>
                </div>
            </div>
        </div>
    </div>

    <script>
        // Tab switching
        document.querySelectorAll('.tab').forEach(tab => {
            tab.addEventListener('click', () => {
                document.querySelectorAll('.tab').forEach(t => t.classList.remove('active'));
                document.querySelectorAll('.tab-content').forEach(c => c.classList.remove('active'));
                tab.classList.add('active');
                document.getElementById(tab.dataset.tab).classList.add('active');
            });
        });

        // Fetch functions
        async function fetchPods() {
            try {
                const response = await fetch('/api/pods');
                const pods = await response.json();
                document.getElementById('eciPodsCount').textContent = pods.length;
                
                const tbody = document.getElementById('podsTable');
                if (pods.length === 0) {
                    tbody.innerHTML = '<tr><td colspan="8" class="empty-state">No ECI pods found</td></tr>';
                    return;
                }
                
                tbody.innerHTML = pods.map(pod => ` + "`" + `
                    <tr>
                        <td>${pod.namespace}</td>
                        <td>${pod.name}</td>
                        <td><span class="badge badge-info">${pod.ownerKind}</span> ${pod.ownerName}</td>
                        <td>${pod.nodeName}</td>
                        <td>${pod.cpuRequest}</td>
                        <td>${pod.memoryRequest}</td>
                        <td>${pod.runningTime}</td>
                        <td><span class="badge badge-success">${pod.status}</span></td>
                    </tr>
                ` + "`" + `).join('');
            } catch (err) {
                console.error('Failed to fetch pods:', err);
            }
        }

        async function fetchNodes() {
            try {
                const response = await fetch('/api/nodes');
                const nodes = await response.json();
                document.getElementById('ecsNodesCount').textContent = nodes.length;
                
                const tbody = document.getElementById('nodesTable');
                if (nodes.length === 0) {
                    tbody.innerHTML = '<tr><td colspan="6" class="empty-state">No ECS nodes available</td></tr>';
                    return;
                }
                
                tbody.innerHTML = nodes.map(node => {
                    const statusBadge = node.status === 'Ready' ? 'badge-success' : 'badge-danger';
                    return ` + "`" + `
                        <tr>
                            <td>${node.name}</td>
                            <td>${node.nodePool || '-'}</td>
                            <td>${node.availableCpu}</td>
                            <td>${node.availableMemory}</td>
                            <td>${node.podCount}</td>
                            <td><span class="badge ${statusBadge}">${node.status}</span></td>
                        </tr>
                    ` + "`" + `;
                }).join('');
            } catch (err) {
                console.error('Failed to fetch nodes:', err);
            }
        }

        async function fetchMigrations() {
            try {
                const response = await fetch('/api/migrations');
                const data = await response.json();
                
                document.getElementById('activeMigrations').textContent = data.active.length;
                
                // Active migrations
                const activeBody = document.getElementById('activeMigrationsTable');
                if (data.active.length === 0) {
                    activeBody.innerHTML = '<tr><td colspan="6" class="empty-state">No active migrations</td></tr>';
                } else {
                    activeBody.innerHTML = data.active.map(m => ` + "`" + `
                        <tr>
                            <td>${m.namespace}</td>
                            <td>${m.podName}</td>
                            <td><span class="badge badge-info">${m.ownerKind}</span> ${m.ownerName}</td>
                            <td>${m.sourceNode} → ${m.targetNode}</td>
                            <td><span class="badge badge-warning">${m.status}</span></td>
                            <td>${new Date(m.startTime).toLocaleString()}</td>
                        </tr>
                    ` + "`" + `).join('');
                }
                
                // History
                const historyBody = document.getElementById('historyTable');
                if (data.history.length === 0) {
                    historyBody.innerHTML = '<tr><td colspan="7" class="empty-state">No migration history</td></tr>';
                } else {
                    historyBody.innerHTML = data.history.map(m => {
                        let statusBadge = 'badge-secondary';
                        if (m.status === 'Succeeded') statusBadge = 'badge-success';
                        else if (m.status === 'Failed') statusBadge = 'badge-danger';
                        else if (m.status === 'RolledBack') statusBadge = 'badge-warning';
                        
                        return ` + "`" + `
                            <tr>
                                <td>${m.namespace}</td>
                                <td>${m.podName}</td>
                                <td><span class="badge badge-info">${m.ownerKind}</span> ${m.ownerName}</td>
                                <td>${m.sourceNode} → ${m.targetNode}</td>
                                <td><span class="badge ${statusBadge}">${m.status}</span></td>
                                <td>${m.duration || '-'}</td>
                                <td>${new Date(m.startTime).toLocaleString()}</td>
                            </tr>
                        ` + "`" + `;
                    }).join('');
                }
            } catch (err) {
                console.error('Failed to fetch migrations:', err);
            }
        }

        async function fetchStats() {
            try {
                const response = await fetch('/api/stats');
                const stats = await response.json();
                document.getElementById('successfulMigrations').textContent = stats.totalSucceeded || 0;
                document.getElementById('failedMigrations').textContent = stats.totalFailed || 0;
            } catch (err) {
                console.error('Failed to fetch stats:', err);
            }
        }

        async function fetchConfig() {
            try {
                const response = await fetch('/api/config');
                const config = await response.json();
                document.getElementById('configCheckInterval').textContent = config.checkInterval;
                document.getElementById('configDryRun').textContent = config.dryRun ? 'Yes' : 'No';
                document.getElementById('configMaxConcurrent').textContent = config.maxConcurrent;
                document.getElementById('configTargets').textContent = config.targets.join(', ') || '-';
            } catch (err) {
                console.error('Failed to fetch config:', err);
            }
        }

        function refreshAll() {
            fetchPods();
            fetchNodes();
            fetchMigrations();
            fetchStats();
            fetchConfig();
        }

        // Initial load
        refreshAll();

        // Auto refresh
        let refreshInterval;
        function startAutoRefresh() {
            refreshInterval = setInterval(refreshAll, 30000);
        }
        function stopAutoRefresh() {
            clearInterval(refreshInterval);
        }

        document.getElementById('autoRefresh').addEventListener('change', (e) => {
            if (e.target.checked) {
                startAutoRefresh();
            } else {
                stopAutoRefresh();
            }
        });

        startAutoRefresh();
    </script>
</body>
</html>`
