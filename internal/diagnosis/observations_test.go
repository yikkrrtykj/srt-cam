package diagnosis

import (
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestIndependentDiagnosticsPreserveLegacyPriority(t *testing.T) {
	th := config.DefaultNodeConfig().Thresholds
	ctx := ChannelContext{ExpectedActive: true}
	s := model.ChannelSample{Timestamp: 100, ProcessState: "running", HasNativeStats: true, StatsStatus: "ok",
		SrcConnected: true, DstConnected: true, SrcMbps: 9, DstMbps: 9,
		SrcRTTMs: th.HighRTTMs + 1, DstRTTMs: th.HighRTTMs + 2}
	check := func(want model.FaultCode, keys ...string) {
		t.Helper()
		DiagnoseSample(&s, model.HostSample{}, ctx, th)
		if s.FaultCode != want {
			t.Fatalf("legacy code %q; want %q", s.FaultCode, want)
		}
		for _, key := range keys {
			if got := s.DiagnosticObservations[key]; got.FirstTS != 100 || got.LastTS != 100 {
				t.Errorf("%s evidence = %+v", key, got)
			}
		}
	}
	check(model.FaultUpstreamDegraded, "input_rtt", "output_rtt")
	s.SrcLost, s.DstRetrans = th.HighLossPerSample+1, th.HighRetrans+1
	check(model.FaultUpstreamDegraded, "input_quality", "output_quality")
	s.AppSendErrs = 2
	check(model.FaultAppEgressError, "relay_io", "input_quality", "output_quality")
	s.EgressStats = &model.LegTelemetry{Status: "unavailable"}
	check(model.FaultNoNativeStats, "input_rtt", "output_unavailable")
	DiagnoseSample(&s, model.HostSample{UDPRcvbufErrors: th.UDPBufDropTrigger}, ctx, th)
	if s.FaultCode != model.FaultNoNativeStats || s.DiagnosticObservations["relay_udp"].FirstTS != 100 {
		t.Fatalf("valid Input and host evidence lost behind unavailable Output: %+v", s.DiagnosticObservations)
	}
	if _, ok := s.DiagnosticObservations["output_rtt"]; ok {
		t.Fatal("unavailable Output generated an RTT fault")
	}
	s.EgressStats = nil
	drops := int64(2)
	s.IngestBonding = &model.BondingGroupStatus{Enabled: true, Valid: true, GroupState: "degraded",
		NativeGroup: model.GroupNativeStatsStatus{Supported: true, Valid: true, GroupDropPkts: &drops}}
	check(model.FaultAppEgressError, "input_path", "input_group_drop", "output_rtt")
	if _, ok := s.DiagnosticObservations["input_rtt"]; ok {
		t.Fatal("Bonding member RTT was attributed to the logical group")
	}
}

func TestLiveRouteSimultaneousObservations(t *testing.T) {
	th := config.DefaultNodeConfig().Thresholds
	for _, tt := range []struct {
		name string
		set  func(*model.ChannelSample, *model.HostSample)
		code model.FaultCode
		keys []string
	}{
		{"send and output retransmits", func(s *model.ChannelSample, _ *model.HostSample) {
			s.AppSendErrs, s.DstRetrans = 2, 67
		}, model.FaultAppEgressError, []string{"relay_io", "output_quality"}},
		{"both retransmit", func(s *model.ChannelSample, _ *model.HostSample) {
			s.SrcRetrans, s.DstRetrans = 41, 73
		}, model.FaultUpstreamDegraded, []string{"input_quality", "output_quality"}},
		{"UDP and input retransmits", func(s *model.ChannelSample, host *model.HostSample) {
			host.UDPRcvbufErrors, s.BufCapped, s.SrcRetrans = th.UDPBufDropTrigger, true, 54
		}, model.FaultCloudUDPBufDrop, []string{"relay_udp", "input_quality"}},
		{"input latency and output retransmits", func(s *model.ChannelSample, _ *model.HostSample) {
			s.SrcTSBPDMs, s.DstRetrans = 120, 62
		}, model.FaultUpstreamDegraded, []string{"input_latency_risk", "output_quality"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := model.ChannelSample{Timestamp: 100, ProcessState: "running", HasNativeStats: true, StatsStatus: "ok",
				SrcConnected: true, DstConnected: true, SrcMbps: 9, DstMbps: 9, SrcRTTMs: 50, DstRTTMs: 60}
			host := model.HostSample{}
			tt.set(&s, &host)
			ctx := ChannelContext{ExpectedActive: true}
			DiagnoseSample(&s, host, ctx, th)
			if s.FaultCode != tt.code || len(s.DiagnosticObservations) != len(tt.keys) {
				t.Fatalf("fault %s, observations %+v", s.FaultCode, s.DiagnosticObservations)
			}
			for _, key := range tt.keys {
				if got := s.DiagnosticObservations[key]; got.FirstTS != s.Timestamp || got.LastTS != s.Timestamp {
					t.Fatalf("missing current observation %s: %+v", key, got)
				}
			}
			s.StatsStale = true
			DiagnoseSample(&s, host, ctx, th)
			if len(s.DiagnosticObservations) != 1 || s.DiagnosticObservations["telemetry_unavailable"].FirstTS != s.Timestamp {
				t.Fatalf("stale evidence reused: %+v", s.DiagnosticObservations)
			}
		})
	}
}

func TestDiagnosticInterruptionEvidence(t *testing.T) {
	th := config.DefaultNodeConfig().Thresholds
	ctx := ChannelContext{ExpectedActive: true}
	s := model.ChannelSample{Timestamp: 10, ProcessState: "running", HasNativeStats: true, StatsStatus: "ok",
		ConnectionTotals: &model.ConnectionCounts{SourceSuccess: 1, DestinationSuccess: 2}}
	DiagnoseSample(&s, model.HostSample{}, ctx, th)
	for _, key := range []string{"input_interruption", "output_interruption"} {
		if s.DiagnosticObservations[key].FirstTS != 10 {
			t.Fatalf("missing %s: %+v", key, s.DiagnosticObservations)
		}
	}
	s.ConnectionTotals = &model.ConnectionCounts{}
	DiagnoseSample(&s, model.HostSample{}, ctx, th)
	if s.DiagnosticObservations["output_waiting"].FirstTS != 10 {
		t.Fatalf("initial wait was not distinguished: %+v", s.DiagnosticObservations)
	}
	s.ProcessState = "exited"
	DiagnoseSample(&s, model.HostSample{}, ctx, th)
	if s.DiagnosticObservations["relay_interruption"].FirstTS != 10 {
		t.Fatalf("relay interruption lost: %+v", s.DiagnosticObservations)
	}
	ctx.StreamDisabled = true
	DiagnoseSample(&s, model.HostSample{}, ctx, th)
	if s.DiagnosticObservations["planned_stop"].FirstTS != 10 || len(s.DiagnosticObservations) != 1 {
		t.Fatalf("planned stop became an interruption: %+v", s.DiagnosticObservations)
	}
}
