package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/diagnosis"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

const (
	PeerNodeHeader    = "X-SRT-Node-ID"
	PeerChannelHeader = "X-SRT-Channel-ID"
	PeerTimeHeader    = "X-SRT-Server-Time-Ms"
)

// PeerTimelinePayload is the response returned by a peer node's GET /api/peer/timeline endpoint.
type PeerTimelinePayload struct {
	NodeID    string                `json:"node_id"`
	ChannelID string                `json:"channel_id,omitempty"`
	Channel   []model.ChannelSample `json:"channel"`
	Host      []model.HostSample    `json:"host"`
}

// Manager polls arbitrary N peer VPS nodes and proxies timeline/restart calls cleanly.
type Manager struct {
	cfg        config.NodeConfig
	httpClient *http.Client
	startedAt  time.Time

	mu           sync.RWMutex
	peerRevision uint64
	peers        map[string]model.NodeLiveStatus
	demoStopped  map[string]bool
}

// NewManager creates a multi-VPS cluster aggregator for all configured peers.
func NewManager(cfg config.NodeConfig) *Manager {
	m := &Manager{
		cfg: cfg,
		httpClient: &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		startedAt:    time.Now(),
		peerRevision: uint64(time.Now().UnixMilli()),
		peers:        make(map[string]model.NodeLiveStatus),
		demoStopped:  make(map[string]bool),
	}
	for _, p := range cfg.Peers {
		m.peers[p.NodeID] = model.NodeLiveStatus{
			NodeID:      p.NodeID,
			DisplayName: p.DisplayName,
			Region:      p.Region,
			PublicIP:    p.PublicIP,
			Online:      false,
			Error:       "waiting for first poll",
			Channels:    map[string]model.ChannelSample{},
		}
	}
	return m
}

// UpdatePeers hot-reloads the configured remote peer list and reconciles cached live statuses.
func (m *Manager) UpdatePeers(peers []config.PeerNodeConfig) {
	cp := make([]config.PeerNodeConfig, len(peers))
	copy(cp, peers)

	m.mu.Lock()
	defer m.mu.Unlock()
	previous := make(map[string]config.PeerNodeConfig, len(m.cfg.Peers))
	for _, p := range m.cfg.Peers {
		previous[p.NodeID] = p
	}
	m.cfg.Peers = cp
	changed := len(cp) != len(previous)

	keep := make(map[string]bool, len(cp))
	for _, p := range cp {
		keep[p.NodeID] = true
		if cur, ok := m.peers[p.NodeID]; ok && previous[p.NodeID].APIURL == p.APIURL && previous[p.NodeID].APIToken == p.APIToken {
			cur.DisplayName = p.DisplayName
			cur.Region = p.Region
			cur.PublicIP = p.PublicIP
			m.peers[p.NodeID] = cur
		} else {
			changed = true
			m.peers[p.NodeID] = model.NodeLiveStatus{
				NodeID:      p.NodeID,
				DisplayName: p.DisplayName,
				Region:      p.Region,
				PublicIP:    p.PublicIP,
				Online:      false,
				Error:       "正在连接...",
				Channels:    map[string]model.ChannelSample{},
			}
		}
	}
	for id := range m.peers {
		if !keep[id] {
			delete(m.peers, id)
		}
	}
	if changed {
		m.peerRevision++
	}
}

func (m *Manager) peersList() []config.PeerNodeConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := make([]config.PeerNodeConfig, len(m.cfg.Peers))
	copy(cp, m.cfg.Peers)
	return cp
}

// PollPeers refreshes live status from all configured peers concurrently.
func (m *Manager) PollPeers(ctx context.Context, sheet config.EventSheet) {
	peers := m.peersList()
	if len(peers) == 0 {
		return
	}
	if m.cfg.DemoMode {
		m.simulateDemoPeers(sheet)
		return
	}
	var wg sync.WaitGroup
	for _, p := range peers {
		wg.Add(1)
		go func(peer config.PeerNodeConfig) {
			defer wg.Done()
			st := m.fetchPeerLive(ctx, peer)
			m.mu.Lock()
			for _, current := range m.cfg.Peers {
				if current == peer {
					m.peers[peer.NodeID] = st
					break
				}
			}
			m.mu.Unlock()
		}(p)
	}
	wg.Wait()
}

// SnapshotAll reads the statuses and their configuration revision together.
// A reload must never label old telemetry with a new history identity.
func (m *Manager) SnapshotAll(local model.NodeLiveStatus) (map[string]model.NodeLiveStatus, uint64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]model.NodeLiveStatus, len(m.peers)+1)
	for id, st := range m.peers {
		out[id] = st
	}
	out[local.NodeID] = local
	return out, m.peerRevision
}

// CheckPrimaryHealthy returns true if PrimaryMonitorURL responds 200 OK (used by backup watchdogs).
func (m *Manager) CheckPrimaryHealthy(ctx context.Context) bool {
	if m.cfg.IsPrimaryMonitor || strings.TrimSpace(m.cfg.PrimaryMonitorURL) == "" {
		return true
	}
	endpoint := strings.TrimRight(m.cfg.PrimaryMonitorURL, "/") + "/api/peer/healthz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false
	}
	token := m.cfg.ClusterToken
	for _, peer := range m.peersList() {
		if strings.TrimRight(peer.APIURL, "/") == strings.TrimRight(m.cfg.PrimaryMonitorURL, "/") {
			token = peer.APIToken
			req.Header.Set(PeerNodeHeader, peer.NodeID)
			break
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// PeerRevision keeps in-flight reads separate across hot reloads, including
// an endpoint or token change for the same node ID.
func (m *Manager) PeerRevision() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.peerRevision
}

type transientTimelineError struct{ error }

// RetryableTimelineError excludes authentication, identity and schema errors.
func RetryableTimelineError(err error) bool {
	var transient transientTimelineError
	var network net.Error
	return errors.As(err, &transient) || (errors.As(err, &network) && network.Timeout()) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// QueryPeerTimeline fetches historical channel + host samples from a remote peer VPS.
func (m *Manager) QueryPeerTimeline(ctx context.Context, nodeID, channelID string, fromTS, toTS int64) (PeerTimelinePayload, error) {
	if m.cfg.DemoMode {
		return m.simulateDemoPeerTimeline(nodeID, channelID, fromTS, toTS), nil
	}
	peer, ok := m.findPeer(nodeID)
	if !ok {
		return PeerTimelinePayload{}, fmt.Errorf("peer node %q not configured", nodeID)
	}
	q := url.Values{}
	q.Set("channel_id", channelID)
	q.Set("from", fmt.Sprintf("%d", fromTS))
	q.Set("to", fmt.Sprintf("%d", toTS))
	endpoint := strings.TrimRight(peer.APIURL, "/") + "/api/peer/timeline?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return PeerTimelinePayload{}, err
	}
	req.Header.Set("Authorization", "Bearer "+peer.APIToken)
	req.Header.Set(PeerNodeHeader, peer.NodeID)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return PeerTimelinePayload{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("peer %s timeline HTTP %d", nodeID, resp.StatusCode)
		switch resp.StatusCode {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
			http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			if resp.Header.Get("Retry-After") == "" {
				err = transientTimelineError{err}
			}
		}
		return PeerTimelinePayload{}, err
	}
	var payload PeerTimelinePayload
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 24<<20)).Decode(&payload); err != nil {
		return PeerTimelinePayload{}, err
	}
	if payload.NodeID != nodeID || (payload.ChannelID != "" && payload.ChannelID != channelID) {
		return PeerTimelinePayload{}, fmt.Errorf("peer %s timeline response node ID mismatch", nodeID)
	}
	for _, sample := range payload.Channel {
		if sample.NodeID != nodeID || sample.ChannelID != channelID {
			return PeerTimelinePayload{}, fmt.Errorf("peer %s timeline response channel identity mismatch", nodeID)
		}
	}
	for _, sample := range payload.Host {
		if sample.NodeID != nodeID {
			return PeerTimelinePayload{}, fmt.Errorf("peer %s timeline response host identity mismatch", nodeID)
		}
	}
	return payload, nil
}

// RestartPeerChannel proxies an authenticated single-channel restart request to a remote peer VPS.
func (m *Manager) RestartPeerChannel(ctx context.Context, nodeID, channelID, operator string) error {
	if m.cfg.DemoMode {
		return nil
	}
	peer, ok := m.findPeer(nodeID)
	if !ok {
		return fmt.Errorf("peer node %q not configured", nodeID)
	}
	if err := m.verifyControlTarget(ctx, peer); err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{
		"channel_id": channelID,
		"operator":   operator,
	})
	endpoint := strings.TrimRight(peer.APIURL, "/") + "/api/peer/restart"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+peer.APIToken)
	req.Header.Set(PeerNodeHeader, peer.NodeID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("peer %s restart HTTP %d", nodeID, resp.StatusCode)
	}
	return nil
}

// SetPeerChannelPower proxies an authenticated single-channel start/stop command to a remote peer VPS.
func (m *Manager) SetPeerChannelPower(ctx context.Context, nodeID, channelID string, start bool, operator string) error {
	if m.cfg.DemoMode {
		m.mu.Lock()
		key := nodeID + "/" + channelID
		if start {
			delete(m.demoStopped, key)
		} else {
			m.demoStopped[key] = true
		}
		m.mu.Unlock()
		return nil
	}
	peer, ok := m.findPeer(nodeID)
	if !ok {
		return fmt.Errorf("peer node %q not configured", nodeID)
	}
	if err := m.verifyControlTarget(ctx, peer); err != nil {
		return err
	}
	action := "stop"
	if start {
		action = "start"
	}
	body, _ := json.Marshal(map[string]string{
		"channel_id": channelID,
		"action":     action,
		"operator":   operator,
	})
	endpoint := strings.TrimRight(peer.APIURL, "/") + "/api/peer/channel-power"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+peer.APIToken)
	req.Header.Set(PeerNodeHeader, peer.NodeID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("peer %s %s HTTP %d", nodeID, action, resp.StatusCode)
	}
	return nil
}

func (m *Manager) verifyControlTarget(ctx context.Context, peer config.PeerNodeConfig) error {
	endpoint := strings.TrimRight(peer.APIURL, "/") + "/api/peer/healthz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+peer.APIToken)
	req.Header.Set(PeerNodeHeader, peer.NodeID)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get(PeerNodeHeader) != peer.NodeID {
		return fmt.Errorf("peer %s did not verify its control target (HTTP %d)", peer.NodeID, resp.StatusCode)
	}
	return nil
}

// QueryPeerLogs fetches raw container logs from a remote peer VPS via GET /api/peer/logs.
func (m *Manager) QueryPeerLogs(ctx context.Context, nodeID, channelID string, sinceSec, tail int) (string, error) {
	if m.cfg.DemoMode {
		now := time.Now().UTC()
		return fmt.Sprintf("%s [%s/%s] Accepted SRT source connection (backup path)\n%s [%s/%s] FLOW 12.2 Mb/s · 0 drops · 0 restarts",
			now.Add(-900*time.Second).Format(time.RFC3339), nodeID, channelID,
			now.Add(-5*time.Second).Format(time.RFC3339), nodeID, channelID), nil
	}
	peer, ok := m.findPeer(nodeID)
	if !ok {
		return "", fmt.Errorf("peer node %q not configured", nodeID)
	}
	q := url.Values{}
	q.Set("channel_id", channelID)
	q.Set("since", fmt.Sprintf("%d", sinceSec))
	q.Set("tail", fmt.Sprintf("%d", tail))
	endpoint := strings.TrimRight(peer.APIURL, "/") + "/api/peer/logs?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+peer.APIToken)
	req.Header.Set(PeerNodeHeader, peer.NodeID)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("peer %s logs HTTP %d", nodeID, resp.StatusCode)
	}
	if resp.Header.Get(PeerNodeHeader) != nodeID || resp.Header.Get(PeerChannelHeader) != channelID {
		return "", fmt.Errorf("peer %s logs response identity mismatch", nodeID)
	}
	var payload struct {
		Raw string `json:"raw"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 16<<20)).Decode(&payload); err != nil {
		return "", err
	}
	return payload.Raw, nil
}

// QueryPeerThumbnail fetches a recent keyframe JPEG/PNG thumbnail from a remote peer VPS.
// Returns (nil, "", nil) if the peer has no preview thumbnail available (HTTP 204).
func (m *Manager) QueryPeerThumbnail(ctx context.Context, nodeID, channelID string) ([]byte, string, error) {
	peer, ok := m.findPeer(nodeID)
	if !ok {
		return nil, "", fmt.Errorf("peer node %q not configured", nodeID)
	}
	q := url.Values{}
	q.Set("channel_id", channelID)
	endpoint := strings.TrimRight(peer.APIURL, "/") + "/api/peer/thumbnail?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+peer.APIToken)
	req.Header.Set(PeerNodeHeader, peer.NodeID)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound {
		return nil, "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("peer %s thumbnail HTTP %d", nodeID, resp.StatusCode)
	}
	if resp.Header.Get(PeerNodeHeader) != nodeID || resp.Header.Get(PeerChannelHeader) != channelID {
		return nil, "", fmt.Errorf("peer %s thumbnail response identity mismatch", nodeID)
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(http.MaxBytesReader(nil, resp.Body, 2<<20)); err != nil {
		return nil, "", err
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/jpeg"
	}
	return buf.Bytes(), ct, nil
}

func (m *Manager) findPeer(nodeID string) (config.PeerNodeConfig, bool) {
	for _, p := range m.peersList() {
		if p.NodeID == nodeID {
			return p, true
		}
	}
	return config.PeerNodeConfig{}, false
}

func (m *Manager) fetchPeerLive(ctx context.Context, peer config.PeerNodeConfig) model.NodeLiveStatus {
	fallback := model.NodeLiveStatus{
		NodeID:      peer.NodeID,
		DisplayName: peer.DisplayName,
		Region:      peer.Region,
		PublicIP:    peer.PublicIP,
		Online:      false,
		UpdatedAt:   time.Now().Unix(),
		Channels:    map[string]model.ChannelSample{},
	}
	endpoint := strings.TrimRight(peer.APIURL, "/") + "/api/peer/live"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		fallback.Error = err.Error()
		return fallback
	}
	req.Header.Set("Authorization", "Bearer "+peer.APIToken)
	req.Header.Set(PeerNodeHeader, peer.NodeID)
	sent := time.Now()
	resp, err := m.httpClient.Do(req)
	if err != nil {
		fallback.Error = err.Error()
		return fallback
	}
	received := time.Now()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fallback.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return fallback
	}
	var st model.NodeLiveStatus
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4<<20)).Decode(&st); err != nil {
		fallback.Error = err.Error()
		return fallback
	}
	if st.NodeID != peer.NodeID {
		fallback.Error = "管理接口返回的节点标识不符"
		return fallback
	}
	if st.DisplayName == "" {
		st.DisplayName = peer.DisplayName
	}
	if st.Region == "" {
		st.Region = peer.Region
	}
	if st.PublicIP == "" {
		st.PublicIP = peer.PublicIP
	}
	st.Online = true
	st.Error = ""
	// A reachable API can still serve an old snapshot when its collector stalls.
	maxAgeSec := int64(max(30, 3*m.cfg.SampleIntervalSec+3))
	peerNow := received.Unix()
	st.ClockSkewMs = nil
	if stamp, err := strconv.ParseInt(resp.Header.Get(PeerTimeHeader), 10, 64); err == nil && stamp > 0 {
		midpoint := sent.Add(received.Sub(sent) / 2)
		offset := stamp - midpoint.UnixMilli()
		st.ClockSkewMs = &offset
		peerNow = stamp / 1000
	}
	ageSec := peerNow - st.UpdatedAt
	if st.UpdatedAt <= 0 || ageSec > maxAgeSec || ageSec < -maxAgeSec {
		st.Channels = nil
		st.Host = model.HostSample{}
		st.Error = "节点遥测时间无效或已过期"
	}
	if st.Host.NodeID != peer.NodeID {
		st.Host = model.HostSample{}
	}
	for id, sample := range st.Channels {
		if sample.NodeID != peer.NodeID || sample.ChannelID != id ||
			(sample.Timestamp > 0 && (peerNow-sample.Timestamp > maxAgeSec || sample.Timestamp-peerNow > maxAgeSec)) {
			delete(st.Channels, id)
		}
	}
	return st
}

func (m *Manager) simulateDemoPeers(sheet config.EventSheet) {
	now := time.Now()
	elapsed := now.Sub(m.startedAt).Seconds()

	for pIdx, peer := range m.peersList() {
		host := model.HostSample{
			Timestamp:       now.Unix(),
			NodeID:          peer.NodeID,
			CPUPercent:      11.0 + 3.0*math.Cos(elapsed/14.0+float64(pIdx)),
			MemPercent:      27.0 + float64(pIdx)*3,
			NetRxMbps:       36.0 + 1.5*math.Sin(elapsed/8.0),
			NetTxMbps:       35.9 + 1.5*math.Sin(elapsed/8.0),
			UDPRcvbufErrors: 0,
			Load1:           0.28,
		}
		chans := make(map[string]model.ChannelSample)
		for idx, grp := range sheet.SignalGroups {
			for _, leg := range grp.Legs {
				if leg.NodeID != peer.NodeID {
					continue
				}
				baseRate := 12.1 + float64(idx%3)*1.4
				srcPeerIP := fmt.Sprintf("198.51.100.%d", 61+idx+pIdx)
				dstPeerIP := leg.TargetAddr
				if dstPeerIP == "" {
					dstPeerIP = fmt.Sprintf("203.0.113.%d", 31+idx+pIdx)
				}
				if grp.Direction == model.DirectionHubToVenue {
					srcPeerIP = fmt.Sprintf("203.0.113.%d", 31+idx+pIdx)
					dstPeerIP = fmt.Sprintf("198.51.100.%d", 71+idx+pIdx)
				}
				m.mu.RLock()
				stopped := !grp.IsEnabled() || m.demoStopped[peer.NodeID+"/"+leg.ChannelID]
				m.mu.RUnlock()

				procState := "running"
				uptime := 86400*6 + int64(elapsed)
				if stopped {
					procState = "exited"
					uptime = 0
				}

				nowMs := now.UnixMilli()
				s := model.ChannelSample{
					Timestamp:             now.Unix(),
					NodeID:                peer.NodeID,
					ChannelID:             leg.ChannelID,
					Mode:                  model.ModeSRTRelay,
					ProcessState:          procState,
					RestartCount:          0,
					UptimeSec:             uptime,
					EngineVersion:         "srt-engine/4.0.1",
					InstanceID:            fmt.Sprintf("peer%02d0000000000000000000000%04d", pIdx+1, idx+1),
					SampledAtMs:           nowMs - 140,
					FetchedAtMs:           nowMs,
					StatsAgeMs:            140,
					StatsStatus:           "ok",
					EgressRemoteRcvStatus: "unsupported",
					AppConservationOK:     true,
					HasNativeStats:        !stopped,
					PathMedium:            "WAN",
					SrcBufReqBytes:        33554432,
					SrcBufEffBytes:        33554432,
					DstBufReqBytes:        33554432,
					DstBufEffBytes:        33554432,
					QueueCap:              512,
				}
				if !stopped && grp.ExpectedActive {
					s.SrcPeerIP = srcPeerIP
					s.DstPeerIP = dstPeerIP
					s.SrcConnected = true
					s.DstConnected = true
					s.SrcMbps = baseRate + 0.25*math.Cos(elapsed/6.0+float64(idx))
					s.IngestLogicalMbps = s.SrcMbps
					s.IngestPathMbps = s.SrcMbps
					s.DstMbps = s.SrcMbps
					s.EgressLogicalMbps = s.DstMbps
					s.EgressPathMbps = s.DstMbps
					s.SrcPackets = int64(s.SrcMbps * 180)
					s.DstPackets = int64(s.DstMbps * 180)
					s.AppRxOKPkts = s.SrcPackets
					s.AppSentPkts = s.DstPackets
					s.SrcBytes = int64(s.SrcMbps * 250000)
					s.DstBytes = int64(s.DstMbps * 250000)
					s.AppRxOKBytes = s.SrcBytes
					s.AppSentBytes = s.DstBytes
					s.QueueDepth = 2
					s.QueuePeak = 5
					s.SrcRTTMs = 37.0 + 3.5*math.Sin(elapsed/8.0+float64(pIdx))
					s.DstRTTMs = 43.0 + 4.0*math.Cos(elapsed/9.0+float64(pIdx))
					s.SrcBufMs = 42.0 + 6.0*math.Sin(elapsed/7.0+float64(pIdx))
					s.DstBufMs = 14.0 + 3.0*math.Cos(elapsed/8.0+float64(pIdx))
					s.SrcTSBPDMs = 240
					s.SrcLinkBWMbps = 48.0 + 4.0*math.Sin(elapsed/20.0+float64(pIdx))
					s.DstLinkBWMbps = 44.0 + 3.5*math.Cos(elapsed/22.0+float64(pIdx))
					s.SrcMaxBWMbps = 1000
					s.DstMaxBWMbps = 1000
					s.IngestTS = &model.TSContinuitySample{TSPackets: s.SrcPackets * 7, ActivePIDs: 4, HasTSLock: true}
					s.EgressTS = &model.TSContinuitySample{TSPackets: s.DstPackets * 7, ActivePIDs: 4, HasTSLock: true}
					if idx%2 == 0 {
						s.VideoFPS = 59.94
					} else {
						s.VideoFPS = 50
					}
					s.VideoResolution = "1920x1080"
					s.VideoCodec = "H.264"
					s.AudioCodec = "AAC"
					s.AudioSampleRate = 48000
					s.AudioChannels = "stereo"
					s.AudioBitrateKbps = 192
					s.AudioTracks = 1
					s.AudioDetail = "音轨 #1: AAC · 48 kHz · stereo · 192 kb/s"
					if grp.ID == "16mv-1" && leg.Role == "primary" {
						s.SrcLost = 1
						s.SrcRetrans = 1
					}
				}
				diagnosis.DiagnoseSample(&s, host, diagnosis.ChannelContext{
					SignalName:     grp.Name,
					DirectionLabel: sheet.DirectionLabel(grp.Direction),
					Carrier:        leg.Carrier,
					SrcDevice:      leg.SrcDevice,
					DstDevice:      leg.DstDevice,
					StreamDisabled: !grp.IsEnabled(),
					ExpectedActive: grp.ExpectedActive,
					PrevRestarts:   0,
				}, m.cfg.Thresholds)
				chans[leg.ChannelID] = s
			}
		}
		m.mu.Lock()
		m.peers[peer.NodeID] = model.NodeLiveStatus{
			NodeID:      peer.NodeID,
			DisplayName: peer.DisplayName,
			Region:      peer.Region,
			PublicIP:    peer.PublicIP,
			Online:      true,
			UpdatedAt:   now.Unix(),
			Host:        host,
			Channels:    chans,
		}
		m.mu.Unlock()
	}
}

func (m *Manager) simulateDemoPeerTimeline(nodeID, channelID string, fromTS, toTS int64) PeerTimelinePayload {
	step := int64(5)
	if toTS-fromTS > 3600 {
		step = (toTS - fromTS) / 360
	}
	if step < 2 {
		step = 2
	}
	var chs []model.ChannelSample
	var hosts []model.HostSample
	for ts := fromTS; ts <= toTS; ts += step {
		t := float64(ts)
		rate := 12.2 + 0.25*math.Cos(t/12.0)
		cs := model.ChannelSample{
			Timestamp:      ts,
			NodeID:         nodeID,
			ChannelID:      channelID,
			Mode:           model.ModeSRTRelay,
			ProcessState:   "running",
			RestartCount:   0,
			SrcConnected:   true,
			DstConnected:   true,
			SrcMbps:        rate,
			DstMbps:        rate,
			SrcPackets:     int64(rate * 90 * float64(step)),
			DstPackets:     int64(rate * 90 * float64(step)),
			SrcBytes:       int64(rate * 125000 * float64(step)),
			DstBytes:       int64(rate * 125000 * float64(step)),
			SrcRTTMs:       41.0 + 3.0*math.Sin(t/18.0),
			DstRTTMs:       46.0 + 3.5*math.Cos(t/22.0),
			SrcBufMs:       46.0 + 5.0*math.Sin(t/15.0),
			DstBufMs:       15.0 + 2.5*math.Cos(t/17.0),
			SrcTSBPDMs:     240,
			SrcLinkBWMbps:  48.0 + 3.5*math.Sin(t/40.0),
			DstLinkBWMbps:  44.0 + 3.0*math.Cos(t/45.0),
			SrcMaxBWMbps:   1000,
			DstMaxBWMbps:   1000,
			PathMedium:     "WAN",
			HasNativeStats: true,
			FaultCode:      model.FaultHealthy,
			FaultLayer:     "none",
			FaultSummary:   "备路正常 · 0 弃包 / 0 重启",
		}
		chs = append(chs, cs)
		hosts = append(hosts, model.HostSample{
			Timestamp:  ts,
			NodeID:     nodeID,
			CPUPercent: 11.5 + 2.0*math.Sin(t/30.0),
			MemPercent: 28.0,
			NetRxMbps:  36.0,
			NetTxMbps:  36.0,
		})
	}
	return PeerTimelinePayload{NodeID: nodeID, Channel: chs, Host: hosts}
}
