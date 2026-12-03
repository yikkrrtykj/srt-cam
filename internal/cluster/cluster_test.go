package cluster

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
			status := manager.SnapshotAll(model.NodeLiveStatus{NodeID: "primary"})["backup"]
			_, hasSample := status.Channels["srt-cam1"]
			if status.Online != tc.wantOnline || hasSample != tc.wantSample {
				t.Fatalf("unexpected status: %+v", status)
			}
		})
	}
}
