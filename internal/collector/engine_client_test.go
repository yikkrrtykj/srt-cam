package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/diagnosis"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestEngineClientFetchDeltaRestartAndDiagnosis(t *testing.T) {
	var mu sync.Mutex
	curStats := EngineStats{
		EngineVersion: "srt-engine/4.0.0",
		SRTVersion:    "1.5.4",
		ChannelID:     "srt-cam1",
		TSUnix:        1730000000,
		UptimeSec:     120,
		SampleSeq:     10,
		VideoFPS:      59.94,
		Ingest: EngineLegStats{
			Connected:       true,
			PeerIP:          "198.51.100.41",
			Encrypted:       true,
			IsBonding:       true,
			BondingMode:     "broadcast",
			ReconnectsTotal: 1,
			Mbps:            10.2,
			RTTMs:           38.4,
			BufMs:           46,
			TSBPDMs:         250,
			LinkBWMbps:      55.0,
			MaxBWMbps:       1000,
			PktTotal:        10000,
			ByteTotal:       13160000,
			PktLostTotal:    20,
			PktRetransTotal: 20,
			PktDroppedTotal: 0,
			PktBelatedTotal: 1,
			BondingMembers: []EngineBondingMember{
				{SocketID: 101, PeerIP: "198.51.100.41", Status: "running", Weight: 2, RTTMs: 38.4, Mbps: 10.2, PktLostTotal: 12},
				{SocketID: 102, PeerIP: "198.51.100.42", Status: "running", Weight: 1, RTTMs: 41.2, Mbps: 10.2, PktLostTotal: 8},
			},
		},
		Egress: EngineLegStats{
			Connected:       true,
			PeerIP:          "203.0.113.21",
			Mbps:            10.2,
			RTTMs:           44.0,
			BufMs:           14,
			PktTotal:        10000,
			ByteTotal:       13160000,
			PktLostTotal:    5,
			PktRetransTotal: 5,
			PktDroppedTotal: 0,
		},
		App: EngineAppStats{
			SentOKPkts:    10000,
			SentOKBytes:   13160000,
			SendErrPkts:   0,
			QueueDropPkts: 0,
			QueueDepth:    2,
			QueueCap:      512,
		},
		SocketBuf: EngineSocketBuf{
			SrcReqBytes: 33554432,
			SrcEffBytes: 212992,
			DstReqBytes: 33554432,
			DstEffBytes: 33554432,
			Capped:      true,
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stats" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		snap := curStats
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
	}))
	defer srv.Close()

	client := &http.Client{Timeout: 1 * time.Second}
	tracker := NewEngineDeltaTracker()
	ctx := context.Background()

	// Poll 1: baseline establishment (no lifetime counter spike dumped into interval)
	st1, err := FetchEngineStats(ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("poll 1 failed: %v", err)
	}
	s1 := model.ChannelSample{ProcessState: "running"}
	tracker.Apply("srt-cam1", st1, &s1)
	if !s1.HasNativeStats || s1.EngineVersion != "srt-engine/4.0.0" {
		t.Fatalf("unexpected sample 1 header: %+v", s1)
	}
	if s1.SrcPackets != 0 || s1.AppSentPkts != 0 {
		t.Fatalf("first baseline poll must not dump lifetime totals as 2s delta: src=%d app=%d", s1.SrcPackets, s1.AppSentPkts)
	}
	if !s1.BufCapped || s1.SrcBufEffBytes != 212992 || s1.SrcBufReqBytes != 33554432 {
		t.Fatalf("expected socket buf capping reported: %+v", s1)
	}
	if s1.BondingMode != "broadcast" || len(s1.BondingMembers) != 2 {
		t.Fatalf("expected 2 broadcast bonding members, got mode=%q members=%+v", s1.BondingMode, s1.BondingMembers)
	}
	if !s1.Encrypted || s1.VideoFPS != 59.94 {
		t.Fatalf("expected encrypted=true and video_fps=59.94, got enc=%v fps=%v", s1.Encrypted, s1.VideoFPS)
	}

	// Poll 2: advance cumulative totals + inject egress app send error & queue drops
	mu.Lock()
	curStats.SampleSeq = 11
	curStats.UptimeSec = 122
	curStats.Ingest.PktTotal += 1800
	curStats.Ingest.ByteTotal += 1800 * 1316
	curStats.Ingest.PktLostTotal += 4
	curStats.Ingest.PktRetransTotal += 4
	curStats.Egress.PktTotal += 1790
	curStats.Egress.ByteTotal += 1790 * 1316
	curStats.App.SentOKPkts += 1790
	curStats.App.SentOKBytes += 1790 * 1316
	curStats.App.SendErrPkts += 3
	curStats.App.QueueDropPkts += 7
	curStats.App.QueueDepth = 64
	curStats.App.LastError = "SRT error 6001: async send buffer full"
	mu.Unlock()

	st2, err := FetchEngineStats(ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("poll 2 failed: %v", err)
	}
	s2 := model.ChannelSample{ProcessState: "running", NodeID: "vps-1", ChannelID: "srt-cam1", Mode: model.ModeSRTRelay}
	tracker.Apply("srt-cam1", st2, &s2)
	if s2.SrcPackets != 1800 || s2.SrcLost != 4 || s2.SrcRetrans != 4 {
		t.Fatalf("unexpected ingest deltas: pkts=%d lost=%d retrans=%d", s2.SrcPackets, s2.SrcLost, s2.SrcRetrans)
	}
	if s2.AppSentPkts != 1790 || s2.AppSendErrs != 3 || s2.AppQueueDrops != 7 || s2.QueueDepth != 64 {
		t.Fatalf("unexpected app egress deltas: sent=%d errs=%d qdrops=%d depth=%d",
			s2.AppSentPkts, s2.AppSendErrs, s2.AppQueueDrops, s2.QueueDepth)
	}
	code, layer, _ := diagnosis.DiagnoseChannel(s2, model.HostSample{}, diagnosis.ChannelContext{
		SignalName:     "EN-PGM",
		ExpectedActive: true,
	}, config.DefaultNodeConfig().Thresholds)
	if code != model.FaultDownstreamDegraded || layer != "downstream" {
		t.Fatalf("expected DOWNSTREAM_DEGRADED on app send errors/queue drops, got (%s, %s)", code, layer)
	}

	// Poll 3: simulate container restart (sample_seq resets to 1, counters start fresh at 500)
	mu.Lock()
	curStats.SampleSeq = 1
	curStats.UptimeSec = 2
	curStats.Ingest.PktTotal = 500
	curStats.Ingest.ByteTotal = 500 * 1316
	curStats.Egress.Connected = false
	curStats.Egress.Mbps = 0
	curStats.Egress.PktTotal = 0
	curStats.App.SentOKPkts = 0
	curStats.App.SendErrPkts = 0
	curStats.App.QueueDropPkts = 12
	mu.Unlock()

	st3, err := FetchEngineStats(ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("poll 3 failed: %v", err)
	}
	s3 := model.ChannelSample{ProcessState: "running"}
	tracker.Apply("srt-cam1", st3, &s3)
	if s3.SrcPackets != 500 || s3.AppQueueDrops != 12 {
		t.Fatalf("restart reset delta mismatch: src=%d qdrops=%d", s3.SrcPackets, s3.AppQueueDrops)
	}
	if s3.DstConnected || s3.DstMbps != 0 {
		t.Fatalf("disconnected egress must report 0 Mb/s, got connected=%v mbps=%v", s3.DstConnected, s3.DstMbps)
	}
}
