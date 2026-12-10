package diagnosis

import (
	"strings"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// DiagnoseSample preserves the legacy priority result and records independent
// evidence for the workbench. Only contemporaneous observations qualify.
func DiagnoseSample(s *model.ChannelSample, host model.HostSample, cctx ChannelContext, th config.ThresholdConfig) {
	s.FaultCode, s.FaultLayer, s.FaultSummary = DiagnoseChannel(*s, host, cctx, th)
	s.DiagnosticObservations = nil
	mark := func(code string) {
		if s.DiagnosticObservations == nil {
			s.DiagnosticObservations = make(model.DiagnosticObservations)
		}
		s.DiagnosticObservations[code] = model.ObservationSpan{FirstTS: s.Timestamp, LastTS: s.Timestamp}
	}
	if cctx.StreamDisabled {
		mark("planned_stop")
		return
	}
	if s.FaultCode == model.FaultCloudProcessDown {
		if cctx.ExpectedActive {
			mark("relay_interruption")
		} else {
			mark("relay_inactive")
		}
		return
	}
	if s.ProcessState != "running" || s.StatsStale || !s.HasNativeStats || (s.StatsStatus != "" && s.StatsStatus != "ok") {
		mark("telemetry_unavailable")
		return
	}
	if cctx.PrevRestarts >= 0 && s.RestartCount > cctx.PrevRestarts {
		mark("relay_restart")
	}
	validInput := directionCountersObserved(s.IngestStats, s.IngestBonding, s.SrcConnected)
	validOutput := directionCountersObserved(s.EgressStats, s.EgressBonding, s.DstConnected)
	udpEvidence := s.BufCapped ||
		validInput && (s.SrcLost > 0 || s.SrcDropped > 0 || (s.IngestTS != nil && s.IngestTS.CCErrors > 0)) ||
		validOutput && s.DstDropped > 0
	if hostUDPBufferExceeded(host, th) && udpEvidence {
		mark("relay_udp")
	}
	if s.AppSendErrs > 0 || s.AppConnectErrors > 0 || s.AppRxErrors > 0 {
		mark("relay_io")
	}
	if s.QueueDropClasses != nil && s.QueueDropClasses.ConnectedPkts > 0 {
		mark("relay_queue")
	}
	srcSeen, dstSeen := int64(0), int64(0)
	if s.ConnectionTotals != nil {
		srcSeen, dstSeen = s.ConnectionTotals.SourceSuccess, s.ConnectionTotals.DestinationSuccess
	}
	observeDirection(mark, "input", s.IngestStats, s.IngestBonding, s.SrcConnected, srcSeen,
		s.SrcMbps, s.SrcRTTMs, s.SrcTSBPDMs, s.SrcLost, s.SrcRetrans, s.SrcDropped, cctx.ExpectedActive, th)
	observeDirection(mark, "output", s.EgressStats, s.EgressBonding, s.DstConnected, dstSeen,
		s.DstMbps, s.DstRTTMs, 0, s.DstLost, s.DstRetrans, s.DstDropped, cctx.ExpectedActive, th)
}

func observeDirection(mark func(string), direction string, stats *model.LegTelemetry, bonding *model.BondingGroupStatus,
	connected bool, connections int64, bitrate, rtt, latency float64, lost, retrans, dropped int64,
	expected bool, th config.ThresholdConfig) {
	if stats != nil && stats.Status != "" && stats.Status != "ok" && (connected || stats.Status != "unavailable") {
		mark(direction + "_unavailable")
		return
	}
	if !connected {
		if expected {
			if connections > 0 {
				mark(direction + "_interruption")
			} else {
				mark(direction + "_waiting")
			}
		}
		return
	}

	if bonding != nil && bonding.Enabled {
		if !bonding.Valid {
			mark(direction + "_unavailable")
			return
		}
		path := bonding.GroupState == "degraded" || bonding.PathTotalDropped > 0
		for _, member := range bonding.Members {
			path = path || strings.EqualFold(member.Status, "broken")
		}
		if path {
			mark(direction + "_path")
		}
		native := bonding.NativeGroup
		if native.Supported && native.Valid && native.GroupDropPkts != nil && *native.GroupDropPkts > 0 {
			mark(direction + "_group_drop")
		}
		return // Member RTT/counters cannot establish a logical group fault.
	}

	if expected && bitrate == 0 {
		mark(direction + "_idle")
	}
	if rtt > 0 && th.HighRTTMs > 0 && rtt >= th.HighRTTMs {
		mark(direction + "_rtt")
	}
	if (th.HighLossPerSample > 0 && lost >= th.HighLossPerSample) || (th.HighRetrans > 0 && retrans >= th.HighRetrans) {
		mark(direction + "_quality")
	}
	if dropped > 0 {
		mark(direction + "_drop")
	}
	if latency > 0 && rtt*4 > latency {
		mark(direction + "_latency_risk")
	}
}

func directionCountersObserved(stats *model.LegTelemetry, bonding *model.BondingGroupStatus, connected bool) bool {
	return connected && (stats == nil || stats.Status == "" || stats.Status == "ok") &&
		(bonding == nil || !bonding.Enabled || bonding.Valid)
}
