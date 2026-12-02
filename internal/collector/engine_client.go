package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// DefaultStatsStaleThresholdMs marks engine telemetry stale if sampled_at_ms lags fetch time beyond this window.
const DefaultStatsStaleThresholdMs = 6000

// EngineStats matches the JSON payload returned by native Rust srt-engine `GET /v1/stats`.
// All cumulative totals are monotonic per process instance_id and GET /v1/stats is strictly read-only.
type EngineStats struct {
	EngineVersion  string                  `json:"engine_version"`
	SRTVersion     string                  `json:"srt_version"`
	InstanceID     string                  `json:"instance_id"`
	ChannelID      string                  `json:"channel_id"`
	TSUnix         int64                   `json:"ts_unix"`
	SampledAtMs    int64                   `json:"sampled_at_ms"`
	UptimeSec      int64                   `json:"uptime_sec"`
	SampleSeq      uint64                  `json:"sample_seq"`
	VideoFPS       float64                 `json:"video_fps"`
	PreviewViewers int                     `json:"preview_viewers"`
	Ingest         EngineLegStats          `json:"ingest"`
	Egress         EngineLegStats          `json:"egress"`
	IngestBonding  EngineBondingGroup      `json:"ingest_bonding"`
	EgressBonding  EngineBondingGroup      `json:"egress_bonding"`
	App            EngineAppStats          `json:"app"`
	IngestTS       EngineTsCcStats         `json:"ingest_ts"`
	EgressTS       EngineTsCcStats         `json:"egress_ts"`
	Latency        EngineLatencyStats      `json:"latency"`
	SocketBuf      EngineSocketBuf         `json:"socket_buf"`
}

type EngineLegStats struct {
	Connected            bool    `json:"connected"`
	PeerIP               string  `json:"peer_ip"`
	Encrypted            bool    `json:"encrypted"`
	IsBonding            bool    `json:"is_bonding"`
	BondingMode          string  `json:"bonding_mode"`
	ReconnectsTotal      uint64  `json:"reconnects_total"`
	Mbps                 float64 `json:"mbps"`
	LogicalMbps          float64 `json:"logical_mbps"`
	PathMbps             float64 `json:"path_mbps"`
	RTTMs                float64 `json:"rtt_ms"`
	BufMs                float64 `json:"buf_ms"`
	TSBPDMs              float64 `json:"tsbpd_ms"`
	LinkBWMbps           float64 `json:"link_bw_mbps"`
	MaxBWMbps            float64 `json:"max_bw_mbps"`
	PktTotal             uint64  `json:"pkt_total"`
	PktUniqueTotal       uint64  `json:"pkt_unique_total"`
	ByteTotal            uint64  `json:"byte_total"`
	ByteUniqueTotal      uint64  `json:"byte_unique_total"`
	PktLostTotal         uint64  `json:"pkt_lost_total"`
	PktRetransTotal      uint64  `json:"pkt_retrans_total"`
	PktDroppedTotal      uint64  `json:"pkt_dropped_total"`
	PktBelatedTotal      uint64  `json:"pkt_belated_total"`
	PktNAKTotal          uint64  `json:"pkt_nak_total"`
	RemoteRcvStatsStatus string  `json:"remote_rcv_stats_status"`
	RemoteRcvDropPkts    *uint64 `json:"remote_rcv_drop_pkts,omitempty"`
	RemoteRcvLossPkts    *uint64 `json:"remote_rcv_loss_pkts,omitempty"`
	SampledAtMs          int64   `json:"sampled_at_ms"`
	StatsValid           bool    `json:"stats_valid"`
}

type EngineGroupNativeStats struct {
	Supported            bool    `json:"supported"`
	UniquePktsTotal      uint64  `json:"unique_pkts_total"`
	UniqueBytesTotal     uint64  `json:"unique_bytes_total"`
	UniqueMbps           float64 `json:"unique_mbps"`
	GroupDropPktsTotal   *uint64 `json:"group_drop_pkts_total,omitempty"`
	GroupDropBytesTotal  *uint64 `json:"group_drop_bytes_total,omitempty"`
	RemoteRcvStatsStatus string  `json:"remote_rcv_stats_status"`
	RemoteRcvDropPkts    *uint64 `json:"remote_rcv_drop_pkts,omitempty"`
	RemoteRcvLossPkts    *uint64 `json:"remote_rcv_loss_pkts,omitempty"`
}

type EngineBondingGroup struct {
	Enabled          bool                   `json:"enabled"`
	Direction        string                 `json:"direction"`
	Mode             string                 `json:"mode"`
	GroupID          int32                  `json:"group_id"`
	GroupState       string                 `json:"group_state"`
	SampledAtMs      int64                  `json:"sampled_at_ms"`
	Valid            bool                   `json:"valid"`
	NativeGroup      EngineGroupNativeStats `json:"native_group"`
	PathTotalMbps    float64                `json:"path_total_mbps"`
	PathTotalPkts    uint64                 `json:"path_total_pkts"`
	PathTotalBytes   uint64                 `json:"path_total_bytes"`
	PathTotalLost    uint64                 `json:"path_total_lost"`
	PathTotalRetrans uint64                 `json:"path_total_retrans"`
	PathTotalDropped uint64                 `json:"path_total_dropped"`
	Members          []EngineBondingMember  `json:"members,omitempty"`
}

type EngineBondingMember struct {
	SocketID        int32    `json:"socket_id"`
	MemberToken     int32    `json:"member_token"`
	PeerIP          string   `json:"peer_ip"`
	Status          string   `json:"status"`
	Weight          uint16   `json:"weight"`
	JoinedAtMs      int64    `json:"joined_at_ms"`
	SampledAtMs     int64    `json:"sampled_at_ms"`
	Valid           bool     `json:"valid"`
	RTTMs           *float64 `json:"rtt_ms,omitempty"`
	Mbps            float64  `json:"mbps"`
	PktTotal        uint64   `json:"pkt_total"`
	ByteTotal       uint64   `json:"byte_total"`
	PktLostTotal    uint64   `json:"pkt_lost_total"`
	PktRetransTotal uint64   `json:"pkt_retrans_total"`
	PktDroppedTotal uint64   `json:"pkt_dropped_total"`
	PktBelatedTotal *uint64  `json:"pkt_belated_total,omitempty"`
}

type EngineAppStats struct {
	RxOKPkts            uint64 `json:"rx_ok_pkts"`
	RxOKBytes           uint64 `json:"rx_ok_bytes"`
	TxOKPkts            uint64 `json:"tx_ok_pkts"`
	TxOKBytes           uint64 `json:"tx_ok_bytes"`
	TxFailedPkts        uint64 `json:"tx_failed_pkts"`
	TxFailedBytes       uint64 `json:"tx_failed_bytes"`
	QueueDropPkts       uint64 `json:"queue_drop_pkts"`
	QueueDropBytes      uint64 `json:"queue_drop_bytes"`
	ReconnectFlushPkts  uint64 `json:"reconnect_flush_pkts"`
	ReconnectFlushBytes uint64 `json:"reconnect_flush_bytes"`
	ShutdownDropPkts    uint64 `json:"shutdown_drop_pkts"`
	ShutdownDropBytes   uint64 `json:"shutdown_drop_bytes"`
	QueuePendingPkts    uint64 `json:"queue_pending_pkts"`
	QueuePendingBytes   uint64 `json:"queue_pending_bytes"`
	InflightPkts        uint64 `json:"inflight_pkts"`
	InflightBytes       uint64 `json:"inflight_bytes"`
	RxErrorsTotal       uint64 `json:"rx_errors_total"`
	ConnectErrorsTotal  uint64 `json:"connect_errors_total"`
	QueueDepth          int    `json:"queue_depth"`
	QueueCap            int    `json:"queue_cap"`
	QueuePeak           int    `json:"queue_peak"`
	ConservationOK      bool   `json:"conservation_ok"`
	PktImbalance        int64  `json:"pkt_imbalance"`
	ByteImbalance       int64  `json:"byte_imbalance"`
	LastError           string `json:"last_error"`
	LastRxError         string `json:"last_rx_error"`
	LastConnectError    string `json:"last_connect_error"`
}

type EngineTsCcStats struct {
	TSPacketsTotal           uint64 `json:"ts_packets_total"`
	CCErrorsTotal            uint64 `json:"cc_errors_total"`
	SyncErrorsTotal          uint64 `json:"sync_errors_total"`
	TEIErrorsTotal           uint64 `json:"tei_errors_total"`
	DuplicatePacketsTotal    uint64 `json:"duplicate_packets_total"`
	DiscontinuityEventsTotal uint64 `json:"discontinuity_events_total"`
	AdaptationOnlyPktsTotal  uint64 `json:"adaptation_only_pkts_total"`
	NullPacketsTotal         uint64 `json:"null_packets_total"`
	NonTSPayloadsTotal       uint64 `json:"non_ts_payloads_total"`
	PartialTSBytesTotal      uint64 `json:"partial_ts_bytes_total"`
	ActivePIDs               int    `json:"active_pids"`
	HasTSLock                bool   `json:"has_ts_lock"`
}

type EngineLatencyMetric struct {
	SamplesTotal  uint64   `json:"samples_total"`
	WindowSamples int      `json:"window_samples"`
	P50Ms         *float64 `json:"p50_ms,omitempty"`
	P95Ms         *float64 `json:"p95_ms,omitempty"`
	P99Ms         *float64 `json:"p99_ms,omitempty"`
	MaxMs         *float64 `json:"max_ms,omitempty"`
}

type EngineLatencyStats struct {
	QueueWait      EngineLatencyMetric `json:"queue_wait"`
	SrtSend        EngineLatencyMetric `json:"srt_send"`
	IngestToEgress EngineLatencyMetric `json:"ingest_to_egress"`
	QueuePeak      int                 `json:"queue_peak"`
}

type EngineSocketBuf struct {
	SrcReqBytes int64 `json:"src_req_bytes"`
	SrcEffBytes int64 `json:"src_eff_bytes"`
	DstReqBytes int64 `json:"dst_req_bytes"`
	DstEffBytes int64 `json:"dst_eff_bytes"`
	Capped      bool  `json:"capped"`
}

// FetchEngineStats performs a direct read-only loopback GET /v1/stats against a running srt-engine container.
func FetchEngineStats(ctx context.Context, client *http.Client, baseURL string) (EngineStats, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	endpoint := strings.TrimRight(baseURL, "/") + "/v1/stats"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return EngineStats{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return EngineStats{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return EngineStats{}, fmt.Errorf("srt-engine %s: HTTP %d", endpoint, resp.StatusCode)
	}
	var out EngineStats
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&out); err != nil {
		return EngineStats{}, fmt.Errorf("decode srt-engine stats: %w", err)
	}
	return out, nil
}

// EngineDeltaTracker turns monotonic cumulative srt-engine totals into exact per-sample interval
// deltas while reliably detecting restarts via explicit `instance_id` (plus sample_seq/uptime fallback).
type EngineDeltaTracker struct {
	prev             map[string]EngineStats
	staleThresholdMs int64
	nowMs            func() int64
}

func NewEngineDeltaTracker() *EngineDeltaTracker {
	return &EngineDeltaTracker{
		prev:             make(map[string]EngineStats),
		staleThresholdMs: DefaultStatsStaleThresholdMs,
		nowMs:            func() int64 { return time.Now().UnixMilli() },
	}
}

func (t *EngineDeltaTracker) Reset(channelID string) {
	delete(t.prev, channelID)
}

func (t *EngineDeltaTracker) Apply(channelID string, cur EngineStats, sample *model.ChannelSample) {
	fetchedMs := t.nowMs()
	prev, hasPrev := t.prev[channelID]
	restarted := !hasPrev ||
		(cur.InstanceID != "" && prev.InstanceID != "" && cur.InstanceID != prev.InstanceID) ||
		cur.SampleSeq < prev.SampleSeq ||
		cur.UptimeSec < prev.UptimeSec
	t.prev[channelID] = cur

	delta := func(curVal, prevVal uint64) int64 {
		if restarted {
			if !hasPrev {
				// First poll after control-plane boot: establish baseline without dumping lifetime totals.
				return 0
			}
			// Engine restarted with fresh process instance_id: include packets since new process started.
			return int64(curVal)
		}
		if curVal < prevVal {
			return int64(curVal)
		}
		return int64(curVal - prevVal)
	}

	deltaOpt := func(curVal, prevVal *uint64) *int64 {
		if curVal == nil {
			return nil
		}
		var pv uint64
		if prevVal != nil {
			pv = *prevVal
		}
		v := delta(*curVal, pv)
		return &v
	}

	sample.HasNativeStats = true
	sample.EngineVersion = cur.EngineVersion
	sample.InstanceID = cur.InstanceID
	sample.SampledAtMs = cur.SampledAtMs
	sample.FetchedAtMs = fetchedMs
	if cur.SampledAtMs > 0 {
		age := fetchedMs - cur.SampledAtMs
		if age < 0 {
			age = 0
		}
		sample.StatsAgeMs = age
		if age > t.staleThresholdMs {
			sample.StatsStale = true
			sample.StatsStatus = "stale"
		} else {
			sample.StatsStale = false
			sample.StatsStatus = "ok"
		}
	} else {
		sample.StatsStatus = "ok"
	}

	if cur.UptimeSec > 0 && sample.UptimeSec == 0 {
		sample.UptimeSec = cur.UptimeSec
	}
	sample.Encrypted = cur.Ingest.Encrypted || cur.Egress.Encrypted

	// Ingest metrics (logical deduplicated bitrate & group-level drops under Bonding)
	sample.SrcConnected = cur.Ingest.Connected
	sample.SrcPeerIP = cur.Ingest.PeerIP
	sample.SrcMbps = cur.Ingest.Mbps
	sample.IngestLogicalMbps = cur.Ingest.LogicalMbps
	sample.IngestPathMbps = cur.Ingest.PathMbps
	sample.SrcRTTMs = cur.Ingest.RTTMs
	sample.SrcBufMs = cur.Ingest.BufMs
	sample.SrcTSBPDMs = cur.Ingest.TSBPDMs
	sample.SrcLinkBWMbps = cur.Ingest.LinkBWMbps
	sample.SrcMaxBWMbps = cur.Ingest.MaxBWMbps
	sample.SrcPackets = delta(cur.Ingest.PktTotal, prev.Ingest.PktTotal)
	sample.SrcBytes = delta(cur.Ingest.ByteTotal, prev.Ingest.ByteTotal)
	sample.SrcLost = delta(cur.Ingest.PktLostTotal, prev.Ingest.PktLostTotal)
	sample.SrcRetrans = delta(cur.Ingest.PktRetransTotal, prev.Ingest.PktRetransTotal)
	sample.SrcDropped = delta(cur.Ingest.PktDroppedTotal, prev.Ingest.PktDroppedTotal)
	sample.SrcBelated = delta(cur.Ingest.PktBelatedTotal, prev.Ingest.PktBelatedTotal)
	sample.SrcReconnects = delta(cur.Ingest.ReconnectsTotal, prev.Ingest.ReconnectsTotal)

	// Egress metrics (strictly independent; remote decoder receipt is explicitly unsupported)
	sample.DstConnected = cur.Egress.Connected
	sample.DstPeerIP = cur.Egress.PeerIP
	sample.DstMbps = cur.Egress.Mbps
	sample.EgressLogicalMbps = cur.Egress.LogicalMbps
	sample.EgressPathMbps = cur.Egress.PathMbps
	sample.EgressRemoteRcvStatus = cur.Egress.RemoteRcvStatsStatus
	if sample.EgressRemoteRcvStatus == "" {
		sample.EgressRemoteRcvStatus = "unsupported"
	}
	sample.DstRTTMs = cur.Egress.RTTMs
	sample.DstBufMs = cur.Egress.BufMs
	sample.DstLinkBWMbps = cur.Egress.LinkBWMbps
	sample.DstMaxBWMbps = cur.Egress.MaxBWMbps
	sample.DstPackets = delta(cur.Egress.PktTotal, prev.Egress.PktTotal)
	sample.DstBytes = delta(cur.Egress.ByteTotal, prev.Egress.ByteTotal)
	sample.DstLost = delta(cur.Egress.PktLostTotal, prev.Egress.PktLostTotal)
	sample.DstRetrans = delta(cur.Egress.PktRetransTotal, prev.Egress.PktRetransTotal)
	sample.DstDropped = delta(cur.Egress.PktDroppedTotal, prev.Egress.PktDroppedTotal)
	sample.DstNAKCount = delta(cur.Egress.PktNAKTotal, prev.Egress.PktNAKTotal)
	sample.DstReconnects = delta(cur.Egress.ReconnectsTotal, prev.Egress.ReconnectsTotal)

	// V4.0.1 Complete application-layer packet & byte conservation accounting
	sample.AppRxOKPkts = delta(cur.App.RxOKPkts, prev.App.RxOKPkts)
	sample.AppRxOKBytes = delta(cur.App.RxOKBytes, prev.App.RxOKBytes)
	sample.AppSentPkts = delta(cur.App.TxOKPkts, prev.App.TxOKPkts)
	sample.AppSentBytes = delta(cur.App.TxOKBytes, prev.App.TxOKBytes)
	sample.AppSendErrs = delta(cur.App.TxFailedPkts, prev.App.TxFailedPkts)
	sample.AppSendErrBytes = delta(cur.App.TxFailedBytes, prev.App.TxFailedBytes)
	sample.AppQueueDrops = delta(cur.App.QueueDropPkts, prev.App.QueueDropPkts)
	sample.AppQueueDropBytes = delta(cur.App.QueueDropBytes, prev.App.QueueDropBytes)
	sample.AppReconnectFlushPkts = delta(cur.App.ReconnectFlushPkts, prev.App.ReconnectFlushPkts)
	sample.AppReconnectFlushBytes = delta(cur.App.ReconnectFlushBytes, prev.App.ReconnectFlushBytes)
	sample.AppShutdownDropPkts = delta(cur.App.ShutdownDropPkts, prev.App.ShutdownDropPkts)
	sample.AppShutdownDropBytes = delta(cur.App.ShutdownDropBytes, prev.App.ShutdownDropBytes)
	sample.AppQueuePendingPkts = int64(cur.App.QueuePendingPkts)
	sample.AppQueuePendingBytes = int64(cur.App.QueuePendingBytes)
	sample.AppInflightPkts = int64(cur.App.InflightPkts)
	sample.AppInflightBytes = int64(cur.App.InflightBytes)
	sample.AppRxErrors = delta(cur.App.RxErrorsTotal, prev.App.RxErrorsTotal)
	sample.AppConnectErrors = delta(cur.App.ConnectErrorsTotal, prev.App.ConnectErrorsTotal)
	sample.AppConservationOK = cur.App.ConservationOK
	sample.AppPktImbalance = cur.App.PktImbalance
	sample.AppByteImbalance = cur.App.ByteImbalance
	sample.QueueDepth = cur.App.QueueDepth
	sample.QueueCap = cur.App.QueueCap
	sample.QueuePeak = cur.App.QueuePeak
	sample.LastSendError = cur.App.LastError
	sample.LastRxError = cur.App.LastRxError
	sample.LastConnectError = cur.App.LastConnectError

	// Real kernel-effective socket buffer verification
	sample.SrcBufReqBytes = cur.SocketBuf.SrcReqBytes
	sample.SrcBufEffBytes = cur.SocketBuf.SrcEffBytes
	sample.DstBufReqBytes = cur.SocketBuf.DstReqBytes
	sample.DstBufEffBytes = cur.SocketBuf.DstEffBytes
	sample.BufCapped = cur.SocketBuf.Capped

	// Inline B-frame-safe PTS video FPS
	if cur.VideoFPS > 0 && cur.Ingest.Connected && cur.Ingest.Mbps >= 0.1 {
		sample.VideoFPS = cur.VideoFPS
	}

	// Independent Bidirectional Native SRT Bonding (ingest_bonding & egress_bonding)
	mapBonding := func(curB, prevB EngineBondingGroup) *model.BondingGroupStatus {
		if !curB.Enabled && len(curB.Members) == 0 {
			return nil
		}
		out := &model.BondingGroupStatus{
			Enabled:     curB.Enabled,
			Direction:   curB.Direction,
			Mode:        curB.Mode,
			GroupID:     int(curB.GroupID),
			GroupState:  curB.GroupState,
			SampledAtMs: curB.SampledAtMs,
			Valid:       curB.Valid,
			NativeGroup: model.GroupNativeStatsStatus{
				Supported:            curB.NativeGroup.Supported,
				UniquePkts:           delta(curB.NativeGroup.UniquePktsTotal, prevB.NativeGroup.UniquePktsTotal),
				UniqueBytes:          delta(curB.NativeGroup.UniqueBytesTotal, prevB.NativeGroup.UniqueBytesTotal),
				UniqueMbps:           curB.NativeGroup.UniqueMbps,
				GroupDropPkts:        deltaOpt(curB.NativeGroup.GroupDropPktsTotal, prevB.NativeGroup.GroupDropPktsTotal),
				GroupDropBytes:       deltaOpt(curB.NativeGroup.GroupDropBytesTotal, prevB.NativeGroup.GroupDropBytesTotal),
				RemoteRcvStatsStatus: curB.NativeGroup.RemoteRcvStatsStatus,
				RemoteRcvDropPkts:    deltaOpt(curB.NativeGroup.RemoteRcvDropPkts, prevB.NativeGroup.RemoteRcvDropPkts),
				RemoteRcvLossPkts:    deltaOpt(curB.NativeGroup.RemoteRcvLossPkts, prevB.NativeGroup.RemoteRcvLossPkts),
			},
			PathTotalMbps:    curB.PathTotalMbps,
			PathTotalPkts:    delta(curB.PathTotalPkts, prevB.PathTotalPkts),
			PathTotalBytes:   delta(curB.PathTotalBytes, prevB.PathTotalBytes),
			PathTotalLost:    delta(curB.PathTotalLost, prevB.PathTotalLost),
			PathTotalRetrans: delta(curB.PathTotalRetrans, prevB.PathTotalRetrans),
			PathTotalDropped: delta(curB.PathTotalDropped, prevB.PathTotalDropped),
		}
		for _, m := range curB.Members {
			var rttVal float64
			rttValid := false
			if m.RTTMs != nil {
				rttVal = *m.RTTMs
				rttValid = true
			}
			var belatedPtr *int64
			if m.PktBelatedTotal != nil {
				bv := int64(*m.PktBelatedTotal)
				belatedPtr = &bv
			}
			out.Members = append(out.Members, model.BondingMemberStatus{
				SocketID:    int(m.SocketID),
				Token:       int(m.MemberToken),
				PeerIP:      m.PeerIP,
				Status:      m.Status,
				Weight:      int(m.Weight),
				JoinedAtMs:  m.JoinedAtMs,
				SampledAtMs: m.SampledAtMs,
				Valid:       m.Valid,
				Mbps:        m.Mbps,
				RTTMs:       rttVal,
				RTTValid:    rttValid,
				PktTotal:    int64(m.PktTotal),
				ByteTotal:   int64(m.ByteTotal),
				Lost:        int64(m.PktLostTotal),
				Retrans:     int64(m.PktRetransTotal),
				Dropped:     int64(m.PktDroppedTotal),
				Belated:     belatedPtr,
			})
		}
		return out
	}

	sample.IngestBonding = mapBonding(cur.IngestBonding, prev.IngestBonding)
	sample.EgressBonding = mapBonding(cur.EgressBonding, prev.EgressBonding)

	// Maintain legacy summary fields for older consumers without hiding either side
	if sample.IngestBonding != nil {
		sample.BondingMode = sample.IngestBonding.Mode
		sample.BondingMembers = sample.IngestBonding.Members
	} else if sample.EgressBonding != nil {
		sample.BondingMode = sample.EgressBonding.Mode
		sample.BondingMembers = sample.EgressBonding.Members
	}

	// MPEG-TS Continuity Counter analysis deltas (unit: 188-byte TS packets)
	mapTS := func(curT, prevT EngineTsCcStats) *model.TSContinuitySample {
		if curT.TSPacketsTotal == 0 && curT.NonTSPayloadsTotal == 0 && curT.SyncErrorsTotal == 0 {
			return nil
		}
		return &model.TSContinuitySample{
			TSPackets:           delta(curT.TSPacketsTotal, prevT.TSPacketsTotal),
			CCErrors:            delta(curT.CCErrorsTotal, prevT.CCErrorsTotal),
			SyncErrors:          delta(curT.SyncErrorsTotal, prevT.SyncErrorsTotal),
			TEIErrors:           delta(curT.TEIErrorsTotal, prevT.TEIErrorsTotal),
			DuplicatePackets:    delta(curT.DuplicatePacketsTotal, prevT.DuplicatePacketsTotal),
			DiscontinuityEvents: delta(curT.DiscontinuityEventsTotal, prevT.DiscontinuityEventsTotal),
			AdaptationOnlyPkts:  delta(curT.AdaptationOnlyPktsTotal, prevT.AdaptationOnlyPktsTotal),
			NullPackets:         delta(curT.NullPacketsTotal, prevT.NullPacketsTotal),
			NonTSPayloads:       delta(curT.NonTSPayloadsTotal, prevT.NonTSPayloadsTotal),
			PartialTSBytes:      delta(curT.PartialTSBytesTotal, prevT.PartialTSBytesTotal),
			ActivePIDs:          curT.ActivePIDs,
			HasTSLock:           curT.HasTSLock,
		}
	}
	sample.IngestTS = mapTS(cur.IngestTS, prev.IngestTS)
	sample.EgressTS = mapTS(cur.EgressTS, prev.EgressTS)

	// Engine-internal latency percentiles (nil percentiles => N/A in UI)
	mapLat := func(m EngineLatencyMetric) model.LatencyMetricSample {
		return model.LatencyMetricSample{
			SamplesTotal:  int64(m.SamplesTotal),
			WindowSamples: m.WindowSamples,
			P50Ms:         m.P50Ms,
			P95Ms:         m.P95Ms,
			P99Ms:         m.P99Ms,
			MaxMs:         m.MaxMs,
		}
	}
	sample.EngineLatency = &model.EngineLatencySample{
		QueueWait:      mapLat(cur.Latency.QueueWait),
		SrtSend:        mapLat(cur.Latency.SrtSend),
		IngestToEgress: mapLat(cur.Latency.IngestToEgress),
		QueuePeak:      cur.Latency.QueuePeak,
	}

	// Single-sample peak initialization (preserved across SQLite downsampling buckets)
	sample.PeakSrcLost = sample.SrcLost
	sample.PeakSrcDropped = sample.SrcDropped
	sample.PeakDstDropped = sample.DstDropped
	var tsCC int64
	if sample.IngestTS != nil {
		tsCC += sample.IngestTS.CCErrors
	}
	if sample.EgressTS != nil {
		tsCC += sample.EgressTS.CCErrors
	}
	sample.PeakTSCCErrors = tsCC
}
