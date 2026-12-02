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

// EngineStats matches the JSON payload returned by native Rust srt-engine `GET /v1/stats`.
// All counters are process-level monotonic cumulative totals so polling never misses deltas.
type EngineStats struct {
	EngineVersion  string          `json:"engine_version"`
	SRTVersion     string          `json:"srt_version"`
	ChannelID      string          `json:"channel_id"`
	TSUnix         int64           `json:"ts_unix"`
	UptimeSec      int64           `json:"uptime_sec"`
	SampleSeq      uint64          `json:"sample_seq"`
	VideoFPS       float64         `json:"video_fps"`
	PreviewViewers int             `json:"preview_viewers"`
	Ingest         EngineLegStats  `json:"ingest"`
	Egress         EngineLegStats  `json:"egress"`
	App            EngineAppStats  `json:"app"`
	SocketBuf      EngineSocketBuf `json:"socket_buf"`
}

type EngineLegStats struct {
	Connected       bool                  `json:"connected"`
	PeerIP          string                `json:"peer_ip"`
	Encrypted       bool                  `json:"encrypted"`
	IsBonding       bool                  `json:"is_bonding"`
	BondingMode     string                `json:"bonding_mode"`
	ReconnectsTotal uint64                `json:"reconnects_total"`
	Mbps            float64               `json:"mbps"`
	RTTMs           float64               `json:"rtt_ms"`
	BufMs           float64               `json:"buf_ms"`
	TSBPDMs         float64               `json:"tsbpd_ms"`
	LinkBWMbps      float64               `json:"link_bw_mbps"`
	MaxBWMbps       float64               `json:"max_bw_mbps"`
	PktTotal        uint64                `json:"pkt_total"`
	PktUniqueTotal  uint64                `json:"pkt_unique_total"`
	ByteTotal       uint64                `json:"byte_total"`
	ByteUniqueTotal uint64                `json:"byte_unique_total"`
	PktLostTotal    uint64                `json:"pkt_lost_total"`
	PktRetransTotal uint64                `json:"pkt_retrans_total"`
	PktDroppedTotal uint64                `json:"pkt_dropped_total"`
	PktBelatedTotal uint64                `json:"pkt_belated_total"`
	PktNAKTotal     uint64                `json:"pkt_nak_total"`
	BondingMembers  []EngineBondingMember `json:"bonding_members,omitempty"`
}

type EngineBondingMember struct {
	SocketID        int32   `json:"socket_id"`
	PeerIP          string  `json:"peer_ip"`
	Status          string  `json:"status"`
	Weight          uint16  `json:"weight"`
	RTTMs           float64 `json:"rtt_ms"`
	Mbps            float64 `json:"mbps"`
	PktLostTotal    uint64  `json:"pkt_lost_total"`
	PktDroppedTotal uint64  `json:"pkt_dropped_total"`
}

type EngineAppStats struct {
	SentOKPkts    uint64 `json:"sent_ok_pkts"`
	SentOKBytes   uint64 `json:"sent_ok_bytes"`
	SendErrPkts   uint64 `json:"send_err_pkts"`
	QueueDropPkts uint64 `json:"queue_drop_pkts"`
	QueueDepth    int    `json:"queue_depth"`
	QueueCap      int    `json:"queue_cap"`
	LastError     string `json:"last_error"`
}

type EngineSocketBuf struct {
	SrcReqBytes int64 `json:"src_req_bytes"`
	SrcEffBytes int64 `json:"src_eff_bytes"`
	DstReqBytes int64 `json:"dst_req_bytes"`
	DstEffBytes int64 `json:"dst_eff_bytes"`
	Capped      bool  `json:"capped"`
}

// FetchEngineStats performs a direct loopback GET /v1/stats against a running srt-engine container.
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&out); err != nil {
		return EngineStats{}, fmt.Errorf("decode srt-engine stats: %w", err)
	}
	return out, nil
}

// EngineDeltaTracker turns monotonic cumulative srt-engine totals into exact per-sample interval
// deltas while cleanly handling container restarts (when sample_seq or counters reset).
type EngineDeltaTracker struct {
	prev map[string]EngineStats
}

func NewEngineDeltaTracker() *EngineDeltaTracker {
	return &EngineDeltaTracker{
		prev: make(map[string]EngineStats),
	}
}

func (t *EngineDeltaTracker) Reset(channelID string) {
	delete(t.prev, channelID)
}

func (t *EngineDeltaTracker) Apply(channelID string, cur EngineStats, sample *model.ChannelSample) {
	prev, hasPrev := t.prev[channelID]
	restarted := !hasPrev || cur.SampleSeq <= prev.SampleSeq || cur.UptimeSec < prev.UptimeSec
	t.prev[channelID] = cur

	delta := func(curVal, prevVal uint64) int64 {
		if restarted {
			if !hasPrev {
				// First poll after control-plane boot: don't dump lifetime cumulative counters
				// as a single 2s spike into interval charts.
				return 0
			}
			return int64(curVal)
		}
		if curVal < prevVal {
			return int64(curVal)
		}
		return int64(curVal - prevVal)
	}

	sample.HasNativeStats = true
	sample.EngineVersion = cur.EngineVersion
	if cur.UptimeSec > 0 && sample.UptimeSec == 0 {
		sample.UptimeSec = cur.UptimeSec
	}
	sample.Encrypted = cur.Ingest.Encrypted || cur.Egress.Encrypted

	// Ingest metrics (independent)
	sample.SrcConnected = cur.Ingest.Connected
	sample.SrcPeerIP = cur.Ingest.PeerIP
	sample.SrcMbps = cur.Ingest.Mbps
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

	// Egress metrics (strictly independent — never copied from ingest)
	sample.DstConnected = cur.Egress.Connected
	sample.DstPeerIP = cur.Egress.PeerIP
	sample.DstMbps = cur.Egress.Mbps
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

	// Application-layer egress send & ring queue counters
	sample.AppSentPkts = delta(cur.App.SentOKPkts, prev.App.SentOKPkts)
	sample.AppSentBytes = delta(cur.App.SentOKBytes, prev.App.SentOKBytes)
	sample.AppSendErrs = delta(cur.App.SendErrPkts, prev.App.SendErrPkts)
	sample.AppQueueDrops = delta(cur.App.QueueDropPkts, prev.App.QueueDropPkts)
	sample.QueueDepth = cur.App.QueueDepth
	sample.QueueCap = cur.App.QueueCap
	sample.LastSendError = cur.App.LastError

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

	// Native SRT Bonding (prefer ingest bonding members if present, otherwise egress)
	var srcMembers []EngineBondingMember
	if cur.Ingest.IsBonding || len(cur.Ingest.BondingMembers) > 0 {
		sample.BondingMode = cur.Ingest.BondingMode
		srcMembers = cur.Ingest.BondingMembers
	} else if cur.Egress.IsBonding || len(cur.Egress.BondingMembers) > 0 {
		sample.BondingMode = cur.Egress.BondingMode
		srcMembers = cur.Egress.BondingMembers
	}
	if len(srcMembers) > 0 {
		members := make([]model.BondingMemberStatus, 0, len(srcMembers))
		for _, m := range srcMembers {
			members = append(members, model.BondingMemberStatus{
				Token:   int(m.SocketID),
				PeerIP:  m.PeerIP,
				Status:  m.Status,
				Weight:  int(m.Weight),
				RTTMs:   m.RTTMs,
				Mbps:    m.Mbps,
				Lost:    int64(m.PktLostTotal),
				Dropped: int64(m.PktDroppedTotal),
			})
		}
		sample.BondingMembers = members
	}
}
