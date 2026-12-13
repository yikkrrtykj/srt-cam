package cluster

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestPollPeersDoesNotReuseMissingOrMismatchedTelemetry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		httpStatus int
		nodeID     string
		sampleNode string
		age        time.Duration
		wantOnline bool
		wantSample bool
	}{
		{"fresh peer", http.StatusOK, "backup", "backup", 0, true, true},
		{"API unavailable", http.StatusServiceUnavailable, "backup", "backup", 0, false, false},
		{"wrong node", http.StatusOK, "other", "other", 0, false, false},
		{"wrong channel owner", http.StatusOK, "backup", "other", 0, true, false},
		{"old snapshot", http.StatusOK, "backup", "backup", time.Minute, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.httpStatus)
				_ = json.NewEncoder(w).Encode(model.NodeLiveStatus{
					NodeID: tc.nodeID, UpdatedAt: time.Now().Add(-tc.age).Unix(),
					Channels: map[string]model.ChannelSample{
						"srt-cam1": {ChannelID: "srt-cam1", NodeID: tc.sampleNode, FaultCode: model.FaultHealthy},
					},
				})
			}))
			defer server.Close()

			cfg := config.DefaultNodeConfig()
			cfg.Peers = []config.PeerNodeConfig{{NodeID: "backup", APIURL: server.URL}}
			manager := NewManager(cfg)
			manager.peers["backup"] = model.NodeLiveStatus{
				NodeID: "backup", Online: true,
				Channels: map[string]model.ChannelSample{"srt-cam1": {FaultCode: model.FaultHealthy}},
			}
			manager.PollPeers(context.Background(), config.EventSheet{})
			nodes, _ := manager.SnapshotAll(model.NodeLiveStatus{NodeID: "primary"})
			status := nodes["backup"]
			_, hasSample := status.Channels["srt-cam1"]
			if status.Online != tc.wantOnline || hasSample != tc.wantSample {
				t.Fatalf("unexpected status: %+v", status)
			}
		})
	}
}

func TestPeerSnapshotAgeUsesPeerClock(t *testing.T) {
	peerNow := time.Now().Add(90 * time.Second)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(PeerNodeHeader) != "backup" {
			t.Error("missing target node identity")
		}
		w.Header().Set(PeerTimeHeader, strconv.FormatInt(peerNow.UnixMilli(), 10))
		_ = json.NewEncoder(w).Encode(model.NodeLiveStatus{
			NodeID: "backup", UpdatedAt: peerNow.Unix(),
			Channels: map[string]model.ChannelSample{
				"current": {NodeID: "backup", ChannelID: "current", Timestamp: peerNow.Unix()},
				"old":     {NodeID: "backup", ChannelID: "old", Timestamp: peerNow.Add(-time.Minute).Unix()},
			},
		})
	}))
	defer server.Close()
	cfg := config.DefaultNodeConfig()
	cfg.Peers = []config.PeerNodeConfig{{NodeID: "backup", APIURL: server.URL}}
	m := NewManager(cfg)
	m.PollPeers(context.Background(), config.EventSheet{})
	nodes, _ := m.SnapshotAll(model.NodeLiveStatus{NodeID: cfg.NodeID})
	status := nodes["backup"]
	if !status.Online || len(status.Channels) != 1 || status.Channels["current"].ChannelID == "" ||
		status.ClockSkewMs == nil || *status.ClockSkewMs < 85_000 || *status.ClockSkewMs > 95_000 {
		t.Fatalf("unexpected peer status: %+v", status)
	}
}

func TestOpaquePeerResponsesAndControlRequireIdentity(t *testing.T) {
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("unverified peer must not receive a write")
		}
		w.Header().Set(PeerNodeHeader, "wrong")
		w.Header().Set(PeerChannelHeader, "same-name")
		_, _ = w.Write([]byte(`{"raw":"different node"}`))
	}))
	defer peer.Close()
	cfg := config.DefaultNodeConfig()
	cfg.Peers = []config.PeerNodeConfig{{NodeID: "backup", APIURL: peer.URL}}
	m := NewManager(cfg)
	ctx := context.Background()
	if _, err := m.QueryPeerLogs(ctx, "backup", "same-name", 60, 10); err == nil {
		t.Error("logs accepted the wrong node")
	}
	if _, _, err := m.QueryPeerThumbnail(ctx, "backup", "same-name"); err == nil {
		t.Error("thumbnail accepted the wrong node")
	}
	if err := m.SetPeerChannelPower(ctx, "backup", "same-name", false, "fixture"); err == nil {
		t.Error("management route accepted the wrong node")
	}
}
