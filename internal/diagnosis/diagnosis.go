package diagnosis

import (
	"fmt"
	"strings"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// ChannelContext provides static identity so status messages cite exact devices and carriers.
type ChannelContext struct {
	SignalName     string
	DirectionLabel string
	Carrier        string
	SrcDevice      string
	DstDevice      string
	StreamDisabled bool
	ExpectedActive bool
	PrevRestarts   int
}

// DiagnoseChannel classifies a single channel sample into a deterministic FaultCode, FaultLayer,
// and terse broadcast-operations status line while strictly separating:
//   - stale/missing stats vs zero loss
//   - host-level UDP errors (never blamed on a channel without channel-level evidence!)
//   - physical Bonding member path degradation and observed local group counters
//   - SRT group/protocol unrecovered drops
//   - application-layer send/queue/connect/rx errors (excluding normal reconnect live-edge flush)
//   - MPEG-TS continuity anomalies
func DiagnoseChannel(
	sample model.ChannelSample,
	host model.HostSample,
	cctx ChannelContext,
	th config.ThresholdConfig,
) (model.FaultCode, string, string) {
	return diagnoseChannel(&sample, host, cctx, th)
}

func diagnoseChannel(
	sample *model.ChannelSample,
	host model.HostSample,
	cctx ChannelContext,
	th config.ThresholdConfig,
) (model.FaultCode, string, string) {
	if cctx.StreamDisabled {
		return model.FaultStreamStopped, "none", "已停止"
	}
	srcName := cctx.SrcDevice
	if srcName == "" {
		srcName = "发端"
	}
	dstName := cctx.DstDevice
	if dstName == "" {
		dstName = "收端"
	}
	tag := ""
	if cctx.Carrier != "" {
		tag = cctx.Carrier + " · "
	}

	// 1. Layer 2: Cloud process / channel health
	switch sample.ProcessState {
	case "exited", "dead", "created", "paused", "removing", "restarting", "not_found":
		return model.FaultCloudProcessDown, "cloud",
			fmt.Sprintf("%s中转通道未运行 (%s / 重启 %d 次) · %s/%s",
				tag, sample.ProcessState, sample.RestartCount, sample.NodeID, sample.ChannelID)
	case "running":
	default:
		return model.FaultNoNativeStats, "cloud", tag + "中转进程状态未知 · 媒体状态待确认"
	}
	if sample.StatsStale || sample.StatsStatus == "stale" {
		return model.FaultStatsStale, "cloud",
			fmt.Sprintf("%s原生引擎遥测过期（已滞后 %.1fs）· %s/%s",
				tag, float64(sample.StatsAgeMs)/1000.0, sample.NodeID, sample.ChannelID)
	}
	if !sample.HasNativeStats || (sample.StatsStatus != "" && sample.StatsStatus != "ok") {
		var status string
		switch sample.StatsStatus {
		case "invalid":
			status = "引擎遥测数据无效"
		case "unsupported":
			status = "此通道不支持引擎遥测"
		default:
			status = "引擎遥测暂不可用"
		}
		return model.FaultNoNativeStats, "none", tag + status + " · 媒体状态待确认"
	}
	if sample.SrcConnected && protocolStatsMissing(sample.IngestStats) {
		return model.FaultNoNativeStats, "none", tag + "入站协议统计暂不可用 · 媒体状态待确认"
	}
	if sample.DstConnected && protocolStatsMissing(sample.EgressStats) {
		return model.FaultNoNativeStats, "none", tag + "出站协议统计暂不可用 · 媒体状态待确认"
	}

	minFlow := th.MinFlowMbps
	if minFlow <= 0 {
		minFlow = 0.10
	}

	upFlow := sample.SrcMbps >= minFlow
	downFlow := sample.DstMbps >= minFlow

	if !upFlow && !downFlow {
		if !cctx.ExpectedActive {
			return model.FaultIdleExpectedOff, "none", "待机"
		}
		return model.FaultUpstreamOffline, "upstream",
			fmt.Sprintf("%s推流端无信号 (0.00 Mb/s) · 中转正常 · 请检查 %s", tag, srcName)
	}

	// Host-level UDP buffer errors require corroborating channel-level evidence
	// on an active (non-idle) channel (loss, drop, buffer cap, or TS discontinuity).
	channelHasUDPEvidence := sample.SrcLost > 0 ||
		sample.SrcDropped > 0 ||
		sample.DstDropped > 0 ||
		sample.BufCapped ||
		(sample.IngestTS != nil && sample.IngestTS.CCErrors > 0)
	if hostUDPBufferExceeded(host, th) && channelHasUDPEvidence {
		return model.FaultCloudUDPBufDrop, "cloud",
			fmt.Sprintf("%s宿主机 UDP 缓冲溢出 (+%d) 且本通道出现丢包/限幅 · %s",
				tag, host.UDPRcvbufErrors, sample.NodeID)
	}

	if upFlow && !downFlow && !sample.DstConnected {
		if sample.AppConnectErrors > 0 {
			return model.FaultAppEgressError, "app",
				fmt.Sprintf("%s出站连接失败 (%d 次) · 推流 %.2f Mb/s 正常 · 请检查 %s",
					tag, sample.AppConnectErrors, sample.SrcMbps, dstName)
		}
		return model.FaultDownstreamOffline, "downstream",
			fmt.Sprintf("%s等待拉流连接 · 推流 %.2f Mb/s (时延 %.0fms) 正常 · 请检查 %s",
				tag, sample.SrcMbps, sample.SrcRTTMs, dstName)
	}

	if !upFlow && downFlow {
		return model.FaultUpstreamOffline, "upstream",
			fmt.Sprintf("%s推流端中断 (%.2f Mb/s) · 中转正常 · 请检查 %s",
				tag, sample.SrcMbps, srcName)
	}

	if cctx.PrevRestarts >= 0 && sample.RestartCount > cctx.PrevRestarts {
		return model.FaultCloudProcessRestarted, "cloud",
			fmt.Sprintf("%s中转通道已重启 (%d→%d 次) · 当前本机入站 %.2f / 出站 %.2f Mb/s",
				tag, cctx.PrevRestarts, sample.RestartCount, sample.SrcMbps, sample.DstMbps)
	}

	// 3. Separate fault classes — never conflate app-layer, SRT group/protocol, TS continuity, or Bonding member path faults!

	// 3a. Application-layer media delivery / queue / rx errors (normal reconnect live-edge flush is NOT an error)
	queueDrops := sample.AppQueueDrops
	queueDetail := fmt.Sprintf("队列丢弃（未分类） %d", queueDrops)
	if drops := sample.QueueDropClasses; drops != nil {
		queueDrops -= drops.WaitingPkts
		queueDetail = fmt.Sprintf("已连接时队列丢弃 %d / 连接状态未知时丢弃 %d / 等待拉流时队列丢弃 %d",
			drops.ConnectedPkts, drops.UnknownPkts, drops.WaitingPkts)
	}
	if sample.AppSendErrs > 0 || queueDrops > 0 || sample.AppRxErrors > 0 || sample.AppConnectErrors > 0 {
		return model.FaultAppEgressError, "app",
			fmt.Sprintf("%sVPS 转发异常 · 发送接口失败 %d / %s / 连接失败 %d / 接收接口错误 %d",
				tag, sample.AppSendErrs, queueDetail, sample.AppConnectErrors, sample.AppRxErrors)
	}

	if upFlow && !downFlow {
		return model.FaultDownstreamOffline, "downstream",
			fmt.Sprintf("%s拉流会话已连接 · VPS 暂无发送流量 · 请核对 %s", tag, dstName)
	}

	// 3b. SRT protocol / group-level degradation (under Bonding, SrcDropped/DstDropped are native group-level drops)
	upRTTBad := th.HighRTTMs > 0 && sample.SrcRTTMs >= th.HighRTTMs
	upLossBad := th.HighLossPerSample > 0 && sample.SrcLost >= th.HighLossPerSample
	upRetransBad := th.HighRetrans > 0 && sample.SrcRetrans >= th.HighRetrans
	upBufferExhausted := sample.SrcTSBPDMs > 0 && sample.SrcRTTMs*4 > sample.SrcTSBPDMs
	upDegraded := upRTTBad || sample.SrcDropped > 0 || upLossBad || upRetransBad || upBufferExhausted

	downRTTBad := th.HighRTTMs > 0 && sample.DstRTTMs >= th.HighRTTMs
	downLossBad := th.HighLossPerSample > 0 && sample.DstLost >= th.HighLossPerSample
	downRetransBad := th.HighRetrans > 0 && sample.DstRetrans >= th.HighRetrans
	downDegraded := downRTTBad || sample.DstDropped > 0 || downLossBad || downRetransBad

	if upDegraded && !downDegraded {
		if upBufferExhausted && sample.SrcDropped == 0 && !upRTTBad && !upLossBad && !upRetransBad {
			return model.FaultUpstreamDegraded, "upstream",
				fmt.Sprintf("%s推流段延迟设置低于经验参考（4×RTT %.0fms 超过设定缓冲 %.0fms）· 出站未发现该类异常",
					tag, sample.SrcRTTMs*4, sample.SrcTSBPDMs)
		}
		return model.FaultUpstreamDegraded, "upstream",
			fmt.Sprintf("%s推流端 → VPS · SRT 波动 · 时延 %.0fms / 丢包 %d / 重传 %d / 弃包 %d · 出站未发现该类异常",
				tag, sample.SrcRTTMs, sample.SrcLost, sample.SrcRetrans, sample.SrcDropped)
	}
	if downDegraded && !upDegraded {
		return model.FaultDownstreamDegraded, "downstream",
			fmt.Sprintf("%sVPS → 拉流端 · SRT 波动 · 时延 %.0fms / 丢包 %d / 重传 %d / 弃包 %d · 入站未发现该类异常",
				tag, sample.DstRTTMs, sample.DstLost, sample.DstRetrans, sample.DstDropped)
	}
	if upDegraded && downDegraded {
		return model.FaultUpstreamDegraded, "upstream",
			fmt.Sprintf("%s推流与拉流 SRT 均波动 · 推流 %.0fms(弃%d) / 拉流 %.0fms(弃%d)",
				tag, sample.SrcRTTMs, sample.SrcDropped, sample.DstRTTMs, sample.DstDropped)
	}

	// 3c. MPEG-TS Continuity Counter / Sync / TEI media continuity anomaly (distinct from SRT packet loss)
	var inCC, outCC, tsSync, tsTEI int64
	if sample.IngestTS != nil {
		inCC = sample.IngestTS.CCErrors
		tsSync += sample.IngestTS.SyncErrors
		tsTEI += sample.IngestTS.TEIErrors
	}
	if sample.EgressTS != nil {
		outCC = sample.EgressTS.CCErrors
		tsSync += sample.EgressTS.SyncErrors
		tsTEI += sample.EgressTS.TEIErrors
	}
	if inCC > 0 || outCC > 0 || tsSync > 0 || tsTEI > 0 {
		return model.FaultTSContinuityError, "media",
			fmt.Sprintf("%sMPEG-TS 媒体连续性异常 · 入站 连续性错误 %d / 出站 连续性错误 %d / Sync %d / TEI %d（非精确丢包数）",
				tag, inCC, outCC, tsSync, tsTEI)
	}

	// 3d. Report physical path and group observations independently.
	if msg := checkBondingPathDegraded(sample.IngestBonding, "入站"); msg != "" {
		return model.FaultPathMemberDegraded, "path", tag + msg
	}
	if msg := checkBondingPathDegraded(sample.EgressBonding, "出站"); msg != "" {
		return model.FaultPathMemberDegraded, "path", tag + msg
	}

	if strings.Contains(sample.PathMedium, "LO") {
		return model.FaultTunnelLOWarning, "tunnel",
			fmt.Sprintf("%s经本机隧道转发 · 入 %.2f / 出 %.2f Mb/s（外层隧道可能掩盖丢包）",
				tag, sample.SrcMbps, sample.DstMbps)
	}

	return model.FaultHealthy, "none",
		fmt.Sprintf("%s正常 · 推流 %.2f / 拉流 %.2f Mb/s · 时延 %.0f/%.0f ms",
			tag, sample.SrcMbps, sample.DstMbps, sample.SrcRTTMs, sample.DstRTTMs)
}

func hostUDPBufferExceeded(host model.HostSample, th config.ThresholdConfig) bool {
	return th.UDPBufDropTrigger > 0 && host.UDPRcvbufErrors >= th.UDPBufDropTrigger
}

func protocolStatsMissing(stats *model.LegTelemetry) bool {
	return stats != nil && (stats.Status == "unavailable" || stats.Status == "stale" || stats.Status == "invalid")
}

func bondingPathStatus(b *model.BondingGroupStatus) (broken int, degraded bool) {
	if b == nil || !b.Enabled {
		return 0, false
	}
	for _, m := range b.Members {
		if strings.EqualFold(m.Status, "broken") {
			broken++
		}
	}
	return broken, broken > 0 || b.GroupState == "degraded" || b.PathTotalDropped > 0
}

func checkBondingPathDegraded(b *model.BondingGroupStatus, label string) string {
	broken, degraded := bondingPathStatus(b)
	if !degraded {
		return ""
	}
	path := fmt.Sprintf("%s Bonding 成员路径降级 · %d 条断开 · 路径弃包 %d", label, broken, b.PathTotalDropped)
	native := b.NativeGroup
	if !native.Supported || !native.Valid || native.GroupDropPkts == nil {
		return path + " · 组级统计不可用"
	}
	if b.Direction == "ingest" && native.RemoteRcvStatsStatus == "local_receiver" {
		return fmt.Sprintf("%s · 本机组接收弃包 %d", path, *native.GroupDropPkts)
	}
	if b.Direction == "egress" {
		return fmt.Sprintf("%s · SRT 组发送丢弃 %d · 远端接收状态未知", path, *native.GroupDropPkts)
	}
	return path + " · 组接收状态未知"
}

// IsLegHealthy reports healthy local relay observations.
func IsLegHealthy(code model.FaultCode) bool {
	return code == model.FaultHealthy || code == model.FaultTunnelLOWarning
}

// IsLegHardOutage reports absent relay flow or a confirmed process failure.
func IsLegHardOutage(code model.FaultCode) bool {
	switch code {
	case model.FaultCloudProcessDown,
		model.FaultUpstreamOffline,
		model.FaultDownstreamOffline:
		return true
	default:
		return false
	}
}

// EvaluateSignalGroup aggregates primary & backup legs across VPS nodes into
// relay severity, status text, and the label of an observed healthy alternate relay.
func EvaluateSignalGroup(
	grp config.SignalGroupConfig,
	legs []model.LegLiveView,
) (model.GroupSeverity, string, string) {
	if !grp.IsEnabled() {
		return model.SeverityStopped, "已停止", ""
	}

	var healthyLegs []model.LegLiveView
	var idleLegs []model.LegLiveView
	var degradedLegs []model.LegLiveView
	var outageLegs []model.LegLiveView
	var unknownLegs []model.LegLiveView

	for _, leg := range legs {
		code := leg.Sample.FaultCode
		switch {
		case !leg.NodeOnline || code == model.FaultNodeUnreachable || code == model.FaultNoNativeStats || code == model.FaultStatsStale || code == "":
			unknownLegs = append(unknownLegs, leg)
		case IsLegHealthy(code):
			healthyLegs = append(healthyLegs, leg)
		case !grp.ExpectedActive && code == model.FaultIdleExpectedOff:
			idleLegs = append(idleLegs, leg)
		case IsLegHardOutage(code):
			outageLegs = append(outageLegs, leg)
		default:
			degradedLegs = append(degradedLegs, leg)
		}
	}

	if len(legs) == 0 {
		return model.SeverityTelemetryUnknown, "暂无通道遥测", ""
	}
	if len(unknownLegs) > 0 {
		var observations []string
		for _, leg := range unknownLegs {
			observations = append(observations, shortLegTag(leg)+" "+shortFault(leg))
		}
		for _, leg := range outageLegs {
			observations = append(observations, shortLegTag(leg)+" "+shortFault(leg))
		}
		for _, leg := range degradedLegs {
			observations = append(observations, shortLegTag(leg)+" "+shortFault(leg))
		}
		for _, leg := range healthyLegs {
			observations = append(observations, observedFlow(leg))
		}
		return model.SeverityTelemetryUnknown, strings.Join(observations, " · "), ""
	}

	if len(idleLegs) == len(legs) {
		return model.SeverityIdle, "待机", ""
	}

	if len(healthyLegs) > 0 && len(healthyLegs)+len(idleLegs) == len(legs) {
		if len(healthyLegs) >= 2 {
			return model.SeverityHealthy,
				observedFlow(healthyLegs[0]) + " · " + observedFlow(healthyLegs[1]),
				""
		}
		return model.SeverityHealthy, healthyLegs[0].Sample.FaultSummary, ""
	}

	if len(legs) >= 2 && len(healthyLegs) >= 1 {
		prot := healthyLegs[0]
		protector := shortLegTag(prot)
		var badParts []string
		for _, l := range append(outageLegs, degradedLegs...) {
			badParts = append(badParts, fmt.Sprintf("%s %s", shortLegTag(l), shortFault(l)))
		}
		return model.SeverityDegradedProtected,
			strings.Join(badParts, "，") + " · " + observedFlow(prot),
			protector
	}

	if len(outageLegs) == len(legs) {
		if len(legs) == 1 {
			return model.SeverityCriticalOutage, outageLegs[0].Sample.FaultSummary, ""
		}
		var outages []string
		for _, leg := range outageLegs {
			outages = append(outages, shortLegTag(leg)+" "+shortFault(leg))
		}
		return model.SeverityCriticalOutage, "各转发路径均异常 · " + strings.Join(outages, " / "), ""
	}

	if len(outageLegs) > 0 {
		return model.SeverityDegradedSingle, shortLegTag(outageLegs[0]) + " " + shortFault(outageLegs[0]) + " · 暂无健康路径", ""
	}

	if len(degradedLegs) > 0 {
		return model.SeverityDegradedSingle, degradedLegs[0].Sample.FaultSummary, ""
	}

	return model.SeverityIdle, "无数据", ""
}

func observedFlow(l model.LegLiveView) string {
	return fmt.Sprintf("%s 本机入站 %.1f / 出站 %.1f Mb/s", shortLegTag(l), l.Sample.SrcMbps, l.Sample.DstMbps)
}

func shortLegTag(l model.LegLiveView) string {
	role := "主"
	if l.Role == "backup" {
		role = "备"
	} else if l.Role == "single" {
		role = "单"
	}
	if l.Carrier != "" {
		return fmt.Sprintf("%s(%s·%s)", role, l.NodeID, l.Carrier)
	}
	return fmt.Sprintf("%s(%s/%s)", role, l.NodeID, l.ChannelID)
}

func shortFault(l model.LegLiveView) string {
	if !l.NodeOnline || l.Sample.FaultCode == model.FaultNodeUnreachable {
		return "管理遥测不可达"
	}
	switch l.Sample.FaultCode {
	case model.FaultCloudProcessDown:
		return "进程异常"
	case model.FaultCloudProcessRestarted:
		return "通道已重启"
	case model.FaultCloudUDPBufDrop:
		return "主机UDP丢包"
	case model.FaultUpstreamOffline:
		return "入站无流"
	case model.FaultDownstreamOffline:
		return "出站无流"
	case model.FaultUpstreamDegraded:
		return "上行SRT波动"
	case model.FaultDownstreamDegraded:
		return "下行SRT波动"
	case model.FaultPathMemberDegraded:
		return "成员链路异常"
	case model.FaultAppEgressError:
		return "应用层发包异常"
	case model.FaultTSContinuityError:
		return "TS连续性异常"
	case model.FaultStatsStale:
		return "遥测过期"
	case model.FaultNoNativeStats, "":
		return "遥测未知"
	default:
		return string(l.Sample.FaultCode)
	}
}
