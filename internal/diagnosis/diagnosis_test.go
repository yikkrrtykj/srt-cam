package diagnosis

import (
	"strings"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestUnavailableTelemetryCannotAssertMediaOutage(t *testing.T) {
	for _, status := range []string{"unavailable", "unsupported", "invalid"} {
		t.Run(status, func(t *testing.T) {
			s := model.ChannelSample{ProcessState: "running", StatsStatus: status}
			code, _, summary := DiagnoseChannel(s, model.HostSample{}, ChannelContext{ExpectedActive: true}, config.DefaultNodeConfig().Thresholds)
			if code != model.FaultNoNativeStats || IsLegHardOutage(code) || strings.Contains(summary, "中转正常") {
				t.Fatalf("unknown media state inferred from %s telemetry: %s %s", status, code, summary)
			}
		})
	}
}

func TestBondingPathEvidenceDoesNotAssertProtection(t *testing.T) {
	zero := int64(0)
	tests := []struct {
		name  string
		group model.BondingGroupStatus
		want  string
	}{
		{"unsupported", model.BondingGroupStatus{Enabled: true, PathTotalDropped: 2}, "组级统计不可用"},
		{"ingest", model.BondingGroupStatus{Enabled: true, Valid: true, Direction: "ingest", PathTotalDropped: 2,
			NativeGroup: model.GroupNativeStatsStatus{Supported: true, Valid: true, RemoteRcvStatsStatus: "local_receiver", GroupDropPkts: &zero}}, "本机组接收弃包 0"},
		{"egress", model.BondingGroupStatus{Enabled: true, Valid: true, Direction: "egress", PathTotalDropped: 2,
			NativeGroup: model.GroupNativeStatsStatus{Supported: true, Valid: true, RemoteRcvStatsStatus: "unsupported", GroupDropPkts: &zero}}, "远端接收状态未知"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := checkBondingPathDegraded(&tt.group, "测试")
			if !strings.Contains(msg, tt.want) || strings.Contains(msg, "已由") || strings.Contains(msg, "保护中") {
				t.Fatalf("unexpected diagnosis: %s", msg)
			}
		})
	}
}

func defaultThresholds() config.ThresholdConfig {
	return config.DefaultNodeConfig().Thresholds
}

func TestQueueClassEvidenceKeepsWaitingDropsOutOfPerformanceAlerts(t *testing.T) {
	s := model.ChannelSample{
		ProcessState: "running", HasNativeStats: true, SrcConnected: true, SrcMbps: 10,
		AppQueueDrops: 3, QueueDropClasses: &model.QueueDropClasses{WaitingPkts: 3},
	}
	ctx := ChannelContext{ExpectedActive: true}
	diagnose := func() model.FaultCode {
		code, _, _ := DiagnoseChannel(s, model.HostSample{}, ctx, defaultThresholds())
		return code
	}
	if code := diagnose(); code != model.FaultDownstreamOffline {
		t.Fatalf("expected-active waiting verdict: %s", code)
	}
	s.DstConnected, s.DstMbps = true, 10
	if code := diagnose(); code != model.FaultHealthy {
		t.Fatalf("waiting-only eviction after recovery: %s", code)
	}
	s.DstMbps = 0
	s.QueueDropClasses = &model.QueueDropClasses{ConnectedPkts: 3}
	if code := diagnose(); code != model.FaultAppEgressError {
		t.Fatalf("connected but stalled relay verdict: %s", code)
	}
}

func TestDiagnoseChannelAllScenarios(t *testing.T) {
	th := defaultThresholds()
	cctx := ChannelContext{
		SignalName:     "OB-PGM",
		DirectionLabel: "上海制作中心 → 海外现场",
		Carrier:        "电信",
		SrcDevice:      "上海Encoder#1(主)",
		DstDevice:      "现场Decoder#1(主)",
		ExpectedActive: true,
		PrevRestarts:   0,
	}

	healthyHost := model.HostSample{NodeID: "vps-1", CPUPercent: 15, UDPRcvbufErrors: 0}

	cases := []struct {
		name      string
		sample    model.ChannelSample
		host      model.HostSample
		cctx      ChannelContext
		wantCode  model.FaultCode
		wantLayer string
	}{
		{
			name: "healthy relay",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcRTTMs: 45,
				DstConnected: true, DstMbps: 12.0, DstRTTMs: 52,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultHealthy, wantLayer: "none",
		},
		{
			name: "cloud container exited",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "exited", RestartCount: 2,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultCloudProcessDown, wantLayer: "cloud",
		},
		{
			name: "host udp buffer drops WITHOUT channel evidence must NOT blame healthy channel",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcRTTMs: 40,
				DstConnected: true, DstMbps: 12.0, DstRTTMs: 45,
			},
			host:     model.HostSample{NodeID: "vps-1", UDPRcvbufErrors: 45},
			cctx:     cctx,
			wantCode: model.FaultHealthy, wantLayer: "none",
		},
		{
			name: "host udp buffer drops WITH channel evidence triggers CLOUD_UDP_BUF_DROP",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcDropped: 3, DstConnected: true, DstMbps: 12.0,
			},
			host:     model.HostSample{NodeID: "vps-1", UDPRcvbufErrors: 45},
			cctx:     cctx,
			wantCode: model.FaultCloudUDPBufDrop, wantLayer: "cloud",
		},
		{
			name: "stale engine telemetry triggers STATS_STALE",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true,
				StatsStale: true, StatsStatus: "stale", StatsAgeMs: 12400,
				SrcConnected: true, SrcMbps: 12.0, DstConnected: true, DstMbps: 12.0,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultStatsStale, wantLayer: "cloud",
		},
		{
			name: "upstream offline when expected active",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true,
				SrcMbps: 0, DstMbps: 0,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultUpstreamOffline, wantLayer: "upstream",
		},
		{
			name: "downstream offline while upstream healthy",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true,
				SrcMbps: 12.0, SrcRTTMs: 40, DstMbps: 0,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultDownstreamOffline, wantLayer: "downstream",
		},
		{
			name: "egress connect errors while upstream flowing triggers APP_EGRESS_ERROR",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true,
				SrcMbps: 12.0, SrcRTTMs: 40, DstMbps: 0, AppConnectErrors: 3,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultAppEgressError, wantLayer: "app",
		},
		{
			name: "upstream congestion only",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcMbps: 11.5, SrcRTTMs: 380, SrcDropped: 4,
				DstMbps: 11.5, DstRTTMs: 50, DstDropped: 0,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultUpstreamDegraded, wantLayer: "upstream",
		},
		{
			name: "downstream congestion only",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcMbps: 12.0, SrcRTTMs: 35, SrcDropped: 0,
				DstMbps: 11.8, DstRTTMs: 410, DstDropped: 7,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultDownstreamDegraded, wantLayer: "downstream",
		},
		{
			name: "LO tunnel caution",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "LO",
				SrcMbps: 12.0, SrcRTTMs: 12, DstMbps: 12.0, DstRTTMs: 15,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultTunnelLOWarning, wantLayer: "tunnel",
		},
		{
			name: "legacy container missing native stats not claimed loss-free",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: false, SrcConnected: true,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultNoNativeStats, wantLayer: "none",
		},
		{
			name: "V4.0.1 egress application queue drops trigger APP_EGRESS_ERROR",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcRTTMs: 40, SrcTSBPDMs: 250,
				DstConnected: true, DstMbps: 11.8, DstRTTMs: 45, AppQueueDrops: 5,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultAppEgressError, wantLayer: "app",
		},
		{
			name: "V4.0.1 egress application send errors trigger APP_EGRESS_ERROR",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcRTTMs: 40, SrcTSBPDMs: 250,
				DstConnected: true, DstMbps: 11.8, DstRTTMs: 45, AppSendErrs: 2,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultAppEgressError, wantLayer: "app",
		},
		{
			name: "V4.0.1 normal reconnect live-edge flush alone is NOT an error",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcRTTMs: 40, SrcTSBPDMs: 250,
				DstConnected: true, DstMbps: 12.0, DstRTTMs: 45, AppReconnectFlushPkts: 14,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultHealthy, wantLayer: "none",
		},
		{
			name: "V4.0.1 MPEG-TS continuity error classified separately",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcRTTMs: 40, SrcTSBPDMs: 250,
				DstConnected: true, DstMbps: 12.0, DstRTTMs: 45,
				IngestTS: &model.TSContinuitySample{TSPackets: 10000, CCErrors: 3, HasTSLock: true},
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultTSContinuityError, wantLayer: "media",
		},
		{
			name: "V4.0.1 Bonding member path degraded while group drop is 0 classified separately",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcRTTMs: 40, SrcTSBPDMs: 250, SrcDropped: 0,
				DstConnected: true, DstMbps: 12.0, DstRTTMs: 45,
				IngestBonding: &model.BondingGroupStatus{
					Enabled:          true,
					Direction:        "ingest",
					Mode:             "broadcast",
					GroupState:       "degraded",
					PathTotalDropped: 11,
					Members: []model.BondingMemberStatus{
						{SocketID: 1, Status: "running", Mbps: 12.0},
						{SocketID: 2, Status: "broken", Mbps: 0, Dropped: 11},
					},
				},
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultPathMemberDegraded, wantLayer: "path",
		},
		{
			name: "TSBPD buffer margin exhausted (4xRTT > TSBPD)",
			sample: model.ChannelSample{
				NodeID: "vps-1", ChannelID: "srt-cam5", Mode: model.ModeSRTRelay,
				ProcessState: "running", HasNativeStats: true, PathMedium: "WAN",
				SrcConnected: true, SrcMbps: 12.0, SrcRTTMs: 70, SrcTSBPDMs: 250,
				DstConnected: true, DstMbps: 12.0, DstRTTMs: 50,
			},
			host: healthyHost, cctx: cctx,
			wantCode: model.FaultUpstreamDegraded, wantLayer: "upstream",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, layer, summary := DiagnoseChannel(tc.sample, tc.host, tc.cctx, th)
			if code != tc.wantCode || layer != tc.wantLayer {
				t.Fatalf("got (%s, %s, %q), want (%s, %s)", code, layer, summary, tc.wantCode, tc.wantLayer)
			}
			if summary == "" {
				t.Fatalf("expected non-empty summary")
			}
		})
	}
}

func TestEvaluateSignalGroupRedundancy(t *testing.T) {
	grp := config.SignalGroupConfig{
		ID:             "en-pgm",
		Name:           "EN-PGM",
		Direction:      model.DirectionVenueToHub,
		RedundancyType: model.RedundancyMakitoBonding,
		ExpectedActive: true,
	}

	// Primary offline, backup healthy -> DEGRADED_PROTECTED
	sev, summary, protector := EvaluateSignalGroup(grp, []model.LegLiveView{
		{
			Role: "primary", NodeID: "vps-1", ChannelID: "srt-cam1", Carrier: "电信", NodeOnline: true,
			Sample: model.ChannelSample{FaultCode: model.FaultUpstreamOffline, FaultSummary: "电信上行中断"},
		},
		{
			Role: "backup", NodeID: "vps-3", ChannelID: "srt-cam1", Carrier: "联通", NodeOnline: true,
			Sample: model.ChannelSample{FaultCode: model.FaultHealthy, FaultSummary: "联通正常", SrcMbps: 12, DstMbps: 11},
		},
	})
	if sev != model.SeverityDegradedProtected {
		t.Fatalf("severity = %s, want DEGRADED_PROTECTED", sev)
	}
	if !strings.Contains(protector, "联通") || !strings.Contains(summary, "本机入站 12.0 / 出站 11.0") || strings.Contains(summary, "接管") {
		t.Fatalf("unexpected protected summary=%q protector=%q", summary, protector)
	}

	// One unavailable API and one confirmed failed path leave group media state unknown.
	legs := []model.LegLiveView{
		{
			Role: "primary", NodeID: "vps-1", ChannelID: "srt-cam1", Carrier: "电信", NodeOnline: false,
			Sample: model.ChannelSample{FaultCode: model.FaultNodeUnreachable, FaultSummary: "VPS-1 失联"},
		},
		{
			Role: "backup", NodeID: "vps-3", ChannelID: "srt-cam1", Carrier: "联通", NodeOnline: true,
			Sample: model.ChannelSample{FaultCode: model.FaultUpstreamOffline, FaultSummary: "联通中断"},
		},
	}
	sev2, summary2, protector2 := EvaluateSignalGroup(grp, legs)
	if sev2 != model.SeverityTelemetryUnknown || protector2 != "" ||
		!strings.Contains(summary2, "管理遥测不可达") || !strings.Contains(summary2, "入站无流") {
		t.Fatalf("unknown peer plus known outage = (%s, %q, %q)", sev2, summary2, protector2)
	}

	legs[0].NodeOnline = true
	legs[0].Sample.FaultCode = model.FaultCloudProcessDown
	if got, _, _ := EvaluateSignalGroup(grp, legs); got != model.SeverityCriticalOutage {
		t.Fatalf("two observed path outages = %s", got)
	}
	legs[0].Sample = model.ChannelSample{FaultCode: model.FaultHealthy, SrcMbps: 12, DstMbps: 11}
	got, summary, protector := EvaluateSignalGroup(grp, legs)
	if got != model.SeverityDegradedProtected || !strings.HasPrefix(protector, "主(") || strings.Contains(summary, "接管") {
		t.Fatalf("healthy primary, failed backup = (%s, %q, %q)", got, summary, protector)
	}

	for _, code := range []model.FaultCode{model.FaultNoNativeStats, model.FaultStatsStale} {
		legs[1].Sample.FaultCode = code
		got, summary, protector := EvaluateSignalGroup(grp, legs)
		if got != model.SeverityTelemetryUnknown || protector != "" || !strings.Contains(summary, "本机入站 12.0") {
			t.Fatalf("healthy relay with %s on its backup = (%s, %q, %q)", code, got, summary, protector)
		}
	}
}

func TestEvaluateSignalGroupExpectedActiveOff(t *testing.T) {
	grp := config.SignalGroupConfig{
		ID:             "cam2",
		Name:           "讯道 2",
		Direction:      model.DirectionVenueToHub,
		RedundancyType: model.RedundancySingle,
		ExpectedActive: false,
	}

	// 1. No stream flowing -> IDLE ("待机")
	sevIdle, summaryIdle, _ := EvaluateSignalGroup(grp, []model.LegLiveView{
		{
			Role: "single", NodeID: "vps-1", ChannelID: "srt-cam10", NodeOnline: true,
			Sample: model.ChannelSample{FaultCode: model.FaultIdleExpectedOff, FaultSummary: "待机"},
		},
	})
	if sevIdle != model.SeverityIdle || summaryIdle != "待机" {
		t.Fatalf("no-flow expected IDLE/待机, got (%s, %q)", sevIdle, summaryIdle)
	}

	// 2. Live stream with severe packet drops -> DEGRADED_SINGLE (must NOT masquerade as IDLE!)
	sevDrop, _, _ := EvaluateSignalGroup(grp, []model.LegLiveView{
		{
			Role: "single", NodeID: "vps-1", ChannelID: "srt-cam10", NodeOnline: true,
			Sample: model.ChannelSample{
				SrcConnected: true, SrcMbps: 13.8, DstConnected: true, DstMbps: 10.0,
				DstDropped: 731, FaultCode: model.FaultDownstreamDegraded,
				FaultSummary: "拉流段波动 · 弃包 731",
			},
		},
	})
	if sevDrop != model.SeverityDegradedSingle {
		t.Fatalf("live packet drop with expected_active=false got %s, want DEGRADED_SINGLE", sevDrop)
	}

	// 3. Live upstream pushing without downstream receiver -> CRITICAL_OUTAGE (UI displays 待拉流, NOT 待机)
	sevWait, _, _ := EvaluateSignalGroup(grp, []model.LegLiveView{
		{
			Role: "single", NodeID: "vps-1", ChannelID: "srt-cam10", NodeOnline: true,
			Sample: model.ChannelSample{
				SrcConnected: true, SrcMbps: 5.4, DstMbps: 0,
				FaultCode: model.FaultDownstreamOffline, FaultSummary: "等待拉流连接",
			},
		},
	})
	if sevWait != model.SeverityCriticalOutage {
		t.Fatalf("live awaiting downstream with expected_active=false got %s, want CRITICAL_OUTAGE", sevWait)
	}

	// 4. Dual-leg with expected_active=false: primary healthy, backup idle -> HEALTHY
	dualGrp := grp
	dualGrp.RedundancyType = model.RedundancyDualHardware
	sevDual, _, _ := EvaluateSignalGroup(dualGrp, []model.LegLiveView{
		{
			Role: "primary", NodeID: "vps-1", ChannelID: "srt-cam1", NodeOnline: true,
			Sample: model.ChannelSample{FaultCode: model.FaultHealthy, FaultSummary: "正常"},
		},
		{
			Role: "backup", NodeID: "vps-2", ChannelID: "srt-cam1", NodeOnline: true,
			Sample: model.ChannelSample{FaultCode: model.FaultIdleExpectedOff, FaultSummary: "待机"},
		},
	})
	if sevDual != model.SeverityHealthy {
		t.Fatalf("primary healthy + backup idle with expected_active=false got %s, want HEALTHY", sevDual)
	}
}

func TestRestartedRelayWithFlowDoesNotReportOutage(t *testing.T) {
	sample := model.ChannelSample{
		ProcessState: "running", RestartCount: 2, HasNativeStats: true,
		SrcConnected: true, DstConnected: true, SrcMbps: 12, DstMbps: 11,
	}
	ctx := ChannelContext{PrevRestarts: 1, ExpectedActive: true}
	sample.FaultCode, _, sample.FaultSummary = DiagnoseChannel(sample, model.HostSample{}, ctx, config.DefaultNodeConfig().Thresholds)
	if sample.FaultCode != model.FaultCloudProcessRestarted {
		t.Fatalf("flowing relay restart reported as %s", sample.FaultCode)
	}
	group := config.SignalGroupConfig{ExpectedActive: true}
	got, _, _ := EvaluateSignalGroup(group, []model.LegLiveView{{NodeOnline: true, Sample: sample}})
	if got != model.SeverityDegradedSingle {
		t.Fatalf("flowing single relay restart aggregated as %s", got)
	}
	sample.HasNativeStats = false
	code, _, _ := DiagnoseChannel(sample, model.HostSample{}, ctx, config.DefaultNodeConfig().Thresholds)
	if code != model.FaultNoNativeStats {
		t.Fatalf("running relay restart with missing data reported as %s", code)
	}
}

func TestZeroThresholdsAndIdleBufCapped(t *testing.T) {
	// Zero thresholds must NOT trigger false degradation storms.
	active := model.ChannelSample{
		ProcessState: "running", HasNativeStats: true, SrcConnected: true, DstConnected: true,
		SrcMbps: 8, DstMbps: 8, SrcRTTMs: 120, DstRTTMs: 120, SrcLost: 10, DstLost: 10, SrcRetrans: 5, DstRetrans: 5,
	}
	code, _, _ := DiagnoseChannel(active, model.HostSample{}, ChannelContext{ExpectedActive: true}, config.ThresholdConfig{MinFlowMbps: 0.1})
	if code != model.FaultHealthy {
		t.Fatalf("zero thresholds caused false alert: %s", code)
	}

	// Idle channel with BufCapped + host UDP errors must report IDLE, not CLOUD_UDP_BUF_DROP.
	idle := model.ChannelSample{
		ProcessState: "running", HasNativeStats: true, BufCapped: true,
	}
	th := config.ThresholdConfig{MinFlowMbps: 0.1, UDPBufDropTrigger: 1}
	code2, _, _ := DiagnoseChannel(idle, model.HostSample{UDPRcvbufErrors: 5}, ChannelContext{ExpectedActive: false}, th)
	if code2 != model.FaultIdleExpectedOff {
		t.Fatalf("idle channel blamed host UDP overflow: %s", code2)
	}
}
