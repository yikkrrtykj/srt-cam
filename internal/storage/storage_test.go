package storage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestStoreInsertQueryAndPrune(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	base := int64(1700000000)

	// Insert 10 samples at 2s interval
	for i := int64(0); i < 10; i++ {
		ts := base + i*2
		host := model.HostSample{
			Timestamp:       ts,
			NodeID:          "vps-1",
			CPUPercent:      12.5,
			MemPercent:      35.0,
			UDPRcvbufErrors: 0,
		}
		ch := model.ChannelSample{
			Timestamp:      ts,
			NodeID:         "vps-1",
			ChannelID:      "srt-cam5",
			Mode:           model.ModeSRTRelay,
			ProcessState:   "running",
			SrcConnected:   true,
			SrcMbps:        12.0,
			SrcRTTMs:       42.0,
			SrcPackets:     250,
			SrcBelated:     1,
			SrcBytes:       340000,
			SrcBufMs:       185.0,
			SrcLinkBWMbps:  48.5,
			SrcMaxBWMbps:   100.0,
			SrcReconnects:  1,
			DstConnected:   true,
			DstMbps:        12.0,
			DstRTTMs:       55.0,
			DstPackets:     250,
			DstBytes:       339000,
			DstBufMs:       12.5,
			DstLinkBWMbps:  44.0,
			DstMaxBWMbps:   100.0,
			DstReconnects:  0,
			PathMedium:     "WAN",
			HasNativeStats: true,
			VideoFPS:       59.94,
			AppSentPkts:    248,
			AppSendErrs:    1,
			AppQueueDrops:  2,
			BufCapped:      true,
			FaultCode:      model.FaultHealthy,
			FaultLayer:     "none",
		}
		if err := st.InsertSamples(ctx, host, []model.ChannelSample{ch}); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}

	got, err := st.QueryChannelTimeline(ctx, "vps-1", "srt-cam5", base, base+20, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 {
		t.Fatalf("got %d samples, want 10", len(got))
	}
	if got[0].SrcPackets != 250 || got[0].SrcLinkBWMbps != 48.5 || got[0].SrcBufMs != 185.0 || got[0].SrcBytes != 340000 || got[0].SrcBelated != 1 || got[0].SrcMaxBWMbps != 100.0 || got[0].SrcReconnects != 1 || got[0].DstBufMs != 12.5 || got[0].DstBytes != 339000 || got[0].VideoFPS != 59.94 || got[0].AppSentPkts != 248 || got[0].AppSendErrs != 1 || got[0].AppQueueDrops != 2 || !got[0].BufCapped {
		t.Fatalf("unexpected extended/V4 metrics round-trip: %+v", got[0])
	}

	// Open & close a fault event
	evID, err := st.OpenFaultEvent(ctx, model.FaultEvent{
		StartTS:       base + 4,
		NodeID:        "vps-1",
		SignalGroupID: "ob-pgm",
		SignalName:    "OB-PGM",
		ChannelID:     "srt-cam5",
		Role:          "primary",
		Severity:      model.SeverityDegradedProtected,
		FaultCode:     model.FaultUpstreamOffline,
		FaultLayer:    "upstream",
		Summary:       "上游中断，备路兜底",
		ProtectedBy:   "vps-2/srt-cam5",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CloseFaultEvent(ctx, evID, base+12); err != nil {
		t.Fatal(err)
	}
	evs, err := st.QueryFaultEvents(ctx, "ob-pgm", base, base+20, 10)
	if err != nil || len(evs) != 1 || evs[0].EndTS != base+12 {
		t.Fatalf("unexpected fault events: %+v err=%v", evs, err)
	}

	// Audit log
	if err := st.InsertAudit(ctx, model.AuditEntry{
		Timestamp: base + 15,
		Username:  "admin",
		NodeID:    "vps-1",
		Action:    "restart_channel",
		Target:    "srt-cam5",
		Detail:    "safe single-channel restart",
	}); err != nil {
		t.Fatal(err)
	}
	audits, err := st.QueryAudit(ctx, 10)
	if err != nil || len(audits) != 1 || audits[0].Target != "srt-cam5" {
		t.Fatalf("unexpected audits: %+v err=%v", audits, err)
	}

	// Prune first half
	deleted, err := st.PruneOlderThan(ctx, base+10)
	if err != nil {
		t.Fatal(err)
	}
	if deleted < 10 {
		t.Fatalf("expected >=10 pruned rows, got %d", deleted)
	}
	gotAfter, err := st.QueryChannelTimeline(ctx, "vps-1", "srt-cam5", base, base+20, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotAfter) != 5 {
		t.Fatalf("after prune got %d samples, want 5", len(gotAfter))
	}
}

func TestStoreFileBackedWAL(t *testing.T) {
	dbPath := t.TempDir() + "/telemetry.db"
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open file-backed sqlite %s: %v", dbPath, err)
	}
	defer st.Close()

	var mode string
	if err := st.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}

	ctx := context.Background()
	ts := int64(1700000100)
	if err := st.InsertSamples(ctx, model.HostSample{Timestamp: ts, NodeID: "vps-1", CPUPercent: 10}, nil); err != nil {
		t.Fatalf("insert host sample into WAL db: %v", err)
	}
	hosts, err := st.QueryHostTimeline(ctx, "vps-1", ts-10, ts+10, 100)
	if err != nil || len(hosts) != 1 {
		t.Fatalf("query host timeline from WAL db: len=%d err=%v", len(hosts), err)
	}
}

func TestStoreV401MigrationRoundTripAndPeakDownsampling(t *testing.T) {
	dbPath := t.TempDir() + "/legacy_v400.db"
	// Create a minimal V2/V4.0.0 schema missing all V4.0.1 columns to verify idempotent upgrade.
	rawDB, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.db.Exec(`DROP TABLE channel_samples`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.db.Exec(`
CREATE TABLE channel_samples (
	ts INTEGER NOT NULL,
	node_id TEXT NOT NULL,
	channel_id TEXT NOT NULL,
	mode TEXT NOT NULL,
	process_state TEXT NOT NULL,
	restart_count INTEGER NOT NULL,
	uptime_sec INTEGER NOT NULL,
	src_connected INTEGER NOT NULL,
	src_mbps REAL NOT NULL,
	src_rtt_ms REAL NOT NULL,
	src_lost INTEGER NOT NULL,
	src_retrans INTEGER NOT NULL,
	src_dropped INTEGER NOT NULL,
	src_tsbpd_ms REAL NOT NULL,
	src_peer_ip TEXT NOT NULL,
	dst_connected INTEGER NOT NULL,
	dst_mbps REAL NOT NULL,
	dst_rtt_ms REAL NOT NULL,
	dst_lost INTEGER NOT NULL,
	dst_retrans INTEGER NOT NULL,
	dst_dropped INTEGER NOT NULL,
	dst_nak_count INTEGER NOT NULL,
	dst_peer_ip TEXT NOT NULL,
	path_medium TEXT NOT NULL,
	has_native_stats INTEGER NOT NULL,
	encrypted INTEGER NOT NULL,
	fault_code TEXT NOT NULL,
	fault_layer TEXT NOT NULL,
	fault_summary TEXT NOT NULL
);
INSERT INTO channel_samples VALUES (
	1700000000, 'vps-1', 'srt-cam1', 'srt-relay', 'running', 0, 100,
	1, 10.0, 35.0, 0, 0, 0, 250.0, '198.51.100.1',
	1, 10.0, 40.0, 0, 0, 0, 0, '203.0.113.1',
	'WAN', 1, 0, 'HEALTHY', 'none', 'legacy row'
);`)
	if err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	// Re-open with V4.0.1 Store.Open -> must migrate cleanly without losing legacy data.
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("upgrade from legacy schema failed: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	legacyRows, err := st.QueryChannelTimeline(ctx, "vps-1", "srt-cam1", 1699999990, 1700000010, 100)
	if err != nil || len(legacyRows) != 1 || legacyRows[0].SrcMbps != 10.0 {
		t.Fatalf("expected legacy row preserved after V4.0.1 migration, got rows=%+v err=%v", legacyRows, err)
	}

	// Insert V4.0.1 rich row with bidirectional Bonding, TS CC, latency, and conservation fields.
	p50 := 0.14
	dropZero := int64(0)
	richTS := int64(1700001000)
	rich := model.ChannelSample{
		Timestamp:              richTS,
		NodeID:                 "vps-1",
		ChannelID:              "srt-cam2",
		Mode:                   model.ModeSRTRelay,
		ProcessState:           "running",
		HasNativeStats:         true,
		InstanceID:             "inst-v401-abcd",
		SampledAtMs:            richTS*1000 - 110,
		FetchedAtMs:            richTS * 1000,
		StatsAgeMs:             110,
		StatsStatus:            "ok",
		SrcConnected:           true,
		DstConnected:           true,
		SrcMbps:                10.5,
		IngestPathMbps:         21.0,
		DstMbps:                10.5,
		EgressPathMbps:         10.5,
		EgressRemoteRcvStatus:  "unsupported",
		AppRxOKPkts:            1000,
		AppRxOKBytes:           1316000,
		AppSentPkts:            995,
		AppSentBytes:           1309420,
		AppReconnectFlushPkts:  5,
		AppReconnectFlushBytes: 6580,
		AppConservationOK:      true,
		QueuePeak:              19,
		IngestBonding: &model.BondingGroupStatus{
			Enabled:       true,
			Direction:     "ingest",
			Mode:          "broadcast",
			GroupState:    "connected",
			PathTotalMbps: 21.0,
			NativeGroup:   model.GroupNativeStatsStatus{Supported: true, UniqueMbps: 10.5, GroupDropPkts: &dropZero},
		},
		EgressBonding: &model.BondingGroupStatus{
			Enabled:     true,
			Direction:   "egress",
			Mode:        "backup",
			GroupState:  "connected",
			NativeGroup: model.GroupNativeStatsStatus{Supported: true, RemoteRcvStatsStatus: "unsupported"},
		},
		IngestTS:      &model.TSContinuitySample{TSPackets: 7000, CCErrors: 2, ActivePIDs: 4, HasTSLock: true},
		EgressTS:      &model.TSContinuitySample{TSPackets: 6965, CCErrors: 1, ActivePIDs: 4, HasTSLock: true},
		EngineLatency: &model.EngineLatencySample{QueueWait: model.LatencyMetricSample{SamplesTotal: 995, WindowSamples: 512, P50Ms: &p50}, QueuePeak: 19},
		FaultCode:     model.FaultTSContinuityError,
		FaultLayer:    "media",
	}
	if err := st.InsertSamples(ctx, model.HostSample{Timestamp: richTS, NodeID: "vps-1"}, []model.ChannelSample{rich}); err != nil {
		t.Fatalf("insert V4.0.1 rich row: %v", err)
	}
	gotRich, err := st.QueryChannelTimeline(ctx, "vps-1", "srt-cam2", richTS-5, richTS+5, 100)
	if err != nil || len(gotRich) != 1 {
		t.Fatalf("query V4.0.1 rich row: len=%d err=%v", len(gotRich), err)
	}
	r := gotRich[0]
	if r.InstanceID != "inst-v401-abcd" || r.StoredAtMs == 0 || r.AppReconnectFlushPkts != 5 || !r.AppConservationOK || r.QueuePeak != 19 {
		t.Fatalf("V4.0.1 core fields mismatch: %+v", r)
	}
	if r.IngestBonding == nil || r.EgressBonding == nil || r.EgressBonding.NativeGroup.RemoteRcvStatsStatus != "unsupported" {
		t.Fatalf("bidirectional bonding round-trip mismatch: in=%+v out=%+v", r.IngestBonding, r.EgressBonding)
	}
	if r.IngestTS == nil || r.IngestTS.CCErrors != 2 || r.EgressTS == nil || r.EgressTS.CCErrors != 1 {
		t.Fatalf("TS CC round-trip mismatch: in=%+v out=%+v", r.IngestTS, r.EgressTS)
	}
	if r.EngineLatency == nil || r.EngineLatency.QueueWait.P50Ms == nil || *r.EngineLatency.QueueWait.P50Ms != 0.14 {
		t.Fatalf("latency round-trip mismatch: %+v", r.EngineLatency)
	}

	// Peak-preserving downsampling test: insert 600 samples over 1200s with a single 2s burst spike
	base := int64(1700100000)
	var batch []model.ChannelSample
	for i := int64(0); i < 600; i++ {
		c := model.ChannelSample{
			Timestamp:      base + i*2,
			NodeID:         "vps-1",
			ChannelID:      "srt-cam9",
			Mode:           model.ModeSRTRelay,
			ProcessState:   "running",
			HasNativeStats: true,
			SrcConnected:   true,
			DstConnected:   true,
			SrcMbps:        10.0,
			DstMbps:        10.0,
			SrcPackets:     500,
			DstPackets:     500,
			FaultCode:      model.FaultHealthy,
			FaultLayer:     "none",
		}
		if i == 250 {
			c.SrcLost = 25
			c.SrcDropped = 17
			c.DstDropped = 6
			c.IngestTS = &model.TSContinuitySample{TSPackets: 3500, CCErrors: 9, HasTSLock: true}
			c.FaultCode = model.FaultUpstreamDegraded
			c.FaultLayer = "upstream"
		}
		batch = append(batch, c)
	}
	if err := st.InsertSamples(ctx, model.HostSample{Timestamp: base, NodeID: "vps-1"}, batch); err != nil {
		t.Fatalf("insert downsampling batch: %v", err)
	}

	down, err := st.QueryChannelTimeline(ctx, "vps-1", "srt-cam9", base, base+1200, 20)
	if err != nil {
		t.Fatalf("downsampled query: %v", err)
	}
	if len(down) == 0 || len(down) > 25 {
		t.Fatalf("expected ~20 downsampled buckets, got %d", len(down))
	}
	var sumPkts, sumLost, maxPeakDrop, maxPeakDstDrop, maxPeakCC int64
	for _, b := range down {
		sumPkts += b.SrcPackets
		sumLost += b.SrcLost
		if b.PeakSrcDropped > maxPeakDrop {
			maxPeakDrop = b.PeakSrcDropped
		}
		if b.PeakDstDropped > maxPeakDstDrop {
			maxPeakDstDrop = b.PeakDstDropped
		}
		if b.PeakTSCCErrors > maxPeakCC {
			maxPeakCC = b.PeakTSCCErrors
		}
	}
	if sumPkts != 600*500 || sumLost != 25 {
		t.Fatalf("downsampling must preserve exact numerator/denominator sums: pkts=%d lost=%d", sumPkts, sumLost)
	}
	if maxPeakDrop != 17 || maxPeakDstDrop != 6 || maxPeakCC != 9 {
		t.Fatalf("short 2s burst peak masked by downsampling: srcDrop=%d dstDrop=%d cc=%d", maxPeakDrop, maxPeakDstDrop, maxPeakCC)
	}
}

func TestTimelinePreservesDirectionalLatency(t *testing.T) {
	ctx := t.Context()
	st, err := openStore(filepath.Join(t.TempDir(), "latency.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const start = timelineFixtureStart
	rows := []model.ChannelSample{timelineSample(start, "cam"), timelineSample(start+2, "cam")}
	rows[0].SrcTSBPDMs, rows[0].DstTSBPDMs = 250, 220
	rows[1].SrcTSBPDMs, rows[1].DstTSBPDMs = 300, 180
	if err := st.InsertSamples(ctx, model.HostSample{Timestamp: start, NodeID: "node"}, rows); err != nil {
		t.Fatal(err)
	}
	check := func(stage string, span int64, want []model.ChannelSample) {
		t.Helper()
		got, err := st.QueryChannelTimeline(ctx, "node", "cam", start, start+span, 900)
		if err != nil || len(got) != len(want) {
			t.Fatalf("%s: got %d rows, want %d, error %v", stage, len(got), len(want), err)
		}
		for i, row := range got {
			if row.SrcTSBPDMs != want[i].SrcTSBPDMs || row.DstTSBPDMs != want[i].DstTSBPDMs {
				t.Errorf("%s row %d: input/output latency = %g/%g, want %g/%g", stage, i,
					row.SrcTSBPDMs, row.DstTSBPDMs, want[i].SrcTSBPDMs, want[i].DstTSBPDMs)
			}
		}
	}
	check("raw", 300, rows)
	check("downsampled", 3600, rows[1:])
	if err := st.warmHistory(ctx, historyKey{"node", "cam"}, start, start+3, 4, 0); err != nil {
		t.Fatal(err)
	}
	check("cached", 3600, rows[1:])
}

func TestTimelineUsesCoherentLatestStateAndSeveritySelectedFault(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for i, span := range []int64{300, 3600, 86400} {
		from := int64(1728000000 + i*86400)
		set := []model.ChannelSample{
			{Timestamp: from + 1, InstanceID: "z-old", ProcessState: "running", HasNativeStats: true,
				StatsStatus: "ok", SrcMbps: 12, AppShutdownDropPkts: 2, AppQueuePendingPkts: 7,
				FaultCode: model.FaultUpstreamOffline, FaultLayer: "upstream", FaultSummary: "original outage",
				IngestBonding:         &model.BondingGroupStatus{Enabled: true, GroupState: "degraded"},
				IngestTS:              &model.TSContinuitySample{TSPackets: 99, CCErrors: 2, SyncErrors: 3, TEIErrors: 5},
				AppIntervalAccounting: &model.AppIntervalAccounting{PendingDeltaPkts: 7}},
			{Timestamp: from + 1, InstanceID: "a-new", ProcessState: "running",
				StatsStatus: "stale", AppShutdownDropPkts: 3, AppQueuePendingPkts: 1,
				FaultCode: model.FaultNodeUnreachable, FaultLayer: "cloud", FaultSummary: "legacy management API failure"},
		}
		for i := range set {
			set[i].NodeID, set[i].ChannelID = "vps-1", "cam"
			set[i].Mode = model.ModeSRTRelay
		}
		if err := st.InsertSamples(ctx, model.HostSample{Timestamp: from, NodeID: "vps-1"}, set); err != nil {
			t.Fatal(err)
		}
		got, err := st.QueryChannelTimeline(ctx, "vps-1", "cam", from, from+span, 10)
		if err != nil || len(got) != 1 {
			t.Fatalf("span %d: got %d, error %v", span, len(got), err)
		}
		x := got[0]
		if x.InstanceID != "a-new" || x.StatsStatus != "stale" || x.IngestBonding != nil || x.AppQueuePendingPkts != 1 ||
			x.AppShutdownDropPkts != 5 || x.SrcMbps != 12 || x.HasNativeStats ||
			x.FaultCode != model.FaultUpstreamOffline || x.FaultLayer != "upstream" || x.FaultSummary != "original outage" {
			t.Fatalf("span %d incoherent bucket: %+v", span, x)
		}
		if h := x.TimelineBucket; h == nil || h.Samples != 2 || h.NativeSamples != 1 || !h.InstanceChanged ||
			h.LatestTS != from+1 || h.FaultTS != from+1 || h.IngestTS == nil ||
			h.IngestTS.TSPackets != 99 || h.IngestTS.CCErrors != 2 || h.IngestTS.SyncErrors != 3 || h.IngestTS.TEIErrors != 5 ||
			x.IngestTS != nil || x.AppIntervalAccounting != nil {
			t.Fatalf("span %d metadata: %+v", span, h)
		}
	}
}

func TestTimelineIntervalAccountingAggregatesSignedPendingChange(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "interval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const start = 1728000000
	first := model.ChannelSample{
		Timestamp: start + 1, NodeID: "vps", ChannelID: "cam", InstanceID: "same",
		AppIntervalAccounting: &model.AppIntervalAccounting{PendingDeltaPkts: 3, PendingDeltaBytes: 3948},
	}
	second := first
	second.Timestamp++
	second.AppIntervalAccounting = &model.AppIntervalAccounting{PendingDeltaPkts: -2, PendingDeltaBytes: -2632}
	if err := st.InsertSamples(ctx, model.HostSample{NodeID: "vps", Timestamp: start}, []model.ChannelSample{first, second}); err != nil {
		t.Fatal(err)
	}
	out, err := st.QueryChannelTimeline(ctx, "vps", "cam", start, start+300, 10)
	if err != nil || len(out) != 1 {
		t.Fatalf("history: %v %v", out, err)
	}
	if got := out[0].AppIntervalAccounting; got == nil || got.PendingDeltaPkts != 1 || got.PendingDeltaBytes != 1316 || got.PktImbalance != 0 || got.ByteImbalance != 0 {
		t.Fatalf("aggregate interval accounting: %+v", got)
	}
}

func TestTimelineDownsamplingPreservesRelayBoundariesAndMixedQueueClasses(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "v402.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const start int64 = 1728000000
	makeRow := func(channel string, offset int64, b *model.RelayIntervalBounds) model.ChannelSample {
		return model.ChannelSample{
			Timestamp: start + offset, NodeID: "vps", ChannelID: channel, InstanceID: "shared",
			HasNativeStats: true, AppConservationKnown: true, AppQueueDrops: 2, AppQueueDropBytes: 2048,
			AppIntervalAccounting: &model.AppIntervalAccounting{}, RelayIntervalBounds: b,
		}
	}
	from := start * 1000
	first := model.RelayIntervalBounds{FromMs: from, ToMs: from + 1000, OpenPkts: 9, OpenBytes: 9216, ClosePkts: 5, CloseBytes: 5120}
	last := model.RelayIntervalBounds{FromMs: from + 1000, ToMs: from + 2000, OpenPkts: 5, OpenBytes: 5120, ClosePkts: 3, CloseBytes: 3072}
	set := []model.ChannelSample{makeRow("good", 1, &first), makeRow("good", 2, &last), makeRow("gap", 1, &first)}
	set[0].AppIntervalAccounting = &model.AppIntervalAccounting{PktImbalance: 1}
	set[1].AppIntervalAccounting = &model.AppIntervalAccounting{PktImbalance: -1}
	set[1].QueueDropClasses = &model.QueueDropClasses{ConnectedPkts: 2, ConnectedBytes: 2048}
	copy := last
	copy.FromMs++
	set = append(set, makeRow("gap", 2, &copy))
	if err := st.InsertSamples(ctx, model.HostSample{NodeID: "vps", Timestamp: start}, set); err != nil {
		t.Fatal(err)
	}
	good, err := st.QueryChannelTimeline(ctx, "vps", "good", start, start+50, 1)
	if err != nil || len(good) != 1 {
		t.Fatalf("history = %v, err = %v", good, err)
	}
	row := good[0]
	if b := row.RelayIntervalBounds; b == nil || b.FromMs != from || b.ToMs != from+2000 ||
		b.OpenPkts != 9 || b.ClosePkts != 3 || !b.AnyMismatch {
		t.Fatalf("unexpected combined boundaries: %+v", b)
	}
	if row.AppQueueDrops != 4 || row.QueueDropClasses == nil || row.QueueDropClasses.ConnectedPkts != 2 {
		t.Fatalf("lost classified or legacy drop totals: %+v", row)
	}
	gap, err := st.QueryChannelTimeline(ctx, "vps", "gap", start, start+50, 1)
	if err != nil || len(gap) != 1 || gap[0].RelayIntervalBounds != nil {
		t.Fatalf("gap qualified as continuous: %+v, err = %v", gap, err)
	}
}

func TestPruneOlderThanBatchedAndOrphanRollups(t *testing.T) {
	ctx := t.Context()
	st, err := openStore(filepath.Join(t.TempDir(), "prune.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const start int64 = 1728000000
	const expiredCount = 2300
	const keptCount = 300
	const cutoff = start + expiredCount

	rows := make([]model.ChannelSample, 0, expiredCount+keptCount)
	for i := range expiredCount + keptCount {
		s := timelineSample(start+int64(i), "cam-active")
		rows = append(rows, s)
	}
	if err := st.InsertSamples(ctx, model.HostSample{NodeID: "node", Timestamp: start}, rows); err != nil {
		t.Fatal(err)
	}

	// Insert an expired orphaned rollup (removed channel, NULL payload) and an unexpired rollup.
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO history_rollup_v1 (node_id, channel_id, bucket_ts, bucket_seconds, sample_json) VALUES (?, ?, ?, ?, NULL), (?, ?, ?, ?, NULL)`,
		"node", "cam-removed", cutoff-96, 96,
		"node", "cam-removed", cutoff, 96,
	); err != nil {
		t.Fatal(err)
	}

	deleted, err := st.PruneOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	// Expect exactly expiredCount channel rows + 1 host sample at start.
	if deleted != expiredCount+1 {
		t.Fatalf("deleted = %d, want %d", deleted, expiredCount+1)
	}

	var remaining int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_samples`).Scan(&remaining); err != nil || remaining != keptCount {
		t.Fatalf("remaining channel_samples = %d (err=%v), want %d", remaining, err, keptCount)
	}

	var expiredRollups, keptRollups int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM history_rollup_v1 WHERE channel_id = 'cam-removed' AND bucket_ts + bucket_seconds <= ?`, cutoff).Scan(&expiredRollups); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM history_rollup_v1 WHERE channel_id = 'cam-removed' AND bucket_ts >= ?`, cutoff).Scan(&keptRollups); err != nil {
		t.Fatal(err)
	}
	if expiredRollups != 0 || keptRollups != 1 {
		t.Fatalf("orphan rollups expired=%d kept=%d, want 0 and 1", expiredRollups, keptRollups)
	}
}

func TestStatsResetPersistence(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "reset.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	const sampleTS int64 = 1700001000
	if err := st.InsertSamples(ctx, model.HostSample{NodeID: "vps-1", Timestamp: sampleTS}, []model.ChannelSample{
		{NodeID: "vps-1", ChannelID: "srt-cam1", Timestamp: sampleTS, Mode: model.ModeSRTRelay, ProcessState: "running", HasNativeStats: true, SrcMbps: 8.5},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStatsReset(ctx, "cam1", sampleTS, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStatsReset(ctx, "cam1", sampleTS+20, "ops"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	resets, err := reopened.LoadStatsResets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resets["cam1"] != sampleTS+20 {
		t.Fatalf("loaded reset_ts = %d, want %d", resets["cam1"], sampleTS+20)
	}

	// Historical samples MUST remain untouched.
	rows, err := reopened.QueryChannelTimeline(ctx, "vps-1", "srt-cam1", sampleTS-10, sampleTS+10, 100)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected historical sample preserved, got %d err=%v", len(rows), err)
	}

	if err := reopened.ClearStatsReset(ctx, "cam1"); err != nil {
		t.Fatal(err)
	}
	resets, err = reopened.LoadStatsResets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := resets["cam1"]; exists {
		t.Fatalf("expected cam1 reset cleared, got %+v", resets)
	}
}

func TestTimelineBucketWidthOverflowAndOrphanClose(t *testing.T) {
	// Extreme negative/positive bounds must never wrap signed int64.
	if b := timelineBucketWidth(-1<<62, 1<<62, 900); b <= 0 {
		t.Fatalf("timelineBucketWidth overflowed: %d", b)
	}
	if b := timelineBucketWidth(100, 50, 900); b != 1 {
		t.Fatalf("reversed range bucket = %d, want 1", b)
	}

	st, err := openStore(filepath.Join(t.TempDir(), "scoped.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	id, err := st.OpenFaultEvent(ctx, model.FaultEvent{StartTS: 100, NodeID: "vps-1", SignalGroupID: "cam1", ChannelID: "srt-cam1", Severity: model.SeverityCriticalOutage})
	if err != nil || id <= 0 {
		t.Fatalf("OpenFaultEvent err=%v id=%d", err, id)
	}
	closed, err := st.CloseOrphanFaultEvents(ctx, 200)
	if err != nil || closed != 1 {
		t.Fatalf("CloseOrphanFaultEvents = (%d, %v), want (1, nil)", closed, err)
	}

	// Verify writeHistoryBatch succeeds when unrelated channels/timestamps exist.
	ts := int64(1700000001) // divisible by 3
	if err := st.InsertSamples(ctx, model.HostSample{Timestamp: ts, NodeID: "vps-1"}, []model.ChannelSample{
		{Timestamp: ts, NodeID: "vps-1", ChannelID: "srt-cam1", SrcMbps: 5, DstMbps: 5, HasNativeStats: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.writeHistoryBatch(ctx, historyKey{node: "vps-1", channel: "srt-cam1"}, ts-3, ts, 3, false); err != nil {
		t.Fatalf("writeHistoryBatch failed: %v", err)
	}
}
