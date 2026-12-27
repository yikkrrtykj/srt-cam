package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/auth"
	"github.com/yikkrrtykj/srt-cam/internal/cluster"
	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/diagnosis"
	"github.com/yikkrrtykj/srt-cam/internal/model"
	"github.com/yikkrrtykj/srt-cam/internal/notify"
	"github.com/yikkrrtykj/srt-cam/internal/preview"
	"github.com/yikkrrtykj/srt-cam/internal/storage"
)

// RestartFunc restarts a single local channel container.
type RestartFunc func(ctx context.Context, channelID string) error

// PowerFunc starts (start=true) or stops (start=false) a single local channel container.
type PowerFunc func(ctx context.Context, channelID string, start bool) error

// OverviewResponse is the unified multi-node bidirectional payload served to the dashboard.
type OverviewResponse struct {
	EventName string                      `json:"event_name"`
	Sites     config.SitesConfig          `json:"sites"`
	NodeID    string                      `json:"node_id"`
	DemoMode  bool                        `json:"demo_mode"`
	HighRTTMs float64                     `json:"high_rtt_ms"`
	UpdatedAt int64                       `json:"updated_at"`
	Nodes     []model.NodeLiveStatus      `json:"nodes"`
	Groups    []model.SignalGroupLiveView `json:"groups"`
}

// LegTimeline bundles synchronized Layer 1/2/3/4 history for one physical leg in a signal group.
type LegTimeline struct {
	SampleIntervalSec int                   `json:"sample_interval_sec,omitempty"`
	Leg               config.LegConfig      `json:"leg"`
	Node              string                `json:"node_name"`
	Samples           []model.ChannelSample `json:"samples"`
	Host              []model.HostSample    `json:"host"`
	Error             string                `json:"error,omitempty"`
	Retryable         bool                  `json:"retryable,omitempty"`
}

// GroupTimelineResponse powers the 4-layer synchronized timeline and primary/backup overlay view.
type GroupTimelineResponse struct {
	EventName      string                    `json:"event_name"`
	FromTS         int64                     `json:"from_ts"`
	ToTS           int64                     `json:"to_ts"`
	HighRTTMs      float64                   `json:"high_rtt_ms"`
	Group          config.SignalGroupConfig  `json:"group"`
	DirectionLabel string                    `json:"direction_label"`
	LiveGroup      model.SignalGroupLiveView `json:"live_group"`
	Legs           []LegTimeline             `json:"legs"`
	Events         []model.FaultEvent        `json:"events"`
}

// LogsFunc fetches recent raw logs for a single local channel container.
type LogsFunc func(ctx context.Context, channelID string, sinceSec, tail int) (string, error)

// ThumbnailFunc returns a recent thumbnail image (bytes, content-type, ok) for a local channel.
type ThumbnailFunc func(channelID string) ([]byte, string, bool)

// LogLine is one parsed log entry returned to the route detail Logs tab.
type LogLine struct {
	TS      string `json:"ts,omitempty"`
	Level   string `json:"level"` // error, warn, connect, stats, info
	IsStats bool   `json:"is_stats"`
	Text    string `json:"text"`
}

// ChannelLogsResponse is the payload for GET /api/v1/channels/{nodeID}/{channelID}/logs.
type ChannelLogsResponse struct {
	NodeID     string    `json:"node_id"`
	ChannelID  string    `json:"channel_id"`
	FetchedAt  int64     `json:"fetched_at"`
	TotalLines int       `json:"total_lines"`
	Lines      []LogLine `json:"lines"`
}

// FeishuConfigView returns sanitized Feishu alert settings (never exposes raw webhook token or secret).
type FeishuConfigView struct {
	Enabled           bool   `json:"enabled"`
	WebhookMasked     string `json:"webhook_masked"`
	WebhookConfigured bool   `json:"webhook_configured"`
	SecretConfigured  bool   `json:"secret_configured"`
	DebounceSec       int    `json:"debounce_sec"`
	CooldownSec       int    `json:"cooldown_sec"`
	WatchdogSec       int    `json:"watchdog_sec"`
	DashboardBaseURL  string `json:"dashboard_base_url"`
}

// AlertConfigView is returned by GET /api/v1/alerts/config.
type AlertConfigView struct {
	Feishu     FeishuConfigView       `json:"feishu"`
	Thresholds config.ThresholdConfig `json:"thresholds"`
	Persistent bool                   `json:"persistent"`
}

// ThresholdConfigUpdate allows partial threshold updates while distinguishing omitted fields from explicit zeros.
type ThresholdConfigUpdate struct {
	MinFlowMbps       *float64 `json:"min_flow_mbps,omitempty"`
	HighRTTMs         *float64 `json:"high_rtt_ms,omitempty"`
	HighLossPerSample *int64   `json:"high_loss_per_sample,omitempty"`
	HighRetrans       *int64   `json:"high_retrans,omitempty"`
	HighNAKLost       *int64   `json:"high_nak_lost,omitempty"`
	UDPBufDropTrigger *int64   `json:"udp_buf_drop_trigger,omitempty"`
}

// AlertConfigUpdate is the payload accepted by PUT /api/v1/alerts/config.
type AlertConfigUpdate struct {
	Feishu struct {
		Enabled          *bool   `json:"enabled,omitempty"`
		WebhookURL       string  `json:"webhook_url"`
		ClearWebhook     bool    `json:"clear_webhook,omitempty"`
		Secret           string  `json:"secret"`
		ClearSecret      bool    `json:"clear_secret,omitempty"`
		DebounceSec      int     `json:"debounce_sec"`
		CooldownSec      int     `json:"cooldown_sec"`
		WatchdogSec      int     `json:"watchdog_sec"`
		DashboardBaseURL *string `json:"dashboard_base_url,omitempty"`
	} `json:"feishu"`
	Thresholds ThresholdConfigUpdate `json:"thresholds"`
}

// AlertConfigUpdateFunc persists and hot-reloads updated Feishu & threshold settings.
type AlertConfigUpdateFunc func(feishu config.FeishuConfig, thresholds config.ThresholdConfig) error

// LocalNodeView describes editable metadata for the local node.
type LocalNodeView struct {
	NodeID      string `json:"node_id"`
	DisplayName string `json:"display_name"`
	Region      string `json:"region"`
	PublicIP    string `json:"public_ip"`
}

// PeerNodeView describes a configured peer relay server (never returns raw API token).
type PeerNodeView struct {
	NodeID          string `json:"node_id"`
	DisplayName     string `json:"display_name"`
	Region          string `json:"region"`
	PublicIP        string `json:"public_ip"`
	APIURL          string `json:"api_url"`
	TokenConfigured bool   `json:"token_configured"`
}

// NodesConfigView is returned by GET /api/v1/nodes/config.
type NodesConfigView struct {
	Local LocalNodeView  `json:"local"`
	Peers []PeerNodeView `json:"peers"`
}

// LocalNodeUpdate is accepted by PUT /api/v1/nodes/local.
type LocalNodeUpdate struct {
	DisplayName string `json:"display_name"`
	Region      string `json:"region"`
	PublicIP    string `json:"public_ip"`
}

// PeerNodeUpsert is accepted by POST /api/v1/nodes/peers.
type PeerNodeUpsert struct {
	NodeID      string `json:"node_id"`
	DisplayName string `json:"display_name"`
	Region      string `json:"region"`
	PublicIP    string `json:"public_ip"`
	APIURL      string `json:"api_url"`
	APIToken    string `json:"api_token"`
}

// NodesConfigUpdateFunc persists and hot-reloads local node metadata and remote peer list.
type NodesConfigUpdateFunc func(displayName, region, publicIP string, peers []config.PeerNodeConfig) error

// Server serves authenticated dashboard REST/SSE APIs, peer cluster APIs, and the embedded SPA.
type Server struct {
	cfg             config.NodeConfig
	events          *config.EventStore
	store           *storage.Store
	authMgr         *auth.Manager
	clusterMgr      *cluster.Manager
	restartFn       RestartFunc
	powerFn         PowerFunc
	refreshFn       func()
	logsFn          LogsFunc
	thumbnailFn     ThumbnailFunc
	testFeishu               func(ctx context.Context) error
	alertPersist             bool
	allowLocalWebhookForTest bool
	onAlertConfigFn          AlertConfigUpdateFunc
	onNodesConfigFn          NodesConfigUpdateFunc
	staticFS                 fs.FS

	configMu      sync.Mutex
	history       timelineReads[timelineKey, cluster.PeerTimelinePayload]
	historyEvents timelineReads[eventWindow, []model.FaultEvent]
	mu            sync.RWMutex
	local         model.NodeLiveStatus
	overview      OverviewResponse
	overviewJSON  []byte
	statsResets   map[string]int64

	sseMu   sync.Mutex
	sseSubs map[chan []byte]struct{}
}

// NewServer wires all HTTP handlers for srt-camd.
func NewServer(
	cfg config.NodeConfig,
	events *config.EventStore,
	store *storage.Store,
	authMgr *auth.Manager,
	clusterMgr *cluster.Manager,
	restartFn RestartFunc,
	testFeishu func(ctx context.Context) error,
	staticFS fs.FS,
) *Server {
	resets := make(map[string]int64)
	if store != nil {
		if loaded, err := store.LoadStatsResets(context.Background()); err == nil {
			resets = loaded
		}
	}
	return &Server{
		cfg:         cfg,
		events:      events,
		store:       store,
		authMgr:     authMgr,
		clusterMgr:  clusterMgr,
		restartFn:   restartFn,
		testFeishu:  testFeishu,
		staticFS:    staticFS,
		statsResets: resets,
		sseSubs:     make(map[chan []byte]struct{}),
	}
}

// SetLogsFunc attaches the local container log fetcher used by the Logs tab and peer log proxy.
func (s *Server) SetLogsFunc(fn LogsFunc) {
	s.logsFn = fn
}

// SetPowerFunc attaches the local single-container start/stop handler for Haivision-style stream switches.
func (s *Server) SetPowerFunc(fn PowerFunc) {
	s.powerFn = fn
}

// SetRefreshFunc attaches a non-blocking wakeup callback to push an immediate SSE refresh after mutations.
func (s *Server) SetRefreshFunc(fn func()) {
	s.refreshFn = fn
}

func (s *Server) triggerRefresh() {
	if s.refreshFn != nil {
		s.refreshFn()
	}
}

// SetThumbnailFunc attaches the local keyframe thumbnail fetcher used by UI cards and peer proxy.
func (s *Server) SetThumbnailFunc(fn ThumbnailFunc) {
	s.thumbnailFn = fn
}

// SetAlertConfigCallback attaches a persistence and hot-reload hook for PUT /api/v1/alerts/config.
func (s *Server) SetAlertConfigCallback(persistent bool, fn AlertConfigUpdateFunc) {
	s.mu.Lock()
	s.alertPersist = persistent
	s.onAlertConfigFn = fn
	s.mu.Unlock()
}

// SetNodesConfigCallback attaches a persistence and hot-reload hook for node & peer management endpoints.
func (s *Server) SetNodesConfigCallback(fn NodesConfigUpdateFunc) {
	s.mu.Lock()
	s.onNodesConfigFn = fn
	s.mu.Unlock()
}

// UpdateSnapshot stores the latest aggregated snapshot and notifies connected SSE browsers.
func (s *Server) UpdateSnapshot(local model.NodeLiveStatus, sheet config.EventSheet) OverviewResponse {
	allNodes, rev := s.clusterMgr.SnapshotAll(local)
	groups := BuildSignalGroupViews(sheet, allNodes)
	for i := range groups {
		for _, leg := range groups[i].Legs {
			if leg.NodeID != s.cfg.NodeID {
				groups[i].PeerRevision = rev
				break
			}
		}
	}

	nodes := make([]model.NodeLiveStatus, 0, len(allNodes))
	for _, n := range allNodes {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].NodeID == s.cfg.NodeID {
			return true
		}
		if nodes[j].NodeID == s.cfg.NodeID {
			return false
		}
		return nodes[i].NodeID < nodes[j].NodeID
	})

	s.mu.Lock()
	highRTT := s.cfg.Thresholds.HighRTTMs
	for i := range groups {
		groups[i].StatsResetTS = s.statsResets[groups[i].ID]
	}
	if highRTT <= 0 {
		highRTT = 250
	}
	ov := OverviewResponse{
		EventName: sheet.EventName,
		Sites:     sheet.Sites,
		NodeID:    s.cfg.NodeID,
		DemoMode:  s.cfg.DemoMode,
		HighRTTMs: highRTT,
		UpdatedAt: time.Now().Unix(),
		Nodes:     nodes,
		Groups:    groups,
	}
	payload, err := json.Marshal(ov)
	s.local = local
	s.overview = ov
	if err == nil {
		s.overviewJSON = payload
	} else {
		s.overviewJSON = nil
	}
	s.mu.Unlock()

	if err == nil {
		s.broadcastSSE(payload)
	}
	return ov
}

// BuildSignalGroupViews joins the configured EventSheet with live N-node telemetry and evaluates redundancy.
func BuildSignalGroupViews(sheet config.EventSheet, allNodes map[string]model.NodeLiveStatus) []model.SignalGroupLiveView {
	out := make([]model.SignalGroupLiveView, 0, len(sheet.SignalGroups))
	for _, grp := range sheet.SignalGroups {
		enabled := grp.IsEnabled()
		legs := make([]model.LegLiveView, 0, len(grp.Legs))
		for _, leg := range grp.Legs {
			node, ok := allNodes[leg.NodeID]
			nodeName := leg.NodeID
			online := false
			var hostSample model.HostSample
			sample := model.ChannelSample{
				NodeID:       leg.NodeID,
				ChannelID:    leg.ChannelID,
				Mode:         leg.Mode,
				ProcessState: "node_unreachable",
				PathMedium:   "-",
				FaultCode:    model.FaultNodeUnreachable,
				FaultLayer:   "none",
				FaultSummary: fmt.Sprintf("节点 %s 管理遥测不可达 · 媒体状态待确认", leg.NodeID),
			}
			if ok {
				if node.DisplayName != "" {
					nodeName = node.DisplayName
				}
				online = node.Online
				hostSample = node.Host
				if online {
					if cs, found := node.Channels[leg.ChannelID]; found {
						sample = cs
					} else {
						sample.ProcessState = "unknown"
						sample.FaultCode = model.FaultNoNativeStats
						sample.FaultSummary = fmt.Sprintf("节点 %s 暂无通道 %s 遥测 · 媒体状态待确认", leg.NodeID, leg.ChannelID)
						if node.Error != "" {
							sample.FaultSummary += " · " + node.Error
						}
					}
				} else if node.Error != "" {
					sample.FaultSummary = fmt.Sprintf("节点 %s 管理遥测不可达（%s）· 媒体状态待确认", leg.NodeID, node.Error)
				}
			}
			if !enabled {
				sample.FaultCode = model.FaultStreamStopped
				sample.FaultLayer = "none"
				sample.FaultSummary = "已停止"
				sample.VideoFPS = 0
				sample.VideoResolution = ""
				sample.VideoCodec = ""
				sample.AudioCodec = ""
				sample.AudioSampleRate = 0
				sample.AudioBitrateKbps = 0
				sample.AudioChannels = ""
				sample.AudioTracks = 0
				sample.AudioDetail = ""
			}

			legs = append(legs, model.LegLiveView{
				Role:        leg.Role,
				NodeID:      leg.NodeID,
				NodeName:    nodeName,
				ChannelID:   leg.ChannelID,
				Mode:        leg.Mode,
				Carrier:     leg.Carrier,
				SrcDevice:   leg.SrcDevice,
				DstDevice:   leg.DstDevice,
				InPort:      leg.InPort,
				OutPort:     leg.OutPort,
				TargetAddr:  leg.TargetAddr,
				NodeOnline:  online,
				ClockSkewMs: node.ClockSkewMs,
				Sample:      sample,
				Host:        hostSample,
			})
		}

		sev, summary, protector := diagnosis.EvaluateSignalGroup(grp, legs)
		out = append(out, model.SignalGroupLiveView{
			ID:               grp.ID,
			Name:             grp.Name,
			Direction:        grp.Direction,
			DirectionLabel:   sheet.DirectionLabel(grp.Direction),
			RedundancyType:   grp.RedundancyType,
			Enabled:          enabled,
			ExpectedActive:   grp.ExpectedActive,
			Notes:            grp.Notes,
			Severity:         sev,
			Summary:          summary,
			ProtectedBy:      protector,
			ProductionSwitch: "unknown",
			MediaContinuity:  "unknown",
			Legs:             legs,
		})
	}
	return out
}

// Handler returns the complete HTTP mux with security headers, auth, peer endpoints, and embedded SPA.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Health
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "node_id": s.cfg.NodeID})
	})

	// Browser / Operator APIs protected by Go stdlib CrossOriginProtection against cross-origin CSRF
	apiMux := http.NewServeMux()
	apiMux.HandleFunc("GET /api/v1/auth/status", s.handleAuthStatus)
	apiMux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	apiMux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)

	// Authenticated UI APIs
	apiMux.HandleFunc("GET /api/v1/overview", s.withAuth(s.handleOverview))
	apiMux.HandleFunc("GET /api/v1/stream", s.withAuth(s.handleSSE))
	apiMux.HandleFunc("GET /api/v1/timeline/{groupID}", s.withAuth(s.handleTimeline))
	apiMux.HandleFunc("GET /api/v1/events", s.withAuth(s.handleEvents))
	apiMux.HandleFunc("GET /api/v1/event-sheet", s.withAuth(s.handleGetEventSheet))
	apiMux.HandleFunc("PUT /api/v1/event-sheet", s.withAuth(s.handlePutEventSheet))
	apiMux.HandleFunc("PATCH /api/v1/signal-groups/{groupID}/expected-active", s.withAuth(s.handleToggleExpectedActive))
	apiMux.HandleFunc("PATCH /api/v1/signal-groups/{groupID}/enabled", s.withAuth(s.handleSetGroupEnabled))
	apiMux.HandleFunc("POST /api/v1/signal-groups/{groupID}/stats-reset", s.withAuth(s.handleResetSignalStats))
	apiMux.HandleFunc("POST /api/v1/channels/{nodeID}/{channelID}/restart", s.withAuth(s.handleRestartChannel))
	apiMux.HandleFunc("GET /api/v1/channels/{nodeID}/{channelID}/logs", s.withAuth(s.handleChannelLogs))
	apiMux.HandleFunc("GET /api/v1/channels/{nodeID}/{channelID}/thumbnail", s.withAuth(s.handleChannelThumbnail))
	apiMux.HandleFunc("GET /api/v1/audit", s.withAuth(s.handleAudit))
	apiMux.HandleFunc("GET /api/v1/alerts/config", s.withAuth(s.handleGetAlertConfig))
	apiMux.HandleFunc("PUT /api/v1/alerts/config", s.withAuth(s.handlePutAlertConfig))
	apiMux.HandleFunc("POST /api/v1/alerts/test", s.withAuth(s.handleTestAlert))
	apiMux.HandleFunc("GET /api/v1/nodes/config", s.withAuth(s.handleGetNodesConfig))
	apiMux.HandleFunc("PUT /api/v1/nodes/local", s.withAuth(s.handlePutLocalNode))
	apiMux.HandleFunc("POST /api/v1/nodes/peers", s.withAuth(s.handleUpsertPeer))
	apiMux.HandleFunc("DELETE /api/v1/nodes/peers/{nodeID}", s.withAuth(s.handleDeletePeer))
	mux.Handle("/api/v1/", http.NewCrossOriginProtection().Handler(apiMux))

	// Peer VPS Cluster APIs (Bearer cluster_token)
	mux.HandleFunc("GET /api/peer/healthz", s.withClusterAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "node_id": s.cfg.NodeID})
	}))
	mux.HandleFunc("GET /api/peer/live", s.withClusterAuth(s.handlePeerLive))
	mux.HandleFunc("GET /api/peer/timeline", s.withClusterAuth(s.handlePeerTimeline))
	mux.HandleFunc("GET /api/peer/logs", s.withClusterAuth(s.handlePeerLogs))
	mux.HandleFunc("GET /api/peer/thumbnail", s.withClusterAuth(s.handlePeerThumbnail))
	mux.HandleFunc("POST /api/peer/restart", s.withClusterAuth(s.handlePeerRestart))
	mux.HandleFunc("POST /api/peer/channel-power", s.withClusterAuth(s.handlePeerChannelPower))

	// Embedded SPA static frontend
	if s.staticFS != nil {
		mux.Handle("/", s.spaHandler(s.staticFS))
	}

	return securityHeaders(gzipMiddleware(mux))
}

func (s *Server) withAuth(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := s.authMgr.AuthenticatedUser(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "请先登录")
			return
		}
		next(w, r, user)
	}
}

func (s *Server) withClusterAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authMgr.VerifyClusterToken(r) {
			writeError(w, http.StatusUnauthorized, "invalid cluster token")
			return
		}
		if target := r.Header.Get(cluster.PeerNodeHeader); target != "" && target != s.cfg.NodeID {
			writeError(w, http.StatusConflict, "peer target node ID mismatch")
			return
		}
		w.Header().Set(cluster.PeerNodeHeader, s.cfg.NodeID)
		w.Header().Set(cluster.PeerTimeHeader, strconv.FormatInt(time.Now().UnixMilli(), 10))
		next(w, r)
	}
}

func (s *Server) authStatusPayload(r *http.Request) (map[string]any, bool) {
	user, ok := s.authMgr.AuthenticatedUser(r)
	s.mu.RLock()
	displayName := s.cfg.DisplayName
	s.mu.RUnlock()
	return map[string]any{
		"auth_enabled":  s.authMgr.IsAuthEnabled(),
		"authenticated": ok,
		"username":      user,
		"demo_mode":     s.cfg.DemoMode,
		"node_id":       s.cfg.NodeID,
		"display_name":  displayName,
	}, ok
}

func setServerTiming(w http.ResponseWriter, start time.Time) {
	durMs := float64(time.Since(start).Microseconds()) / 1000.0
	w.Header().Set("Server-Timing", fmt.Sprintf("app;dur=%.2f", durMs))
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	payload, _ := s.authStatusPayload(r)
	setServerTiming(w, start)
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONBody(w, r, 4096, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	code, err := s.authMgr.Login(w, r, body.Username, body.Password)
	if err != nil {
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": body.Username})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.authMgr.Logout(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) overviewSnapshotJSON() ([]byte, int64) {
	s.mu.RLock()
	raw := s.overviewJSON
	updatedAt := s.overview.UpdatedAt
	if raw != nil {
		s.mu.RUnlock()
		return raw, updatedAt
	}
	ov := s.overview
	s.mu.RUnlock()
	raw, _ = json.Marshal(ov)
	return raw, updatedAt
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request, _ string) {
	start := time.Now()
	raw, _ := s.overviewSnapshotJSON()
	setServerTiming(w, start)
	writeRawJSON(w, http.StatusOK, raw)
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request, _ string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan []byte, 4)
	s.sseMu.Lock()
	s.sseSubs[ch] = struct{}{}
	s.sseMu.Unlock()
	defer func() {
		s.sseMu.Lock()
		delete(s.sseSubs, ch)
		s.sseMu.Unlock()
	}()

	// Send current snapshot immediately
	initPayload, _ := s.overviewSnapshotJSON()
	_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(w, "event: overview\ndata: %s\n\n", initPayload); err != nil {
		return
	}
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case data := <-ch:
			_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := fmt.Fprintf(w, "event: overview\ndata: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		case <-keepalive.C:
			_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) broadcastSSE(payload []byte) {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	for ch := range s.sseSubs {
		select {
		case ch <- payload:
		default:
		}
	}
}

func (s *Server) clampTimelineWindow(fromTS, toTS int64) (int64, int64) {
	if toTS < 0 {
		toTS = 0
	}
	if fromTS < 0 {
		fromTS = 0
	}
	if fromTS > toTS {
		if toTS > 300 {
			fromTS = toTS - 300
		} else {
			fromTS = 0
		}
	}
	maxDays := s.cfg.RetentionDays + 2
	if maxDays < 31 {
		maxDays = 31
	}
	maxSpan := int64(maxDays) * 86400
	if uint64(toTS)-uint64(fromTS) > uint64(maxSpan) {
		fromTS = toTS - maxSpan
	}
	return fromTS, toTS
}

func (s *Server) handleTimeline(w http.ResponseWriter, r *http.Request, _ string) {
	start := time.Now()
	groupID := r.PathValue("groupID")
	q := r.URL.Query()
	now := time.Now().Unix()
	toTS := parseInt64Param(q, "to", now)
	fromTS := parseInt64Param(q, "from", toTS-300) // default last 5 min
	fromTS, toTS = s.clampTimelineWindow(fromTS, toTS)

	sheet := s.events.Get()
	target := findSignalGroup(&sheet, groupID)
	if target == nil {
		writeError(w, http.StatusNotFound, "signal group not found")
		return
	}

	// A retry may narrow the resolved group to one remote physical route.
	// Never accept arbitrary node/channel pairs from the query string.
	legs := target.Legs
	retry := q.Has("retry_node") || q.Has("retry_channel")
	if retry {
		node, channel := q.Get("retry_node"), q.Get("retry_channel")
		legs = nil
		if node != "" && channel != "" && node != s.cfg.NodeID && len(q["retry_node"]) == 1 && len(q["retry_channel"]) == 1 {
			for _, leg := range target.Legs {
				if leg.NodeID == node && leg.ChannelID == channel {
					legs = append(legs, leg)
				}
			}
		}
		if len(legs) != 1 {
			writeError(w, http.StatusBadRequest, "invalid history retry route")
			return
		}
	}

	// Find current live group summary and resolve display names without copying peers.
	var liveGrp model.SignalGroupLiveView
	legNames := make([]string, len(legs))
	s.mu.RLock()
	for _, g := range s.overview.Groups {
		if g.ID == groupID {
			liveGrp = g
			break
		}
	}
	highRTT := s.cfg.Thresholds.HighRTTMs
	if highRTT <= 0 {
		highRTT = 250
	}
	for i, l := range legs {
		if l.NodeID == s.cfg.NodeID {
			legNames[i] = s.cfg.DisplayName
			continue
		}
		legNames[i] = l.NodeID
		for _, p := range s.cfg.Peers {
			if p.NodeID == l.NodeID && p.DisplayName != "" {
				legNames[i] = p.DisplayName
				break
			}
		}
	}
	s.mu.RUnlock()

	// The peer list may have changed since the last SSE tick.
	for _, leg := range legs {
		if leg.NodeID != s.cfg.NodeID {
			liveGrp.PeerRevision = s.clusterMgr.PeerRevision()
			break
		}
	}

	legsOut := make([]LegTimeline, len(legs))
	var evs []model.FaultEvent
	var evErr error
	var wg sync.WaitGroup
	for idx, leg := range legs {
		wg.Add(1)
		go func(i int, l config.LegConfig, nodeName string) {
			defer wg.Done()
			lt := LegTimeline{Leg: l, Node: nodeName}
			if l.NodeID == s.cfg.NodeID {
				lt.SampleIntervalSec = s.cfg.SampleIntervalSec
			}
			data, err := s.readTimeline(r.Context(), timelineKey{l.NodeID, l.ChannelID, fromTS, toTS, liveGrp.PeerRevision})
			if err != nil {
				lt.Error = err.Error()
				lt.Retryable = l.NodeID != s.cfg.NodeID && (cluster.RetryableTimelineError(err) || err == errTimelineBusy)
			}
			lt.Samples, lt.Host = data.Channel, data.Host
			if lt.Samples == nil {
				lt.Samples = []model.ChannelSample{}
			}
			if lt.Host == nil {
				lt.Host = []model.HostSample{}
			}
			legsOut[i] = lt
		}(idx, leg, legNames[idx])
	}
	if !retry {
		wg.Add(1)
		go func() {
			defer wg.Done()
			window := eventWindow{groupID, fromTS, toTS}
			evs, evErr = s.historyEvents.read(r.Context(), window, func(ctx context.Context) ([]model.FaultEvent, error) {
				return s.store.QueryFaultEvents(ctx, groupID, fromTS, toTS, 100)
			})
		}()
	}
	wg.Wait()

	if evErr == errTimelineBusy {
		writeError(w, http.StatusServiceUnavailable, evErr.Error())
		return
	}
	if evs == nil {
		evs = []model.FaultEvent{}
	}

	setServerTiming(w, start)
	writeJSON(w, http.StatusOK, GroupTimelineResponse{
		EventName:      sheet.EventName,
		FromTS:         fromTS,
		ToTS:           toTS,
		HighRTTMs:      highRTT,
		Group:          *target,
		DirectionLabel: sheet.DirectionLabel(target.Direction),
		LiveGroup:      liveGrp,
		Legs:           legsOut,
		Events:         evs,
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, _ string) {
	q := r.URL.Query()
	now := time.Now().Unix()
	toTS := parseInt64Param(q, "to", now)
	fromTS := parseInt64Param(q, "from", toTS-86400*7)
	groupID := q.Get("group_id")
	evs, err := s.store.QueryFaultEvents(r.Context(), groupID, fromTS, toTS, 200)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if evs == nil {
		evs = []model.FaultEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func (s *Server) handleGetEventSheet(w http.ResponseWriter, r *http.Request, _ string) {
	writeJSON(w, http.StatusOK, s.events.Get())
}

func (s *Server) handlePutEventSheet(w http.ResponseWriter, r *http.Request, user string) {
	var next config.EventSheet
	if err := decodeJSONBody(w, r, 1<<20, &next); err != nil {
		writeError(w, http.StatusBadRequest, "无效 JSON 格式："+err.Error())
		return
	}
	if err := config.ValidateEventSheet(next); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.configMu.Lock()
	var conflictErr error
	_, err := s.events.Update(func(cur config.EventSheet) (config.EventSheet, error) {
		if lerr := config.ValidateEditLock(cur, next); lerr != nil {
			conflictErr = lerr
			return cur, lerr
		}
		return next, nil
	})
	s.configMu.Unlock()
	if conflictErr != nil {
		writeError(w, http.StatusConflict, conflictErr.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.recordAudit(r.Context(), user, s.cfg.NodeID, "update_event_sheet", next.EventName,
		fmt.Sprintf("更新场次信号表（共 %d 组逻辑信号）", len(next.SignalGroups)))
	s.triggerRefresh()
	writeJSON(w, http.StatusOK, next)
}

func (s *Server) handleToggleExpectedActive(w http.ResponseWriter, r *http.Request, user string) {
	groupID := r.PathValue("groupID")
	var body struct {
		ExpectedActive bool `json:"expected_active"`
	}
	if err := decodeJSONBody(w, r, 1024, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	s.configMu.Lock()
	sheet, err := s.events.Update(func(cur config.EventSheet) (config.EventSheet, error) {
		for i := range cur.SignalGroups {
			if cur.SignalGroups[i].ID == groupID {
				cur.SignalGroups[i].ExpectedActive = body.ExpectedActive
				return cur, nil
			}
		}
		return cur, fmt.Errorf("signal group %q not found", groupID)
	})
	s.configMu.Unlock()
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.recordAudit(r.Context(), user, s.cfg.NodeID, "toggle_expected_active", groupID,
		fmt.Sprintf("expected_active=%v", body.ExpectedActive))
	s.triggerRefresh()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event_sheet": sheet})
}

func (s *Server) handleSetGroupEnabled(w http.ResponseWriter, r *http.Request, user string) {
	groupID := r.PathValue("groupID")
	var body struct {
		Enabled bool `json:"enabled"`
		Force   bool `json:"force"`
	}
	if err := decodeJSONBody(w, r, 1024, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}

	s.configMu.Lock()
	defer s.configMu.Unlock()

	cur := s.events.Get()
	target := findSignalGroup(&cur, groupID)
	if target == nil {
		writeError(w, http.StatusNotFound, "未找到该信号通道")
		return
	}

	// Safety guard: require explicit confirmation before stopping an active broadcast stream.
	if !body.Enabled && !body.Force {
		maxMbps := 0.0
		s.mu.RLock()
		for _, g := range s.overview.Groups {
			if g.ID == groupID {
				for _, leg := range g.Legs {
					if leg.NodeOnline && leg.Sample.SrcMbps > maxMbps {
						maxMbps = leg.Sample.SrcMbps
					}
				}
				break
			}
		}
		s.mu.RUnlock()
		if maxMbps >= 0.1 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":       fmt.Sprintf("信号「%s」当前正在传输 %.1f Mb/s，请二次确认后再停止", target.Name, maxMbps),
				"active_mbps": maxMbps,
			})
			return
		}
	}

	// Control every leg's data-plane container (local Docker or remote peer VPS).
	for _, leg := range target.Legs {
		var err error
		if leg.NodeID == s.cfg.NodeID {
			if s.powerFn != nil {
				err = s.powerFn(r.Context(), leg.ChannelID, body.Enabled)
			}
		} else {
			err = s.clusterMgr.SetPeerChannelPower(r.Context(), leg.NodeID, leg.ChannelID, body.Enabled, user)
		}
		if err != nil {
			opText := "停止"
			if body.Enabled {
				opText = "启动"
			}
			writeError(w, http.StatusBadGateway, fmt.Sprintf("%s通道 %s/%s 失败：%v", opText, leg.NodeID, leg.ChannelID, err))
			return
		}
	}

	sheet, err := s.events.Update(func(current config.EventSheet) (config.EventSheet, error) {
		for i := range current.SignalGroups {
			if current.SignalGroups[i].ID == groupID {
				current.SignalGroups[i].Enabled = config.BoolPtr(body.Enabled)
				return current, nil
			}
		}
		return current, fmt.Errorf("signal group %q not found", groupID)
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	action := "stop_signal_stream"
	detail := fmt.Sprintf("停止信号流「%s」（容器已停止，参数已解锁）", target.Name)
	if body.Enabled {
		action = "start_signal_stream"
		detail = fmt.Sprintf("启动信号流「%s」（容器已运行，传输参数已锁定）", target.Name)
	}
	s.recordAudit(r.Context(), user, s.cfg.NodeID, action, target.Name, detail)
	s.triggerRefresh()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"enabled":     body.Enabled,
		"event_sheet": sheet,
	})
}

func (s *Server) handleResetSignalStats(w http.ResponseWriter, r *http.Request, user string) {
	groupID := r.PathValue("groupID")
	var body struct {
		Clear bool `json:"clear"`
	}
	if err := decodeJSONBody(w, r, 1024, &body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}

	s.configMu.Lock()
	defer s.configMu.Unlock()

	cur := s.events.Get()
	target := findSignalGroup(&cur, groupID)
	if target == nil {
		writeError(w, http.StatusNotFound, "未找到该信号通道")
		return
	}

	var resetTS int64
	if body.Clear {
		if s.store != nil {
			if err := s.store.ClearStatsReset(r.Context(), groupID); err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
	} else {
		nowSec := time.Now().Unix()
		resetTS = nowSec
		const maxClockSkewMs int64 = 5000
		const maxFutureLeadSec int64 = 2
		s.mu.RLock()
		groups := slices.Clone(s.overview.Groups)
		s.mu.RUnlock()
		for _, g := range groups {
			if g.ID == groupID {
				for _, leg := range g.Legs {
					if leg.ClockSkewMs != nil && (*leg.ClockSkewMs >= maxClockSkewMs || *leg.ClockSkewMs <= -maxClockSkewMs) {
						continue
					}
					if leg.Sample.Timestamp > resetTS && leg.Sample.Timestamp <= nowSec+maxFutureLeadSec {
						resetTS = leg.Sample.Timestamp
					}
				}
				break
			}
		}
		if s.store != nil {
			if err := s.store.SetStatsReset(r.Context(), groupID, resetTS, user); err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
	}

	var payload []byte
	var marshalErr error
	s.mu.Lock()
	if s.statsResets == nil {
		s.statsResets = make(map[string]int64)
	}
	if body.Clear {
		delete(s.statsResets, groupID)
	} else {
		s.statsResets[groupID] = resetTS
	}
	if len(s.overview.Groups) > 0 {
		nextGroups := slices.Clone(s.overview.Groups)
		for i := range nextGroups {
			if nextGroups[i].ID == groupID {
				nextGroups[i].StatsResetTS = resetTS
			}
		}
		s.overview.Groups = nextGroups
	}
	if len(s.overview.Groups) > 0 || s.overview.UpdatedAt > 0 {
		payload, marshalErr = json.Marshal(s.overview)
		if marshalErr == nil {
			s.overviewJSON = payload
		} else {
			s.overviewJSON = nil
		}
	}
	s.mu.Unlock()

	if marshalErr == nil && len(payload) > 0 {
		s.broadcastSSE(payload)
	}

	if body.Clear {
		s.recordAudit(r.Context(), user, s.cfg.NodeID, "clear_stats_reset", target.Name,
			fmt.Sprintf("清除信号「%s」统计清零点（历史库保留）", target.Name))
	} else {
		s.recordAudit(r.Context(), user, s.cfg.NodeID, "reset_stats", target.Name,
			fmt.Sprintf("清零信号「%s」统计起点（reset_ts=%d，历史库保留）", target.Name, resetTS))
	}
	s.triggerRefresh()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"group_id":       groupID,
		"stats_reset_ts": resetTS,
	})
}

func (s *Server) isConfiguredChannel(nodeID, channelID string) bool {
	if nodeID == "" {
		nodeID = s.cfg.NodeID
	}
	if channelID == "" {
		return false
	}
	for _, group := range s.events.Get().SignalGroups {
		for _, leg := range group.Legs {
			if leg.NodeID == nodeID && leg.ChannelID == channelID {
				return true
			}
		}
	}
	return false
}

func (s *Server) handleRestartChannel(w http.ResponseWriter, r *http.Request, user string) {
	nodeID := r.PathValue("nodeID")
	channelID := r.PathValue("channelID")
	if !s.isConfiguredChannel(nodeID, channelID) {
		writeError(w, http.StatusNotFound, "未找到该已配置通道")
		return
	}
	var body struct {
		ConfirmChannelID string `json:"confirm_channel_id"`
	}
	if err := decodeJSONBody(w, r, 1024, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(body.ConfirmChannelID) != channelID {
		writeError(w, http.StatusBadRequest, "二次确认通道名不匹配，已拒绝重启")
		return
	}

	var err error
	if nodeID == s.cfg.NodeID {
		if s.restartFn == nil {
			writeError(w, http.StatusNotImplemented, "restart not wired")
			return
		}
		err = s.restartFn(r.Context(), channelID)
	} else {
		err = s.clusterMgr.RestartPeerChannel(r.Context(), nodeID, channelID, user)
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "单路重启失败："+err.Error())
		return
	}

	s.recordAudit(r.Context(), user, nodeID, "safe_single_restart", channelID,
		fmt.Sprintf("已安全重启单路 %s/%s（不影响同节点其他通道）", nodeID, channelID))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "node_id": nodeID, "channel_id": channelID})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request, _ string) {
	entries, err := s.store.QueryAudit(r.Context(), 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if entries == nil {
		entries = []model.AuditEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func maskWebhookURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	idx := strings.LastIndex(trimmed, "/")
	if idx < 0 || idx >= len(trimmed)-1 {
		if len(trimmed) <= 8 {
			return "****"
		}
		return trimmed[:4] + "****" + trimmed[len(trimmed)-4:]
	}
	prefix := trimmed[:idx+1]
	token := trimmed[idx+1:]
	if len(token) <= 6 {
		return prefix + "****"
	}
	return prefix + "****" + token[len(token)-6:]
}

func (s *Server) buildAlertConfigViewLocked() AlertConfigView {
	f := s.cfg.Feishu
	return AlertConfigView{
		Feishu: FeishuConfigView{
			Enabled:           f.Enabled,
			WebhookMasked:     maskWebhookURL(f.WebhookURL),
			WebhookConfigured: strings.TrimSpace(f.WebhookURL) != "",
			SecretConfigured:  strings.TrimSpace(f.Secret) != "",
			DebounceSec:       f.DebounceSec,
			CooldownSec:       f.CooldownSec,
			WatchdogSec:       f.WatchdogSec,
			DashboardBaseURL:  f.DashboardBaseURL,
		},
		Thresholds: s.cfg.Thresholds,
		Persistent: s.alertPersist,
	}
}

func (s *Server) handleGetAlertConfig(w http.ResponseWriter, r *http.Request, _ string) {
	s.mu.RLock()
	view := s.buildAlertConfigViewLocked()
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, view)
}

func isPublicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	return true
}

func validateWebhookURL(raw string, allowLocal bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("飞书 Webhook 地址格式无效")
	}
	if allowLocal {
		if u.Scheme != "https" && u.Scheme != "http" {
			return errors.New("飞书 Webhook 地址必须以 https:// 或 http:// 开头")
		}
		return nil
	}
	if u.Scheme != "https" {
		return errors.New("飞书 Webhook 地址必须以 https:// 开头")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("飞书 Webhook 主机名无效")
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return errors.New("飞书 Webhook 地址不能指向内网、回环或保留 IP")
		}
		return nil
	}
	addrs, err := net.LookupIP(host)
	if err != nil || len(addrs) == 0 {
		return errors.New("飞书 Webhook 域名解析失败")
	}
	for _, ip := range addrs {
		if !isPublicIP(ip) {
			return errors.New("飞书 Webhook 域名解析结果包含内网或保留 IP")
		}
	}
	return nil
}

func (s *Server) handlePutAlertConfig(w http.ResponseWriter, r *http.Request, user string) {
	var body AlertConfigUpdate
	if err := decodeJSONBody(w, r, 64<<10, &body); err != nil {
		writeError(w, http.StatusBadRequest, "无效 JSON 格式："+err.Error())
		return
	}

	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.mu.RLock()
	nextFeishu := s.cfg.Feishu
	nextTh := s.cfg.Thresholds
	onUpdate := s.onAlertConfigFn
	allowLocal := s.allowLocalWebhookForTest
	s.mu.RUnlock()

	if body.Feishu.Enabled != nil {
		nextFeishu.Enabled = *body.Feishu.Enabled
	}
	if body.Feishu.ClearWebhook {
		nextFeishu.WebhookURL = ""
	} else if u := strings.TrimSpace(body.Feishu.WebhookURL); u != "" {
		if err := validateWebhookURL(u, allowLocal); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		nextFeishu.WebhookURL = u
	}
	if body.Feishu.ClearSecret {
		nextFeishu.Secret = ""
	} else if sec := strings.TrimSpace(body.Feishu.Secret); sec != "" {
		nextFeishu.Secret = sec
	}
	if body.Feishu.DebounceSec > 0 {
		if body.Feishu.DebounceSec > 600 {
			writeError(w, http.StatusBadRequest, "持续防抖时长需在 1 ~ 600 秒之间")
			return
		}
		nextFeishu.DebounceSec = body.Feishu.DebounceSec
	}
	if body.Feishu.CooldownSec > 0 {
		if body.Feishu.CooldownSec < 10 || body.Feishu.CooldownSec > 86400 {
			writeError(w, http.StatusBadRequest, "重复提醒间隔需在 10 ~ 86400 秒之间")
			return
		}
		nextFeishu.CooldownSec = body.Feishu.CooldownSec
	}
	if body.Feishu.WatchdogSec > 0 {
		if body.Feishu.WatchdogSec < 5 || body.Feishu.WatchdogSec > 600 {
			writeError(w, http.StatusBadRequest, "备用告警节点启用延时需在 5 ~ 600 秒之间")
			return
		}
		nextFeishu.WatchdogSec = body.Feishu.WatchdogSec
	}
	if body.Feishu.DashboardBaseURL != nil {
		nextFeishu.DashboardBaseURL = strings.TrimRight(strings.TrimSpace(*body.Feishu.DashboardBaseURL), "/")
	}

	if nextFeishu.Enabled && strings.TrimSpace(nextFeishu.WebhookURL) == "" {
		writeError(w, http.StatusBadRequest, "启用飞书告警前请先填写 Webhook 地址")
		return
	}

	if body.Thresholds.MinFlowMbps != nil {
		if *body.Thresholds.MinFlowMbps < 0 {
			writeError(w, http.StatusBadRequest, "最小通流阈值不能为负数")
			return
		}
		nextTh.MinFlowMbps = *body.Thresholds.MinFlowMbps
	}
	if body.Thresholds.HighRTTMs != nil {
		if *body.Thresholds.HighRTTMs < 0 {
			writeError(w, http.StatusBadRequest, "高时延阈值不能为负数")
			return
		}
		nextTh.HighRTTMs = *body.Thresholds.HighRTTMs
	}
	if body.Thresholds.HighLossPerSample != nil {
		if *body.Thresholds.HighLossPerSample < 0 {
			writeError(w, http.StatusBadRequest, "丢包阈值不能为负数")
			return
		}
		nextTh.HighLossPerSample = *body.Thresholds.HighLossPerSample
	}
	if body.Thresholds.HighRetrans != nil {
		if *body.Thresholds.HighRetrans < 0 {
			writeError(w, http.StatusBadRequest, "重传阈值不能为负数")
			return
		}
		nextTh.HighRetrans = *body.Thresholds.HighRetrans
	}
	if body.Thresholds.HighNAKLost != nil {
		if *body.Thresholds.HighNAKLost < 0 {
			writeError(w, http.StatusBadRequest, "NAK 阈值不能为负数")
			return
		}
		nextTh.HighNAKLost = *body.Thresholds.HighNAKLost
	}
	if body.Thresholds.UDPBufDropTrigger != nil {
		if *body.Thresholds.UDPBufDropTrigger < 0 {
			writeError(w, http.StatusBadRequest, "UDP 缓冲溢出阈值不能为负数")
			return
		}
		nextTh.UDPBufDropTrigger = *body.Thresholds.UDPBufDropTrigger
	}

	if onUpdate != nil {
		if err := onUpdate(nextFeishu, nextTh); err != nil {
			writeError(w, http.StatusInternalServerError, "保存告警配置失败："+err.Error())
			return
		}
	}

	s.mu.Lock()
	s.cfg.Feishu = nextFeishu
	s.cfg.Thresholds = nextTh
	if nextTh.HighRTTMs > 0 {
		s.overview.HighRTTMs = nextTh.HighRTTMs
		s.overviewJSON = nil
	}
	s.testFeishu = NewFeishuTestFunc(s.cfg)
	view := s.buildAlertConfigViewLocked()
	s.mu.Unlock()
	s.triggerRefresh()

	s.recordAudit(r.Context(), user, s.cfg.NodeID, "update_alert_config", "feishu",
		fmt.Sprintf("更新告警配置（飞书=%v，防抖=%ds，冷却=%ds，高时延=%.0fms）", nextFeishu.Enabled, nextFeishu.DebounceSec, nextFeishu.CooldownSec, nextTh.HighRTTMs))
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleTestAlert(w http.ResponseWriter, r *http.Request, user string) {
	s.mu.RLock()
	testFn := s.testFeishu
	s.mu.RUnlock()
	if testFn == nil {
		writeError(w, http.StatusBadRequest, "飞书通知未开启或未配置 Webhook 地址，请先开启并保存配置")
		return
	}
	if err := testFn(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, "飞书推送失败："+err.Error())
		return
	}
	s.recordAudit(r.Context(), user, s.cfg.NodeID, "test_feishu_alert", "feishu", "发送测试飞书告警卡片成功")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) buildNodesConfigViewLocked() NodesConfigView {
	peers := make([]PeerNodeView, 0, len(s.cfg.Peers))
	for _, p := range s.cfg.Peers {
		peers = append(peers, PeerNodeView{
			NodeID:          p.NodeID,
			DisplayName:     p.DisplayName,
			Region:          p.Region,
			PublicIP:        p.PublicIP,
			APIURL:          p.APIURL,
			TokenConfigured: strings.TrimSpace(p.APIToken) != "",
		})
	}
	return NodesConfigView{
		Local: LocalNodeView{
			NodeID:      s.cfg.NodeID,
			DisplayName: s.cfg.DisplayName,
			Region:      s.cfg.Region,
			PublicIP:    s.cfg.PublicIP,
		},
		Peers: peers,
	}
}

func (s *Server) handleGetNodesConfig(w http.ResponseWriter, r *http.Request, _ string) {
	s.mu.RLock()
	view := s.buildNodesConfigViewLocked()
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handlePutLocalNode(w http.ResponseWriter, r *http.Request, user string) {
	var body LocalNodeUpdate
	if err := decodeJSONBody(w, r, 16<<10, &body); err != nil {
		writeError(w, http.StatusBadRequest, "无效 JSON 格式："+err.Error())
		return
	}
	displayName := strings.TrimSpace(body.DisplayName)
	if displayName == "" {
		displayName = s.cfg.NodeID
	}
	region := strings.TrimSpace(body.Region)
	publicIP := strings.TrimSpace(body.PublicIP)

	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.mu.RLock()
	peers := slices.Clone(s.cfg.Peers)
	onUpdate := s.onNodesConfigFn
	s.mu.RUnlock()

	if onUpdate != nil {
		if err := onUpdate(displayName, region, publicIP, peers); err != nil {
			writeError(w, http.StatusInternalServerError, "保存本机信息失败："+err.Error())
			return
		}
	}

	s.mu.Lock()
	s.cfg.DisplayName = displayName
	s.cfg.Region = region
	s.cfg.PublicIP = publicIP
	s.local.DisplayName = displayName
	s.local.Region = region
	s.local.PublicIP = publicIP
	if len(s.overview.Nodes) > 0 {
		nodes := slices.Clone(s.overview.Nodes)
		for i := range nodes {
			if nodes[i].NodeID == s.cfg.NodeID {
				nodes[i].DisplayName = displayName
				nodes[i].Region = region
				nodes[i].PublicIP = publicIP
			}
		}
		s.overview.Nodes = nodes
	}
	s.overviewJSON = nil
	s.testFeishu = NewFeishuTestFunc(s.cfg)
	view := s.buildNodesConfigViewLocked()
	s.mu.Unlock()
	s.triggerRefresh()

	s.recordAudit(r.Context(), user, s.cfg.NodeID, "update_local_node", s.cfg.NodeID,
		fmt.Sprintf("更新本机信息（名称=%s，机房=%s，IP=%s）", displayName, region, publicIP))
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleUpsertPeer(w http.ResponseWriter, r *http.Request, user string) {
	var body PeerNodeUpsert
	if err := decodeJSONBody(w, r, 16<<10, &body); err != nil {
		writeError(w, http.StatusBadRequest, "无效 JSON 格式："+err.Error())
		return
	}
	nodeID := strings.TrimSpace(body.NodeID)
	apiURL := strings.TrimRight(strings.TrimSpace(body.APIURL), "/")
	if nodeID == "" {
		writeError(w, http.StatusBadRequest, "服务器标识（如 vps-2）不能为空")
		return
	}
	if nodeID == s.cfg.NodeID {
		writeError(w, http.StatusBadRequest, "服务器标识不能与本机相同")
		return
	}
	if err := config.ValidatePeerURL(apiURL); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.mu.RLock()
	displayName := s.cfg.DisplayName
	region := s.cfg.Region
	publicIP := s.cfg.PublicIP
	peers := slices.Clone(s.cfg.Peers)
	onUpdate := s.onNodesConfigFn
	s.mu.RUnlock()

	peerName := strings.TrimSpace(body.DisplayName)
	if peerName == "" {
		peerName = nodeID
	}
	token := strings.TrimSpace(body.APIToken)

	foundIdx := -1
	for i := range peers {
		if peers[i].NodeID == nodeID {
			foundIdx = i
			break
		}
	}
	if token == "" {
		if foundIdx >= 0 && peers[foundIdx].APIToken != "" {
			token = peers[foundIdx].APIToken
		} else {
			writeError(w, http.StatusBadRequest, "请提供远端服务器的 Cluster Token")
			return
		}
	}

	peerCfg := config.PeerNodeConfig{
		NodeID:      nodeID,
		DisplayName: peerName,
		Region:      strings.TrimSpace(body.Region),
		PublicIP:    strings.TrimSpace(body.PublicIP),
		APIURL:      apiURL,
		APIToken:    token,
	}
	if foundIdx >= 0 {
		peers[foundIdx] = peerCfg
	} else {
		peers = append(peers, peerCfg)
	}

	if onUpdate != nil {
		if err := onUpdate(displayName, region, publicIP, peers); err != nil {
			writeError(w, http.StatusInternalServerError, "保存服务器列表失败："+err.Error())
			return
		}
	}

	s.mu.Lock()
	s.cfg.Peers = peers
	s.overviewJSON = nil
	view := s.buildNodesConfigViewLocked()
	s.mu.Unlock()
	s.triggerRefresh()

	s.recordAudit(r.Context(), user, s.cfg.NodeID, "upsert_peer_node", nodeID,
		fmt.Sprintf("保存远端服务器 %s (%s)", nodeID, apiURL))
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeletePeer(w http.ResponseWriter, r *http.Request, user string) {
	nodeID := strings.TrimSpace(r.PathValue("nodeID"))
	if nodeID == "" || nodeID == s.cfg.NodeID {
		writeError(w, http.StatusBadRequest, "不能移除本机服务器")
		return
	}

	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.mu.RLock()
	displayName := s.cfg.DisplayName
	region := s.cfg.Region
	publicIP := s.cfg.PublicIP
	nextPeers := make([]config.PeerNodeConfig, 0, len(s.cfg.Peers))
	removed := false
	for _, p := range s.cfg.Peers {
		if p.NodeID == nodeID {
			removed = true
			continue
		}
		nextPeers = append(nextPeers, p)
	}
	onUpdate := s.onNodesConfigFn
	s.mu.RUnlock()

	if !removed {
		writeError(w, http.StatusNotFound, "未找到该远端服务器")
		return
	}

	if onUpdate != nil {
		if err := onUpdate(displayName, region, publicIP, nextPeers); err != nil {
			writeError(w, http.StatusInternalServerError, "移除服务器失败："+err.Error())
			return
		}
	}

	s.mu.Lock()
	s.cfg.Peers = nextPeers
	s.overviewJSON = nil
	view := s.buildNodesConfigViewLocked()
	s.mu.Unlock()
	s.triggerRefresh()

	s.recordAudit(r.Context(), user, s.cfg.NodeID, "delete_peer_node", nodeID,
		fmt.Sprintf("移除远端服务器 %s", nodeID))
	writeJSON(w, http.StatusOK, view)
}

// Peer cluster handlers
func (s *Server) handlePeerLive(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	local := s.local
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, local)
}

func (s *Server) handlePeerTimeline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	channelID := q.Get("channel_id")
	now := time.Now().Unix()
	toTS := parseInt64Param(q, "to", now)
	fromTS := parseInt64Param(q, "from", toTS-300)
	fromTS, toTS = s.clampTimelineWindow(fromTS, toTS)

	data, err := s.readTimeline(r.Context(), timelineKey{s.cfg.NodeID, channelID, fromTS, toTS, 0})
	if err != nil {
		status := http.StatusInternalServerError
		if err == errTimelineBusy {
			status = http.StatusServiceUnavailable
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handlePeerRestart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ChannelID string `json:"channel_id"`
		Operator  string `json:"operator"`
	}
	if err := decodeJSONBody(w, r, 1024, &body); err != nil || body.ChannelID == "" {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if !s.allowPeerMediaControl(w, r, body.ChannelID) {
		return
	}
	if s.restartFn == nil {
		writeError(w, http.StatusNotImplemented, "restart not configured")
		return
	}
	if err := s.restartFn(r.Context(), body.ChannelID); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.recordAudit(r.Context(), "peer:"+body.Operator, s.cfg.NodeID, "safe_single_restart", body.ChannelID,
		"由集群控制台发起的单路安全重启")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePeerChannelPower(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ChannelID string `json:"channel_id"`
		Action    string `json:"action"` // start | stop
		Operator  string `json:"operator"`
	}
	if err := decodeJSONBody(w, r, 1024, &body); err != nil || body.ChannelID == "" {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if body.Action != "start" && body.Action != "stop" {
		writeError(w, http.StatusBadRequest, "action must be start or stop")
		return
	}
	if !s.allowPeerMediaControl(w, r, body.ChannelID) {
		return
	}
	if s.powerFn == nil {
		writeError(w, http.StatusNotImplemented, "power control not configured")
		return
	}
	start := body.Action == "start"
	if err := s.powerFn(r.Context(), body.ChannelID, start); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	actionName := "stop_signal_stream"
	detail := "由集群控制台停止单路容器"
	if start {
		actionName = "start_signal_stream"
		detail = "由集群控制台启动单路容器"
	}
	s.recordAudit(r.Context(), "peer:"+body.Operator, s.cfg.NodeID, actionName, body.ChannelID, detail)
	s.triggerRefresh()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) allowPeerMediaControl(w http.ResponseWriter, r *http.Request, channelID string) bool {
	if r.Header.Get(cluster.PeerNodeHeader) != s.cfg.NodeID {
		writeError(w, http.StatusBadRequest, "peer target node ID required")
		return false
	}
	if s.isConfiguredChannel(s.cfg.NodeID, channelID) {
		return true
	}
	writeError(w, http.StatusNotFound, "media channel not configured on this node")
	return false
}

func (s *Server) handleChannelLogs(w http.ResponseWriter, r *http.Request, _ string) {
	nodeID := r.PathValue("nodeID")
	channelID := r.PathValue("channelID")
	if !s.isConfiguredChannel(nodeID, channelID) {
		writeError(w, http.StatusNotFound, "未找到该已配置通道")
		return
	}
	q := r.URL.Query()
	sinceSec := int(parseInt64Param(q, "since", 1800))
	tail := int(parseInt64Param(q, "tail", 300))
	if tail < 20 {
		tail = 20
	}
	if tail > 1000 {
		tail = 1000
	}
	hideRaw := q.Get("hide_stats")
	hideStats := hideRaw == "1" || hideRaw == "true"

	var raw string
	var err error
	if nodeID == s.cfg.NodeID {
		if s.logsFn == nil {
			writeError(w, http.StatusNotImplemented, "logs fetcher not configured")
			return
		}
		raw, err = s.logsFn(r.Context(), channelID, sinceSec, tail)
	} else {
		raw, err = s.clusterMgr.QueryPeerLogs(r.Context(), nodeID, channelID, sinceSec, tail)
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "日志读取失败："+err.Error())
		return
	}

	all := parseLogLines(raw)
	lines := all
	if hideStats {
		lines = make([]LogLine, 0, len(all))
		for _, l := range all {
			if !l.IsStats {
				lines = append(lines, l)
			}
		}
	} else if lines == nil {
		lines = []LogLine{}
	}
	writeJSON(w, http.StatusOK, ChannelLogsResponse{
		NodeID:     nodeID,
		ChannelID:  channelID,
		FetchedAt:  time.Now().Unix(),
		TotalLines: len(all),
		Lines:      lines,
	})
}

func (s *Server) handlePeerLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	channelID := q.Get("channel_id")
	if channelID == "" {
		writeError(w, http.StatusBadRequest, "channel_id required")
		return
	}
	if !s.allowPeerMediaControl(w, r, channelID) {
		return
	}
	if s.logsFn == nil {
		writeError(w, http.StatusNotImplemented, "logs fetcher not configured")
		return
	}
	sinceSec := int(parseInt64Param(q, "since", 1800))
	tail := int(parseInt64Param(q, "tail", 300))
	raw, err := s.logsFn(r.Context(), channelID, sinceSec, tail)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set(cluster.PeerChannelHeader, channelID)
	writeJSON(w, http.StatusOK, map[string]string{"raw": raw})
}

func (s *Server) handleChannelThumbnail(w http.ResponseWriter, r *http.Request, _ string) {
	nodeID := r.PathValue("nodeID")
	channelID := r.PathValue("channelID")
	label := r.URL.Query().Get("label")

	if nodeID == s.cfg.NodeID {
		if s.thumbnailFn != nil {
			if data, ct, ok := s.thumbnailFn(channelID); ok && len(data) > 0 {
				writeThumbnail(w, ct, data)
				return
			}
		}
	} else if !s.cfg.DemoMode {
		data, ct, err := s.clusterMgr.QueryPeerThumbnail(r.Context(), nodeID, channelID)
		if err == nil && len(data) > 0 {
			writeThumbnail(w, ct, data)
			return
		}
	}

	if s.cfg.DemoMode {
		sample, foundLabel := s.lookupLiveSample(nodeID, channelID)
		if label == "" {
			label = foundLabel
		}
		svg := preview.RenderDemoMonitorSVG(label, sample, time.Now())
		writeThumbnail(w, "image/svg+xml; charset=utf-8", svg)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePeerThumbnail(w http.ResponseWriter, r *http.Request) {
	channelID := r.URL.Query().Get("channel_id")
	w.Header().Set(cluster.PeerChannelHeader, channelID)
	if channelID == "" || s.thumbnailFn == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	data, ct, ok := s.thumbnailFn(channelID)
	if !ok || len(data) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeThumbnail(w, ct, data)
}

func (s *Server) lookupLiveSample(nodeID, channelID string) (model.ChannelSample, string) {
	s.mu.RLock()
	ov := s.overview
	s.mu.RUnlock()
	for _, g := range ov.Groups {
		for _, leg := range g.Legs {
			if leg.NodeID == nodeID && leg.ChannelID == channelID {
				return leg.Sample, g.Name
			}
		}
	}
	for _, n := range ov.Nodes {
		if n.NodeID == nodeID {
			if cs, ok := n.Channels[channelID]; ok {
				return cs, channelID
			}
		}
	}
	return model.ChannelSample{NodeID: nodeID, ChannelID: channelID}, channelID
}

func parseLogLines(raw string) []LogLine {
	var out []LogLine
	for line := range strings.SplitSeq(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		tsStr := ""
		text := trimmed
		if sp := strings.IndexByte(trimmed, ' '); sp > 0 {
			if parsed, err := time.Parse(time.RFC3339Nano, trimmed[:sp]); err == nil {
				tsStr = parsed.Local().Format("15:04:05")
				text = strings.TrimSpace(trimmed[sp+1:])
			}
		}
		isStats := strings.HasPrefix(text, "{") && strings.Contains(text, `"link"`)
		level := "info"
		if isStats {
			level = "stats"
		} else {
			lower := strings.ToLower(text)
			switch {
			case strings.Contains(lower, "dropped") || strings.Contains(lower, "error") || strings.Contains(lower, "disconnected") || strings.Contains(lower, "failed"):
				level = "error"
			case strings.Contains(lower, "warn") || strings.Contains(lower, "silent") || strings.Contains(lower, "lost"):
				level = "warn"
			case strings.Contains(lower, "accepted") || strings.Contains(lower, "connected") || strings.Contains(lower, "handshake"):
				level = "connect"
			}
		}
		out = append(out, LogLine{
			TS:      tsStr,
			Level:   level,
			IsStats: isStats,
			Text:    text,
		})
	}
	return out
}

type indexBootstrap struct {
	Auth     map[string]any  `json:"auth"`
	Overview json.RawMessage `json:"overview,omitempty"`
}

func (s *Server) serveBootstrapIndex(w http.ResponseWriter, r *http.Request, indexPrefix, indexSuffix []byte, hasHeadClose bool) {
	start := time.Now()
	authMap, authed := s.authStatusPayload(r)
	boot := indexBootstrap{Auth: authMap}
	if authed {
		if raw, updatedAt := s.overviewSnapshotJSON(); updatedAt > 0 && len(raw) > 0 {
			boot.Overview = json.RawMessage(raw)
		}
	}

	raw, err := json.Marshal(boot)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	setServerTiming(w, start)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if err != nil {
		_, _ = w.Write(indexPrefix)
		_, _ = w.Write(indexSuffix)
		return
	}
	// Go's json.Marshal escapes '<', '>', '&' as \u003c/\u003e/\u0026, safe inside <script>.
	const openTag = `<script id="__srt_cam_boot__" type="application/json">`
	const closeTag = `</script>`
	var buf bytes.Buffer
	buf.Grow(len(indexPrefix) + len(indexSuffix) + len(openTag) + len(closeTag) + len(raw) + 1)
	buf.Write(indexPrefix)
	buf.WriteString(openTag)
	buf.Write(raw)
	buf.WriteString(closeTag)
	if hasHeadClose {
		buf.WriteByte('\n')
		buf.Write(indexSuffix)
	}
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) spaHandler(assets fs.FS) http.Handler {
	sub, err := fs.Sub(assets, "dist")
	if err != nil {
		sub = assets
	}
	fileServer := http.FileServer(http.FS(sub))
	indexBytes, indexErr := fs.ReadFile(sub, "index.html")
	var indexPrefix, indexSuffix []byte
	hasHeadClose := false
	if indexErr == nil {
		if idx := bytes.Index(indexBytes, []byte("</head>")); idx >= 0 {
			indexPrefix = indexBytes[:idx]
			indexSuffix = indexBytes[idx:]
			hasHeadClose = true
		} else {
			indexPrefix = indexBytes
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if clean == "favicon.ico" {
			w.Header().Set("Cache-Control", "public, max-age=86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if clean == "" || clean == "index.html" {
			if indexErr != nil {
				http.NotFound(w, r)
				return
			}
			s.serveBootstrapIndex(w, r, indexPrefix, indexSuffix, hasHeadClose)
			return
		}
		if _, err := fs.Stat(sub, clean); err == nil {
			if strings.HasPrefix(clean, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			fileServer.ServeHTTP(w, r)
			return
		}
		// Fallback to bootstrapped index.html for client-side SPA routes
		if indexErr != nil {
			http.NotFound(w, r)
			return
		}
		s.serveBootstrapIndex(w, r, indexPrefix, indexSuffix, hasHeadClose)
	})
}

func findSignalGroup(sheet *config.EventSheet, groupID string) *config.SignalGroupConfig {
	for i := range sheet.SignalGroups {
		if sheet.SignalGroups[i].ID == groupID {
			return &sheet.SignalGroups[i]
		}
	}
	return nil
}

func (s *Server) recordAudit(ctx context.Context, username, nodeID, action, target, detail string) {
	_ = s.store.InsertAudit(ctx, model.AuditEntry{
		Username: username,
		NodeID:   nodeID,
		Action:   action,
		Target:   target,
		Detail:   detail,
	})
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes)).Decode(dst)
}

func parseInt64Param(q url.Values, key string, fallback int64) int64 {
	raw := q.Get(key)
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return fallback
	}
	return v
}

func writeThumbnail(w http.ResponseWriter, contentType string, data []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeRawJSON(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// NewFeishuTestFunc creates a helper callback to send a diagnostic test card.
func NewFeishuTestFunc(cfg config.NodeConfig) func(context.Context) error {
	if !cfg.Feishu.Enabled || cfg.Feishu.WebhookURL == "" {
		return nil
	}
	sender := notify.NewWebhookSender(cfg.Feishu.WebhookURL, cfg.Feishu.Secret)
	return func(ctx context.Context) error {
		return sender.Send(ctx, notify.FeishuCard{
			Title:    fmt.Sprintf("[测试] SRT-CAM 告警连通正常 · %s", cfg.DisplayName),
			Template: "blue",
			Lines: []string{
				fmt.Sprintf("**节点**：%s (%s)", cfg.DisplayName, cfg.NodeID),
				fmt.Sprintf("**时间**：%s", time.Now().Format("2006-01-02 15:04:05")),
				"**状态**：Webhook 连通正常",
			},
			LinkURL: cfg.Feishu.DashboardBaseURL,
		})
	}
}
