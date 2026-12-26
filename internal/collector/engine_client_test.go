package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/diagnosis"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func u64Ptr(v uint64) *uint64   { return &v }
func f64Ptr(v float64) *float64 { return &v }

func TestEngineClientV401FetchDeltaDualBondingRestartAndStale(t *testing.T) {
	var mu sync.Mutex
	fakeNowMs := int64(1730000100000)

	curStats := EngineStats{
		EngineVersion: "srt-engine/4.0.1",
		SRTVersion:    "1.5.4",
		InstanceID:    "inst-aaaa-1111",
		ChannelID:     "srt-cam1",
		TSUnix:        1730000100,
		SampledAtMs:   fakeNowMs - 150,
		UptimeSec:     120,
		SampleSeq:     10,
		VideoFPS:      59.94,
		Ingest: EngineLegStats{
			Connected:            true,
			PeerIP:               "198.51.100.41",
			Encrypted:            true,
			IsBonding:            true,
			BondingMode:          "broadcast",
			ReconnectsTotal:      1,
			Mbps:                 10.2,
			LogicalMbps:          10.2,
			PathMbps:             20.4,
			RTTMs:                38.4,
			BufMs:                46,
			TSBPDMs:              250,
			LinkBWMbps:           55.0,
			MaxBWMbps:            1000,
			PktTotal:             10000,
			PktUniqueTotal:       10000,
			ByteTotal:            13160000,
			ByteUniqueTotal:      13160000,
			PktLostTotal:         20,
			PktRetransTotal:      20,
			PktDroppedTotal:      0,
			PktBelatedTotal:      1,
			RemoteRcvStatsStatus: "local_receiver",
			RemoteRcvDropPkts:    u64Ptr(0),
			SampledAtMs:          fakeNowMs - 150,
			StatsValid:           true,
		},
		Egress: EngineLegStats{
			Connected:            true,
			PeerIP:               "203.0.113.21",
			IsBonding:            true,
			BondingMode:          "backup",
			Mbps:                 10.2,
			LogicalMbps:          10.2,
			PathMbps:             10.2,
			RTTMs:                44.0,
			BufMs:                14,
			TSBPDMs:              220,
			PktTotal:             10000,
			PktUniqueTotal:       10000,
			ByteTotal:            13160000,
			ByteUniqueTotal:      13160000,
			PktLostTotal:         5,
			PktRetransTotal:      5,
			PktDroppedTotal:      0,
			RemoteRcvStatsStatus: "unsupported",
			SampledAtMs:          fakeNowMs - 150,
			StatsValid:           true,
		},
		IngestBonding: EngineBondingGroup{
			Enabled:     true,
			Direction:   "ingest",
			Mode:        "broadcast",
			GroupID:     10001,
			GroupState:  "connected",
			SampledAtMs: fakeNowMs - 150,
			Valid:       true,
			NativeGroup: EngineGroupNativeStats{
				Supported:            true,
				UniquePktsTotal:      10000,
				UniqueBytesTotal:     13160000,
				UniqueMbps:           10.2,
				GroupDropPktsTotal:   u64Ptr(0),
				GroupDropBytesTotal:  u64Ptr(0),
				RemoteRcvStatsStatus: "local_receiver",
				RemoteRcvDropPkts:    u64Ptr(0),
			},
			PathTotalMbps:    20.4,
			PathTotalPkts:    20000,
			PathTotalBytes:   26320000,
			PathTotalLost:    20,
			PathTotalRetrans: 20,
			PathTotalDropped: 4,
			Members: []EngineBondingMember{
				{SocketID: 101, MemberToken: 101, PeerIP: "198.51.100.41", Status: "running", Weight: 2, Valid: true, RTTMs: f64Ptr(38.4), Mbps: 10.2, PktLostTotal: 12, PktDroppedTotal: 4, PktBelatedTotal: u64Ptr(1)},
				{SocketID: 102, MemberToken: 102, PeerIP: "198.51.100.42", Status: "running", Weight: 1, Valid: true, RTTMs: f64Ptr(41.2), Mbps: 10.2, PktLostTotal: 8, PktDroppedTotal: 0, PktBelatedTotal: u64Ptr(0)},
			},
		},
		EgressBonding: EngineBondingGroup{
			Enabled:     true,
			Direction:   "egress",
			Mode:        "backup",
			GroupID:     20001,
			GroupState:  "connected",
			SampledAtMs: fakeNowMs - 150,
			Valid:       true,
			NativeGroup: EngineGroupNativeStats{
				Supported:            true,
				UniquePktsTotal:      10000,
				UniqueBytesTotal:     13160000,
				UniqueMbps:           10.2,
				GroupDropPktsTotal:   u64Ptr(0),
				GroupDropBytesTotal:  u64Ptr(0),
				RemoteRcvStatsStatus: "unsupported",
			},
			PathTotalMbps:  10.2,
			PathTotalPkts:  10000,
			PathTotalBytes: 13160000,
			Members: []EngineBondingMember{
				{SocketID: 201, MemberToken: 201, PeerIP: "203.0.113.21", Status: "running", Weight: 2, Valid: true, RTTMs: f64Ptr(44.0), Mbps: 10.2},
				{SocketID: 202, MemberToken: 202, PeerIP: "203.0.113.22", Status: "idle", Weight: 1, Valid: true, RTTMs: f64Ptr(49.0), Mbps: 0},
			},
		},
		App: EngineAppStats{
			RxOKPkts:          10002,
			RxOKBytes:         10002 * 1316,
			TxOKPkts:          10000,
			TxOKBytes:         10000 * 1316,
			QueuePendingPkts:  2,
			QueuePendingBytes: 2 * 1316,
			QueueDepth:        2,
			QueueCap:          512,
			QueuePeak:         6,
			ConservationOK:    true,
		},
		IngestTS: EngineTsCcStats{
			TSPacketsTotal: 70000,
			ActivePIDs:     4,
			HasTSLock:      true,
		},
		EgressTS: EngineTsCcStats{
			TSPacketsTotal: 70000,
			ActivePIDs:     4,
			HasTSLock:      true,
		},
		Latency: EngineLatencyStats{
			QueueWait:      EngineLatencyMetric{SamplesTotal: 0, WindowSamples: 0},
			SrtSend:        EngineLatencyMetric{SamplesTotal: 10000, WindowSamples: 512, P50Ms: f64Ptr(0.06), P95Ms: f64Ptr(0.18), P99Ms: f64Ptr(0.32), MaxMs: f64Ptr(0.95)},
			IngestToEgress: EngineLatencyMetric{SamplesTotal: 10000, WindowSamples: 512, P50Ms: f64Ptr(0.16), P95Ms: f64Ptr(0.41), P99Ms: f64Ptr(0.68), MaxMs: f64Ptr(1.50)},
			QueuePeak:      6,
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
	tracker.nowMs = func() int64 { return fakeNowMs }
	ctx := context.Background()

	// Poll 1: baseline establishment (no lifetime counter spike dumped into interval)
	st1, err := FetchEngineStats(ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("poll 1 failed: %v", err)
	}
	s1 := model.ChannelSample{ProcessState: "running"}
	tracker.Apply("srt-cam1", st1, &s1)
	if !s1.HasNativeStats || s1.EngineVersion != "srt-engine/4.0.1" || s1.InstanceID != "inst-aaaa-1111" {
		t.Fatalf("unexpected sample 1 header: %+v", s1)
	}
	if s1.StatsStatus != "ok" || s1.StatsStale || s1.StatsAgeMs != 150 {
		t.Fatalf("unexpected freshness fields: status=%q stale=%v age=%d", s1.StatsStatus, s1.StatsStale, s1.StatsAgeMs)
	}
	if s1.SrcTSBPDMs != 250 || s1.DstTSBPDMs != 220 {
		t.Fatalf("negotiated latency must stay directional: input=%v output=%v", s1.SrcTSBPDMs, s1.DstTSBPDMs)
	}
	if s1.SrcPackets != 0 || s1.AppSentPkts != 0 || s1.AppRxOKPkts != 0 {
		t.Fatalf("first baseline poll must not dump lifetime totals: src=%d rx=%d tx=%d", s1.SrcPackets, s1.AppRxOKPkts, s1.AppSentPkts)
	}
	if s1.IngestBonding == nil || s1.EgressBonding == nil {
		t.Fatalf("expected BOTH ingest_bonding and egress_bonding preserved independently")
	}
	if s1.IngestBonding.Mode != "broadcast" || len(s1.IngestBonding.Members) != 2 {
		t.Fatalf("unexpected ingest_bonding: %+v", s1.IngestBonding)
	}
	if s1.EgressBonding.Mode != "backup" || len(s1.EgressBonding.Members) != 2 || s1.EgressBonding.NativeGroup.RemoteRcvStatsStatus != "unsupported" {
		t.Fatalf("unexpected egress_bonding: %+v", s1.EgressBonding)
	}
	if s1.EgressRemoteRcvStatus != "unsupported" {
		t.Fatalf("expected egress_remote_rcv_status=unsupported, got %q", s1.EgressRemoteRcvStatus)
	}
	if s1.IngestLogicalMbps != 10.2 || s1.IngestPathMbps != 20.4 {
		t.Fatalf("logical vs path bitrate mismatch: logical=%v path=%v", s1.IngestLogicalMbps, s1.IngestPathMbps)
	}
	if s1.EngineLatency == nil || s1.EngineLatency.QueueWait.P50Ms != nil || s1.EngineLatency.SrtSend.P95Ms == nil || *s1.EngineLatency.SrtSend.P95Ms != 0.18 {
		t.Fatalf("unexpected latency mapping (nil when samples=0): %+v", s1.EngineLatency)
	}

	// Poll 2: simulate polling pause of 6 seconds (several engine ticks) + app send error, queue drop, reconnect flush, TS CC error
	fakeNowMs += 6000
	mu.Lock()
	curStats.SampledAtMs = fakeNowMs - 100
	curStats.Ingest.SampledAtMs = curStats.SampledAtMs
	curStats.Egress.SampledAtMs = curStats.SampledAtMs
	curStats.SampleSeq = 13
	curStats.UptimeSec = 126
	curStats.Ingest.PktTotal += 5400
	curStats.Ingest.ByteTotal += 5400 * 1316
	curStats.Ingest.PktLostTotal += 4
	curStats.Ingest.PktRetransTotal += 4
	curStats.Egress.PktTotal += 5380
	curStats.Egress.ByteTotal += 5380 * 1316
	curStats.App.RxOKPkts += 5400
	curStats.App.RxOKBytes += 5400 * 1316
	curStats.App.TxOKPkts += 5380
	curStats.App.TxOKBytes += 5380 * 1316
	curStats.App.TxFailedPkts += 3
	curStats.App.TxFailedBytes += 3 * 1316
	curStats.App.QueueDropPkts += 7
	curStats.App.QueueDropBytes += 7 * 1316
	curStats.App.ReconnectFlushPkts += 10
	curStats.App.ReconnectFlushBytes += 10 * 1316
	curStats.App.ConnectErrorsTotal += 2
	curStats.App.RxErrorsTotal += 1
	curStats.App.QueueDepth = 64
	curStats.App.QueuePeak = 96
	curStats.App.LastError = "SRT error 6001: async send buffer full"
	curStats.IngestTS.TSPacketsTotal += 37800
	curStats.IngestTS.CCErrorsTotal += 5
	curStats.EgressTS.TSPacketsTotal += 37660
	curStats.EgressTS.CCErrorsTotal += 2
	mu.Unlock()

	st2, err := FetchEngineStats(ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("poll 2 failed: %v", err)
	}
	s2 := model.ChannelSample{ProcessState: "running", NodeID: "vps-1", ChannelID: "srt-cam1", Mode: model.ModeSRTRelay}
	tracker.Apply("srt-cam1", st2, &s2)
	if s2.SrcPackets != 5400 || s2.SrcLost != 4 || s2.SrcRetrans != 4 {
		t.Fatalf("unexpected ingest deltas across paused poll: pkts=%d lost=%d retrans=%d", s2.SrcPackets, s2.SrcLost, s2.SrcRetrans)
	}
	if s2.AppRxOKPkts != 5400 || s2.AppSentPkts != 5380 || s2.AppSendErrs != 3 || s2.AppQueueDrops != 7 || s2.AppReconnectFlushPkts != 10 || s2.AppConnectErrors != 2 || s2.AppRxErrors != 1 {
		t.Fatalf("unexpected V4.0.1 app conservation deltas: %+v", s2)
	}
	if s2.IngestTS == nil || s2.IngestTS.CCErrors != 5 || s2.EgressTS == nil || s2.EgressTS.CCErrors != 2 || s2.PeakTSCCErrors != 7 {
		t.Fatalf("unexpected TS CC deltas: in=%+v out=%+v peak=%d", s2.IngestTS, s2.EgressTS, s2.PeakTSCCErrors)
	}
	code, layer, _ := diagnosis.DiagnoseChannel(s2, model.HostSample{}, diagnosis.ChannelContext{
		SignalName:     "EN-PGM",
		ExpectedActive: true,
	}, config.DefaultNodeConfig().Thresholds)
	if code != model.FaultAppEgressError || layer != "app" {
		t.Fatalf("expected APP_EGRESS_ERROR/app on app send errors/queue drops, got (%s, %s)", code, layer)
	}

	// Poll 3: process restart detected purely by new instance_id (even if sample_seq/uptime happen to be higher!)
	fakeNowMs += 2000
	mu.Lock()
	curStats.InstanceID = "inst-bbbb-2222"
	curStats.SampledAtMs = fakeNowMs - 120
	curStats.SampleSeq = 99
	curStats.UptimeSec = 200
	curStats.Ingest.PktTotal = 500
	curStats.Ingest.ByteTotal = 500 * 1316
	curStats.Egress.Connected = false
	curStats.Egress.Mbps = 0
	curStats.Egress.PktTotal = 0
	curStats.App.RxOKPkts = 500
	curStats.App.TxOKPkts = 0
	curStats.App.TxFailedPkts = 0
	curStats.App.QueueDropPkts = 12
	curStats.App.ReconnectFlushPkts = 0
	mu.Unlock()

	st3, err := FetchEngineStats(ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("poll 3 failed: %v", err)
	}
	s3 := model.ChannelSample{ProcessState: "running"}
	tracker.Apply("srt-cam1", st3, &s3)
	if s3.InstanceID != "inst-bbbb-2222" || s3.SrcPackets != 500 || s3.AppQueueDrops != 12 {
		t.Fatalf("instance_id restart reset delta mismatch: id=%q src=%d qdrops=%d", s3.InstanceID, s3.SrcPackets, s3.AppQueueDrops)
	}

	// Poll 4: stale engine sample (>6000ms behind fetch time) must mark StatsStale=true and FaultStatsStale
	fakeNowMs += 15000 // engine sampled_at_ms did NOT advance
	st4, err := FetchEngineStats(ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("poll 4 failed: %v", err)
	}
	s4 := model.ChannelSample{ProcessState: "running", NodeID: "vps-1", ChannelID: "srt-cam1", Mode: model.ModeSRTRelay}
	tracker.Apply("srt-cam1", st4, &s4)
	if !s4.StatsStale || s4.StatsStatus != "stale" || s4.StatsAgeMs < 10000 {
		t.Fatalf("expected stale stats marking, got stale=%v status=%q age=%d", s4.StatsStale, s4.StatsStatus, s4.StatsAgeMs)
	}
	code4, layer4, _ := diagnosis.DiagnoseChannel(s4, model.HostSample{}, diagnosis.ChannelContext{
		SignalName:     "EN-PGM",
		ExpectedActive: true,
	}, config.DefaultNodeConfig().Thresholds)
	if code4 != model.FaultStatsStale || layer4 != "cloud" {
		t.Fatalf("expected STATS_STALE/cloud, got (%s, %s)", code4, layer4)
	}

	// Poll 5: control-plane restart (fresh tracker) against running engine establishes baseline (0 delta)
	freshTracker := NewEngineDeltaTracker()
	freshTracker.nowMs = func() int64 { return curStats.SampledAtMs + 100 }
	s5 := model.ChannelSample{ProcessState: "running"}
	freshTracker.Apply("srt-cam1", st4, &s5)
	if s5.SrcPackets != 0 || s5.AppQueueDrops != 0 {
		t.Fatalf("control-plane restart baseline must emit 0 delta, got src=%d qdrops=%d", s5.SrcPackets, s5.AppQueueDrops)
	}
}

func TestFetchEngineStatsRejectsInvalidEnvelope(t *testing.T) {
	for _, body := range []string{
		`{}`, `null`, `{"engine_version":"srt-engine/4.0.1","channel_id":"srt-cam1","ingest":{},"egress":{}}`,
		`{"engine_version":"srt-engine/4.0.1","channel_id":"srt-cam1","ingest":{},"egress":{},"app":{}} {}`,
	} {
		t.Run(body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			if _, err := FetchEngineStats(context.Background(), srv.Client(), srv.URL); !errors.Is(err, errInvalidEngineStats) {
				t.Fatalf("invalid stats error: %v", err)
			}
		})
	}
}

func TestProtocolCountersAcrossSingleAndGroupSessions(t *testing.T) {
	tr := NewEngineDeltaTracker()
	tr.nowMs = func() int64 { return 10000 }
	tests := []struct {
		mode                                           string
		single, unique, group, app                     uint64
		singleDelta, uniqueDelta, groupDelta, appDelta int64
	}{
		{"single", 90, 100, 0, 80, 0, 0, 0, 0},
		{"broadcast", 95, 120, 15, 100, 5, 20, 15, 20},
		{"single", 108, 135, 18, 115, 13, 15, 0, 15},
		{"backup", 108, 142, 25, 122, 0, 7, 7, 7},
	}
	for i, tt := range tests {
		engine := EngineStats{
			ProtocolCountersVersion: 1,
			InstanceID:              "running",
			SampleSeq:               uint64(i + 1),
			SampledAtMs:             10000,
			Ingest: EngineLegStats{Connected: true, IsBonding: tt.mode != "single", StatsValid: true, SampledAtMs: 10000,
				PktTotal: tt.unique, SinglePktTotal: tt.single},
			IngestBonding: EngineBondingGroup{Enabled: tt.mode != "single", Valid: true, Mode: tt.mode,
				NativeGroup: EngineGroupNativeStats{Supported: true, Valid: true, SampledAtMs: 10000, UniquePktsTotal: tt.group}},
			App: EngineAppStats{RxOKPkts: tt.app},
		}
		s := model.ChannelSample{ProcessState: "running"}
		tr.Apply("cam", engine, &s)
		group := int64(0)
		if s.IngestBonding != nil {
			group = s.IngestBonding.NativeGroup.UniquePkts
		}
		if s.SrcProtocolPackets != tt.singleDelta || s.SrcPackets != tt.uniqueDelta || group != tt.groupDelta || s.AppRxOKPkts != tt.appDelta {
			t.Fatalf("%s: got single=%d unique=%d group=%d app=%d", tt.mode, s.SrcProtocolPackets, s.SrcPackets, group, s.AppRxOKPkts)
		}
	}
}

func TestApplicationIntervalAccountingRequiresKnownPendingBoundary(t *testing.T) {
	tr := NewEngineDeltaTracker()
	tr.nowMs = func() int64 { return 10001 }
	cur := EngineStats{InstanceID: "instance", SampledAtMs: 10000, SampleSeq: 1,
		App: EngineAppStats{RxOKPkts: 5, RxOKBytes: 6580, TxOKPkts: 2, TxOKBytes: 2632,
			QueuePendingPkts: 2, QueuePendingBytes: 2632, InflightPkts: 1, InflightBytes: 1316, ConservationOK: true}}
	var first model.ChannelSample
	tr.Apply("cam", cur, &first)
	if first.AppIntervalAccounting != nil {
		t.Fatal("initial sample had no opening boundary")
	}

	cur.SampleSeq++
	cur.App.TxOKPkts, cur.App.TxOKBytes = 5, 6580
	cur.App.QueuePendingPkts, cur.App.QueuePendingBytes = 0, 0
	cur.App.InflightPkts, cur.App.InflightBytes = 0, 0
	var drained model.ChannelSample
	tr.Apply("cam", cur, &drained)
	if got := drained.AppIntervalAccounting; got == nil || got.PendingDeltaPkts != -3 || got.PendingDeltaBytes != -3948 || got.PktImbalance != 0 || got.ByteImbalance != 0 {
		t.Fatalf("queue drain interval: %+v", got)
	}
	cur.SampleSeq++
	cur.InstanceID = "restarted"
	cur.App = EngineAppStats{}
	var restarted model.ChannelSample
	tr.Apply("cam", cur, &restarted)
	if restarted.AppIntervalAccounting != nil {
		t.Fatal("cross-instance interval must have unknown opening boundary")
	}
}

func TestV402TelemetryClassesConnectionsAndBounds(t *testing.T) {
	tracker := NewEngineDeltaTracker()
	now := int64(1730000001000)
	tracker.nowMs = func() int64 { return now }
	legs := EngineLegStats{
		ReconnectsTotal: 1, ConnectionsTotal: u64Ptr(1), ReconnectionsTotal: u64Ptr(0),
	}
	stats := EngineStats{
		InstanceID: "instance-one", SampledAtMs: now, SampleSeq: 1, UptimeSec: 1, Ingest: legs, Egress: legs,
		App: EngineAppStats{RxOKPkts: 2, RxOKBytes: 2048, QueuePendingPkts: 2, QueuePendingBytes: 2048, QueueDropClasses: &model.QueueDropClasses{}},
	}
	var first model.ChannelSample
	tracker.Apply("cam", stats, &first)
	if first.ConnectionTotals == nil || first.ConnectionTotals.SourceReconnect != 0 || first.ConnectionChanges != nil || first.RelayIntervalBounds != nil {
		t.Fatalf("first successful session or opening boundary is wrong: %+v", first)
	}

	now += 2000
	stats.SampledAtMs, stats.SampleSeq, stats.UptimeSec = now, 2, 3
	stats.Egress.ReconnectsTotal = 2
	stats.Egress.ConnectionsTotal, stats.Egress.ReconnectionsTotal = u64Ptr(2), u64Ptr(1)
	stats.App.RxOKPkts, stats.App.RxOKBytes = 5, 5120
	stats.App.TxOKPkts, stats.App.TxOKBytes = 4, 4096
	stats.App.QueuePendingPkts, stats.App.QueuePendingBytes = 0, 0
	stats.App.QueueDropPkts, stats.App.QueueDropBytes = 1, 1024
	stats.App.QueueDropClasses = &model.QueueDropClasses{WaitingPkts: 1, WaitingBytes: 1024}
	var next model.ChannelSample
	tracker.Apply("cam", stats, &next)
	if next.QueueDropClasses == nil || next.QueueDropClasses.WaitingPkts != 1 || next.QueueDropClasses.WaitingBytes != 1024 ||
		next.ConnectionChanges == nil || next.ConnectionChanges.DestinationSuccess != 1 || next.ConnectionChanges.DestinationReconnect != 1 ||
		next.RelayIntervalBounds == nil || next.RelayIntervalBounds.OpenPkts != 2 || next.RelayIntervalBounds.ClosePkts != 0 ||
		next.AppIntervalAccounting == nil || next.AppIntervalAccounting.PktImbalance != 0 || next.AppIntervalAccounting.ByteImbalance != 0 {
		t.Fatalf("unexpected telemetry change: %+v", next)
	}

	now += 2000
	stats.InstanceID, stats.SampledAtMs, stats.SampleSeq, stats.UptimeSec = "replacement", now, 1, 1
	stats.App.QueueDropClasses = nil
	stats.Egress.ConnectionsTotal, stats.Egress.ReconnectionsTotal = nil, nil
	var mixed model.ChannelSample
	tracker.Apply("cam", stats, &mixed)
	if mixed.AppQueueDrops != 1 || mixed.QueueDropClasses != nil || mixed.ConnectionTotals != nil ||
		mixed.ConnectionChanges != nil || mixed.RelayIntervalBounds != nil {
		t.Fatalf("legacy process or restart fabricated telemetry: %+v", mixed)
	}
}

func TestDeltaOptNilToNonNilAndForwardClockSkew(t *testing.T) {
	now := int64(1_700_000_000_000)
	tracker := NewEngineDeltaTracker()
	tracker.nowMs = func() int64 { return now }

	base := EngineStats{
		EngineVersion: "srt-engine/4.0.2",
		InstanceID:    "inst-1",
		SampleSeq:     1,
		SampledAtMs:   now,
		UptimeSec:     10,
	}
	var s1 model.ChannelSample
	tracker.Apply("cam1", base, &s1)

	// Same instance, nil -> non-nil optional counter must yield 0 delta (not replay total).
	now += 1000
	v := uint64(42)
	next := base
	next.SampleSeq = 2
	next.SampledAtMs = now
	next.UptimeSec = 11
	next.Ingest.RemoteRcvDropPkts = &v
	var s2 model.ChannelSample
	tracker.Apply("cam1", next, &s2)
	if s2.StatsStale {
		t.Fatalf("unexpected stale state for fresh sample: %+v", s2)
	}
	if s2.SrcDropped != 0 {
		t.Fatalf("expected 0 drop delta on nil->non-nil, got %d", s2.SrcDropped)
	}

	// Severe forward clock skew (> 5s in the future) must be flagged stale.
	now += 1000
	skew := next
	skew.SampleSeq = 3
	skew.SampledAtMs = now + 8000
	skew.UptimeSec = 12
	var s3 model.ChannelSample
	tracker.Apply("cam1", skew, &s3)
	if !s3.StatsStale || s3.StatsStatus != "stale" {
		t.Fatalf("expected severe forward skew to be stale, got stale=%v status=%q", s3.StatsStale, s3.StatsStatus)
	}
}
