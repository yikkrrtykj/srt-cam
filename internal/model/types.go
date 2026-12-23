package model

// ChannelMode identifies the data-plane mode of a channel leg.
type ChannelMode string

const (
	ModeSRTRelay ChannelMode = "srt-relay"
)

// Direction indicates whether a logical signal flows from remote venue to production hub or vice versa.
type Direction string

const (
	DirectionVenueToHub Direction = "venue_to_hub"
	DirectionHubToVenue Direction = "hub_to_venue"
)

// RedundancyType classifies how primary/backup legs protect a logical signal group.
type RedundancyType string

const (
	RedundancySingle        RedundancyType = "single"
	RedundancyDualHardware  RedundancyType = "dual_hardware"
	RedundancyMakitoBonding RedundancyType = "makito_bonding"
)

// FaultCode is the deterministic single-channel fault isolation classification.
// Distinct fault classes (path member, SRT group/protocol, app-layer, MPEG-TS continuity, stale stats)
// are kept separate and never conflated into a single generic drop alarm.
type FaultCode string

const (
	FaultHealthy               FaultCode = "HEALTHY"
	FaultIdleExpectedOff       FaultCode = "IDLE_EXPECTED_OFF"
	FaultStreamStopped         FaultCode = "STREAM_STOPPED"
	FaultCloudProcessDown      FaultCode = "CLOUD_PROCESS_DOWN"
	FaultCloudProcessRestarted FaultCode = "CLOUD_PROCESS_RESTARTED"
	FaultCloudUDPBufDrop       FaultCode = "CLOUD_UDP_BUF_DROP"
	FaultUpstreamOffline       FaultCode = "UPSTREAM_OFFLINE"
	FaultDownstreamOffline     FaultCode = "DOWNSTREAM_OFFLINE"
	FaultUpstreamDegraded      FaultCode = "UPSTREAM_DEGRADED"
	FaultDownstreamDegraded    FaultCode = "DOWNSTREAM_DEGRADED"
	FaultPathMemberDegraded    FaultCode = "PATH_MEMBER_DEGRADED"
	FaultAppEgressError        FaultCode = "APP_EGRESS_ERROR"
	FaultTSContinuityError     FaultCode = "TS_CONTINUITY_ERROR"
	FaultStatsStale            FaultCode = "STATS_STALE"
	FaultTunnelLOWarning       FaultCode = "TUNNEL_LO_WARNING"
	FaultNoNativeStats         FaultCode = "NO_NATIVE_STATS"
	FaultNodeUnreachable       FaultCode = "NODE_UNREACHABLE"
)

// GroupSeverity classifies the combined health of a logical signal group (primary + backup).
type GroupSeverity string

const (
	SeverityHealthy           GroupSeverity = "HEALTHY"
	SeverityIdle              GroupSeverity = "IDLE"
	SeverityStopped           GroupSeverity = "STOPPED"
	SeverityDegradedProtected GroupSeverity = "DEGRADED_PROTECTED"
	SeverityDegradedSingle    GroupSeverity = "DEGRADED_SINGLE"
	SeverityCriticalOutage    GroupSeverity = "CRITICAL_OUTAGE"
	SeverityTelemetryUnknown  GroupSeverity = "TELEMETRY_UNKNOWN"
)

// BondingMemberStatus describes one physical member link inside a native libsrt SRT_GROUP session.
type BondingMemberStatus struct {
	SocketID    int     `json:"socket_id,omitempty"`
	Token       int     `json:"token"`
	Status      string  `json:"status"` // pending, idle, running, broken
	PeerIP      string  `json:"peer_ip,omitempty"`
	Weight      int     `json:"weight,omitempty"`
	JoinedAtMs  int64   `json:"joined_at_ms,omitempty"`
	SampledAtMs int64   `json:"sampled_at_ms,omitempty"`
	Valid       bool    `json:"valid"`
	Mbps        float64 `json:"mbps"`
	RTTMs       float64 `json:"rtt_ms"`
	RTTValid    bool    `json:"rtt_valid,omitempty"`
	PktTotal    int64   `json:"pkt_total,omitempty"`
	ByteTotal   int64   `json:"byte_total,omitempty"`
	Lost        int64   `json:"lost"`
	Retrans     int64   `json:"retrans,omitempty"`
	Dropped     int64   `json:"dropped"`
	Belated     *int64  `json:"belated,omitempty"` // nil on egress (unsupported)
}

// GroupNativeStatsStatus holds native libsrt SRT_GROUP deduplicated counters from srt_bistats(group_id).
type GroupNativeStatsStatus struct {
	Valid                bool    `json:"valid"`
	SampledAtMs          int64   `json:"sampled_at_ms,omitempty"`
	Supported            bool    `json:"supported"`
	UniquePkts           int64   `json:"unique_pkts"`
	UniqueBytes          int64   `json:"unique_bytes"`
	UniqueMbps           float64 `json:"unique_mbps"`
	GroupDropPkts        *int64  `json:"group_drop_pkts,omitempty"`
	GroupDropBytes       *int64  `json:"group_drop_bytes,omitempty"`
	RemoteRcvStatsStatus string  `json:"remote_rcv_stats_status,omitempty"` // local_receiver | unsupported
	RemoteRcvDropPkts    *int64  `json:"remote_rcv_drop_pkts,omitempty"`
	RemoteRcvLossPkts    *int64  `json:"remote_rcv_loss_pkts,omitempty"`
}

// BondingGroupStatus separates native SRT group stats from physical member link totals for one direction.
type BondingGroupStatus struct {
	Enabled          bool                   `json:"enabled"`
	Direction        string                 `json:"direction"` // ingest | egress
	Mode             string                 `json:"mode,omitempty"`
	GroupID          int                    `json:"group_id,omitempty"`
	GroupState       string                 `json:"group_state,omitempty"` // inactive, connected, degraded, disconnected
	SampledAtMs      int64                  `json:"sampled_at_ms,omitempty"`
	Valid            bool                   `json:"valid"`
	NativeGroup      GroupNativeStatsStatus `json:"native_group"`
	PathTotalMbps    float64                `json:"path_total_mbps"`
	PathTotalPkts    int64                  `json:"path_total_pkts"`
	PathTotalBytes   int64                  `json:"path_total_bytes"`
	PathTotalLost    int64                  `json:"path_total_lost"`
	PathTotalRetrans int64                  `json:"path_total_retrans"`
	PathTotalDropped int64                  `json:"path_total_dropped"`
	Members          []BondingMemberStatus  `json:"members,omitempty"`
}

// TSContinuitySample holds per-interval deltas & lock state of lightweight 188-byte MPEG-TS CC checks.
// NOTE: CC errors indicate detected TS continuity anomalies only, NOT exact UDP/SRT packet or frame drops.
type TSContinuitySample struct {
	TSPackets           int64 `json:"ts_packets"`
	CCErrors            int64 `json:"cc_errors"`
	SyncErrors          int64 `json:"sync_errors"`
	TEIErrors           int64 `json:"tei_errors"`
	DuplicatePackets    int64 `json:"duplicate_packets"`
	DiscontinuityEvents int64 `json:"discontinuity_events"`
	AdaptationOnlyPkts  int64 `json:"adaptation_only_pkts"`
	NullPackets         int64 `json:"null_packets"`
	NonTSPayloads       int64 `json:"non_ts_payloads"`
	PartialTSBytes      int64 `json:"partial_ts_bytes"`
	ActivePIDs          int   `json:"active_pids"`
	HasTSLock           bool  `json:"has_ts_lock"`
}

// LatencyMetricSample summarizes an internal relay processing latency metric (nil percentiles => N/A).
type LatencyMetricSample struct {
	WindowMs        uint64   `json:"window_ms,omitempty"`
	LastSampleAgeMs *uint64  `json:"last_sample_age_ms,omitempty"`
	IntervalMaxMs   *float64 `json:"interval_max_ms,omitempty"`
	LifetimeMaxMs   *float64 `json:"lifetime_max_ms,omitempty"`
	SamplesTotal    int64    `json:"samples_total"`
	WindowSamples   int      `json:"window_samples"`
	P50Ms           *float64 `json:"p50_ms,omitempty"`
	P95Ms           *float64 `json:"p95_ms,omitempty"`
	P99Ms           *float64 `json:"p99_ms,omitempty"`
	MaxMs           *float64 `json:"max_ms,omitempty"`
}

// EngineLatencySample captures internal relay timings only (NOT end-to-end network or glass-to-glass latency).
type EngineLatencySample struct {
	QueueWait      LatencyMetricSample `json:"queue_wait"`
	SrtSend        LatencyMetricSample `json:"srt_send"`
	IngestToEgress LatencyMetricSample `json:"ingest_to_egress"`
	QueuePeak      int                 `json:"queue_peak"`
}

// LegTelemetry describes the freshness and availability of native protocol data.
// Connection state is observed independently of the native statistics call.
type LegTelemetry struct {
	Status      string `json:"status"`
	SampledAtMs int64  `json:"sampled_at_ms,omitempty"`
}

// QueueDropClasses contains the classified portion of the queue-eviction deltas.
type QueueDropClasses struct {
	WaitingPkts    int64 `json:"waiting_pkts"`
	WaitingBytes   int64 `json:"waiting_bytes"`
	ConnectedPkts  int64 `json:"connected_pkts"`
	ConnectedBytes int64 `json:"connected_bytes"`
	UnknownPkts    int64 `json:"unknown_pkts"`
	UnknownBytes   int64 `json:"unknown_bytes"`
}

// RelayIntervalBounds identifies the actual opening and closing observations.
type RelayIntervalBounds struct {
	AnyMismatch bool  `json:"any_mismatch,omitempty"`
	FromMs      int64 `json:"from_ms"`
	ToMs        int64 `json:"to_ms"`
	OpenPkts    int64 `json:"open_pkts"`
	OpenBytes   int64 `json:"open_bytes"`
	ClosePkts   int64 `json:"close_pkts"`
	CloseBytes  int64 `json:"close_bytes"`
}

type ConnectionCounts struct {
	SourceSuccess        int64 `json:"source_success"`
	SourceReconnect      int64 `json:"source_reconnect"`
	DestinationSuccess   int64 `json:"destination_success"`
	DestinationReconnect int64 `json:"destination_reconnect"`
}

// AppIntervalAccounting measures the signed changes in queued and in-flight data
// and the residual of the interval conservation equation.
type AppIntervalAccounting struct {
	PendingDeltaPkts  int64 `json:"pending_delta_pkts"`
	PendingDeltaBytes int64 `json:"pending_delta_bytes"`
	PktImbalance      int64 `json:"pkt_imbalance"`
	ByteImbalance     int64 `json:"byte_imbalance"`
}

// TSIntervalCounters contains event totals for a history interval.
type TSIntervalCounters struct {
	TSPackets           int64 `json:"ts_packets"`
	CCErrors            int64 `json:"cc_errors"`
	SyncErrors          int64 `json:"sync_errors"`
	TEIErrors           int64 `json:"tei_errors"`
	DuplicatePackets    int64 `json:"duplicate_packets"`
	DiscontinuityEvents int64 `json:"discontinuity_events"`
	AdaptationOnlyPkts  int64 `json:"adaptation_only_pkts"`
	NullPackets         int64 `json:"null_packets"`
	NonTSPayloads       int64 `json:"non_ts_payloads"`
	PartialTSBytes      int64 `json:"partial_ts_bytes"`
}

// TimelineLegEvidence holds observed deltas and coverage for one direction.
// Group drops stay independent of the ordinary SRT counters and the latest group snapshot.
type TimelineLegEvidence struct {
	SingleSamples     int `json:"single_samples"`
	ComparableSamples int `json:"comparable_samples"`
	// Only partial v1 single-socket intervals need proof of idle samples.
	// Nil distinguishes older aggregates from an observed count of zero.
	IdleSamples       *int   `json:"idle_samples,omitempty"`
	GroupSamples      int    `json:"group_samples"`
	GroupDropSamples  int    `json:"group_drop_samples"`
	GroupDropPkts     *int64 `json:"group_drop_pkts,omitempty"`
	SingleLost        *int64 `json:"single_lost,omitempty"`
	SingleRetrans     *int64 `json:"single_retrans,omitempty"`
	SingleDropped     *int64 `json:"single_dropped,omitempty"`
	SingleBelated     *int64 `json:"single_belated,omitempty"`
	TSObservedSamples int    `json:"ts_observed_samples"`
}

// TimelineBucket describes an aggregate with state copied from its latest
// observation and fault metadata selected independently by severity.
type TimelineBucket struct {
	IngestEvidence         TimelineLegEvidence `json:"ingest_evidence"`
	EgressEvidence         TimelineLegEvidence `json:"egress_evidence"`
	IngestTS               *TSIntervalCounters `json:"ingest_ts,omitempty"`
	EgressTS               *TSIntervalCounters `json:"egress_ts,omitempty"`
	Samples                int                 `json:"samples"`
	NativeSamples          int                 `json:"native_samples"`
	AppConservationSamples int                 `json:"app_conservation_samples,omitempty"`
	LatestTS               int64               `json:"latest_ts"`
	FaultTS                int64               `json:"fault_ts"`
	InstanceChanged        bool                `json:"instance_changed,omitempty"`
}

// ObservationSpan bounds actual samples carrying the same diagnosis. It does not imply continuous failure between samples.
type ObservationSpan struct {
	FirstTS int64 `json:"first_ts"`
	LastTS  int64 `json:"last_ts"`
}

type DiagnosticObservations map[string]ObservationSpan

// ChannelSample is a single point-in-time telemetry snapshot for one physical channel leg.
// It powers Layer 1 (upstream), Layer 2 (process/host), Layer 3 (downstream), and Layer 4 (diagnosis).
type ChannelSample struct {
	DiagnosticObservations  DiagnosticObservations `json:"diagnostic_observations,omitempty"`
	AppIntervalAccounting   *AppIntervalAccounting `json:"app_interval_accounting,omitempty"`
	QueueDropClasses        *QueueDropClasses      `json:"queue_drop_classes,omitempty"`
	RelayIntervalBounds     *RelayIntervalBounds   `json:"relay_interval_bounds,omitempty"`
	ConnectionChanges       *ConnectionCounts      `json:"connection_changes,omitempty"`
	ConnectionTotals        *ConnectionCounts      `json:"connection_totals,omitempty"`
	ProtocolCountersVersion int                    `json:"protocol_counters_version,omitempty"`
	SrcProtocolPackets      int64                  `json:"src_protocol_packets,omitempty"`
	DstProtocolPackets      int64                  `json:"dst_protocol_packets,omitempty"`
	TimelineBucket          *TimelineBucket        `json:"timeline_bucket,omitempty"`
	Timestamp               int64                  `json:"ts"`
	NodeID                  string                 `json:"node_id"`
	ChannelID               string                 `json:"channel_id"` // e.g., "srt-cam1"
	Mode                    ChannelMode            `json:"mode"`

	// Layer 2: container / process health & data freshness timestamps
	ProcessState  string        `json:"process_state"` // running, exited, restarting, not_found
	RestartCount  int           `json:"restart_count"`
	UptimeSec     int64         `json:"uptime_sec"`
	EngineVersion string        `json:"engine_version,omitempty"`
	InstanceID    string        `json:"instance_id,omitempty"`
	SampledAtMs   int64         `json:"sampled_at_ms,omitempty"`
	FetchedAtMs   int64         `json:"fetched_at_ms,omitempty"`
	StoredAtMs    int64         `json:"stored_at_ms,omitempty"`
	StatsAgeMs    int64         `json:"stats_age_ms,omitempty"`
	StatsStale    bool          `json:"stats_stale,omitempty"`
	StatsStatus   string        `json:"stats_status,omitempty"` // ok, stale, unavailable, unsupported, invalid
	IngestStats   *LegTelemetry `json:"ingest_stats,omitempty"`
	EgressStats   *LegTelemetry `json:"egress_stats,omitempty"`

	// Layer 1: upstream (Sender -> Cloud)
	SrcConnected      bool    `json:"src_connected"`
	SrcMbps           float64 `json:"src_mbps"` // logical media Mb/s (deduplicated under Bonding)
	IngestLogicalMbps float64 `json:"ingest_logical_mbps,omitempty"`
	IngestPathMbps    float64 `json:"ingest_path_mbps,omitempty"` // physical aggregate Mb/s
	SrcRTTMs          float64 `json:"src_rtt_ms"`
	SrcPackets        int64   `json:"src_packets,omitempty"`
	SrcLost           int64   `json:"src_lost"`
	SrcRetrans        int64   `json:"src_retrans"`
	SrcDropped        int64   `json:"src_dropped"` // group-level unrecovered drop under Bonding
	SrcBelated        int64   `json:"src_belated,omitempty"`
	SrcBytes          int64   `json:"src_bytes,omitempty"`
	SrcBufMs          float64 `json:"src_buf_ms,omitempty"`
	SrcTSBPDMs        float64 `json:"src_tsbpd_ms"`
	SrcLinkBWMbps     float64 `json:"src_link_bw_mbps,omitempty"`
	SrcMaxBWMbps      float64 `json:"src_max_bw_mbps,omitempty"`
	SrcReconnects     int64   `json:"src_reconnects,omitempty"`
	SrcPeerIP         string  `json:"src_peer_ip"`

	// Layer 3: downstream (Cloud -> Receiver)
	DstConnected          bool    `json:"dst_connected"`
	DstMbps               float64 `json:"dst_mbps"` // logical media Mb/s
	EgressLogicalMbps     float64 `json:"egress_logical_mbps,omitempty"`
	EgressPathMbps        float64 `json:"egress_path_mbps,omitempty"`
	EgressRemoteRcvStatus string  `json:"egress_remote_rcv_status,omitempty"` // unsupported on sender
	DstRTTMs              float64 `json:"dst_rtt_ms"`
	DstPackets            int64   `json:"dst_packets,omitempty"`
	DstLost               int64   `json:"dst_lost"`
	DstRetrans            int64   `json:"dst_retrans"`
	DstDropped            int64   `json:"dst_dropped"`
	DstNAKCount           int64   `json:"dst_nak_count"`
	DstBytes              int64   `json:"dst_bytes,omitempty"`
	DstBufMs              float64 `json:"dst_buf_ms,omitempty"`
	DstTSBPDMs            float64 `json:"dst_tsbpd_ms,omitempty"`
	DstLinkBWMbps         float64 `json:"dst_link_bw_mbps,omitempty"`
	DstMaxBWMbps          float64 `json:"dst_max_bw_mbps,omitempty"`
	DstReconnects         int64   `json:"dst_reconnects,omitempty"`
	DstPeerIP             string  `json:"dst_peer_ip"`

	// V4.0.1 Application-layer strict packet & byte conservation accounting
	AppRxOKPkts            int64  `json:"app_rx_ok_pkts,omitempty"`
	AppRxOKBytes           int64  `json:"app_rx_ok_bytes,omitempty"`
	AppSentPkts            int64  `json:"app_sent_pkts,omitempty"`
	AppSentBytes           int64  `json:"app_sent_bytes,omitempty"`
	AppSendErrs            int64  `json:"app_send_errs,omitempty"`
	AppSendErrBytes        int64  `json:"app_send_err_bytes,omitempty"`
	AppQueueDrops          int64  `json:"app_queue_drops,omitempty"`
	AppQueueDropBytes      int64  `json:"app_queue_drop_bytes,omitempty"`
	AppReconnectFlushPkts  int64  `json:"app_reconnect_flush_pkts,omitempty"`
	AppReconnectFlushBytes int64  `json:"app_reconnect_flush_bytes,omitempty"`
	AppShutdownDropPkts    int64  `json:"app_shutdown_drop_pkts,omitempty"`
	AppShutdownDropBytes   int64  `json:"app_shutdown_drop_bytes,omitempty"`
	AppQueuePendingPkts    int64  `json:"app_queue_pending_pkts,omitempty"`
	AppQueuePendingBytes   int64  `json:"app_queue_pending_bytes,omitempty"`
	AppInflightPkts        int64  `json:"app_inflight_pkts,omitempty"`
	AppInflightBytes       int64  `json:"app_inflight_bytes,omitempty"`
	AppRxErrors            int64  `json:"app_rx_errors,omitempty"`
	AppConnectErrors       int64  `json:"app_connect_errors,omitempty"`
	AppConservationKnown   bool   `json:"app_conservation_known,omitempty"`
	AppConservationOK      bool   `json:"app_conservation_ok,omitempty"`
	AppPktImbalance        int64  `json:"app_pkt_imbalance,omitempty"`
	AppByteImbalance       int64  `json:"app_byte_imbalance,omitempty"`
	QueueDepth             int    `json:"queue_depth,omitempty"`
	QueueCap               int    `json:"queue_cap,omitempty"`
	QueuePeak              int    `json:"queue_peak,omitempty"`
	LastSendError          string `json:"last_send_error,omitempty"`
	LastRxError            string `json:"last_rx_error,omitempty"`
	LastConnectError       string `json:"last_connect_error,omitempty"`
	SrcBufReqBytes         int64  `json:"src_buf_req_bytes,omitempty"`
	SrcBufEffBytes         int64  `json:"src_buf_eff_bytes,omitempty"`
	DstBufReqBytes         int64  `json:"dst_buf_req_bytes,omitempty"`
	DstBufEffBytes         int64  `json:"dst_buf_eff_bytes,omitempty"`
	BufCapped              bool   `json:"buf_capped,omitempty"`

	// V4.0.1 Independent Bidirectional Native SRT Bonding (ingest_bonding & egress_bonding)
	IngestBonding  *BondingGroupStatus   `json:"ingest_bonding,omitempty"`
	EgressBonding  *BondingGroupStatus   `json:"egress_bonding,omitempty"`
	BondingMode    string                `json:"bonding_mode,omitempty"` // legacy summary alias
	BondingMembers []BondingMemberStatus `json:"bonding_members,omitempty"`

	// V4.0.1 Lightweight MPEG-TS CC Integrity & Engine-Internal Latency
	IngestTS      *TSContinuitySample  `json:"ingest_ts,omitempty"`
	EgressTS      *TSContinuitySample  `json:"egress_ts,omitempty"`
	EngineLatency *EngineLatencySample `json:"engine_latency,omitempty"`

	// History downsampling peak preservation (prevents bucket averaging from masking short loss spikes)
	PeakSrcLost    int64 `json:"peak_src_lost,omitempty"`
	PeakSrcDropped int64 `json:"peak_src_dropped,omitempty"`
	PeakDstDropped int64 `json:"peak_dst_dropped,omitempty"`
	PeakTSCCErrors int64 `json:"peak_ts_cc_errors,omitempty"`

	// Path metadata & telemetry quality
	PathMedium       string  `json:"path_medium"`      // WAN, LO, WAN+LO, -
	HasNativeStats   bool    `json:"has_native_stats"` // true if native libsrt API stats observed
	Encrypted        bool    `json:"encrypted"`
	VideoFPS         float64 `json:"video_fps,omitempty"`          // measured from live MPEG-TS PTS
	VideoResolution  string  `json:"video_resolution,omitempty"`   // e.g. "1920x1080"
	VideoCodec       string  `json:"video_codec,omitempty"`        // e.g. "H.264", "HEVC"
	AudioCodec       string  `json:"audio_codec,omitempty"`        // e.g. "AAC", "MP2", "AC-3"
	AudioSampleRate  int     `json:"audio_sample_rate,omitempty"`  // Hz, e.g. 48000
	AudioBitrateKbps int     `json:"audio_bitrate_kbps,omitempty"` // kb/s, e.g. 192
	AudioChannels    string  `json:"audio_channels,omitempty"`     // e.g. "stereo", "mono", "5.1"
	AudioTracks      int     `json:"audio_tracks,omitempty"`       // count of detected audio tracks
	AudioDetail      string  `json:"audio_detail,omitempty"`       // formatted per-track breakdown

	// Layer 4: single-channel automatic fault isolation
	FaultCode    FaultCode `json:"fault_code"`
	FaultLayer   string    `json:"fault_layer"`   // none, upstream, cloud, downstream, tunnel, path, app, media
	FaultSummary string    `json:"fault_summary"` // human-readable Chinese attribution text
}

// SyncLegacyBonding populates legacy BondingMode/BondingMembers summary fields from
// IngestBonding (preferred) or EgressBonding without overwriting either side's detail struct.
func (c *ChannelSample) SyncLegacyBonding() {
	if c.IngestBonding != nil {
		c.BondingMode = c.IngestBonding.Mode
		c.BondingMembers = c.IngestBonding.Members
	} else if c.EgressBonding != nil {
		c.BondingMode = c.EgressBonding.Mode
		c.BondingMembers = c.EgressBonding.Members
	}
}

// HostSample captures Layer 2 VPS host health including Linux kernel UDP socket buffer drops.
type HostSample struct {
	Timestamp       int64   `json:"ts"`
	NodeID          string  `json:"node_id"`
	CPUPercent      float64 `json:"cpu_percent"`
	MemPercent      float64 `json:"mem_percent"`
	NetRxMbps       float64 `json:"net_rx_mbps"`
	NetTxMbps       float64 `json:"net_tx_mbps"`
	UDPRcvbufErrors int64   `json:"udp_rcvbuf_errors"` // delta since previous sample
	UDPInErrors     int64   `json:"udp_in_errors"`     // delta since previous sample
	UDPSndbufErrors int64   `json:"udp_sndbuf_errors"` // delta since previous sample
	Load1           float64 `json:"load1"`
}

// FaultEvent records a persistent incident or recovery window for timeline overlays & evidence export.
type FaultEvent struct {
	ID            int64         `json:"id"`
	StartTS       int64         `json:"start_ts"`
	EndTS         int64         `json:"end_ts"` // 0 if ongoing
	NodeID        string        `json:"node_id"`
	SignalGroupID string        `json:"signal_group_id"`
	SignalName    string        `json:"signal_name"`
	ChannelID     string        `json:"channel_id"`
	Role          string        `json:"role"` // primary, backup, single
	Severity      GroupSeverity `json:"severity"`
	FaultCode     FaultCode     `json:"fault_code"`
	FaultLayer    string        `json:"fault_layer"`
	Summary       string        `json:"summary"`
	ProtectedBy   string        `json:"protected_by,omitempty"`
}

// AuditEntry logs operator actions such as safe single-channel restarts or config updates.
type AuditEntry struct {
	ID        int64  `json:"id"`
	Timestamp int64  `json:"ts"`
	Username  string `json:"username"`
	NodeID    string `json:"node_id"`
	Action    string `json:"action"`
	Target    string `json:"target"`
	Detail    string `json:"detail"`
}

// NodeLiveStatus is the payload exchanged between peer VPS nodes and served to the web dashboard.
type NodeLiveStatus struct {
	NodeID      string                   `json:"node_id"`
	DisplayName string                   `json:"display_name"`
	Region      string                   `json:"region"`
	PublicIP    string                   `json:"public_ip"`
	Online      bool                     `json:"online"`
	Error       string                   `json:"error,omitempty"`
	UpdatedAt   int64                    `json:"updated_at"`
	ClockSkewMs *int64                   `json:"clock_skew_ms,omitempty"`
	Host        HostSample               `json:"host"`
	Channels    map[string]ChannelSample `json:"channels"`
}

// LegLiveView combines static event-sheet metadata with live telemetry for one physical leg.
type LegLiveView struct {
	Role        string        `json:"role"` // primary, backup, single
	NodeID      string        `json:"node_id"`
	NodeName    string        `json:"node_name"`
	ChannelID   string        `json:"channel_id"`
	Mode        ChannelMode   `json:"mode"`
	Carrier     string        `json:"carrier"`
	SrcDevice   string        `json:"src_device"`
	DstDevice   string        `json:"dst_device"`
	InPort      int           `json:"in_port"`
	OutPort     int           `json:"out_port"`
	TargetAddr  string        `json:"target_addr,omitempty"`
	NodeOnline  bool          `json:"node_online"` // Control-plane API reachability.
	ClockSkewMs *int64        `json:"clock_skew_ms,omitempty"`
	Sample      ChannelSample `json:"sample"`
	Host        HostSample    `json:"host"`
}

// SignalGroupLiveView is the top-level card shown in the bidirectional overview & timeline header.
type SignalGroupLiveView struct {
	PeerRevision     uint64         `json:"peer_revision,omitempty"`
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	Direction        Direction      `json:"direction"`
	DirectionLabel   string         `json:"direction_label"`
	RedundancyType   RedundancyType `json:"redundancy_type"`
	Enabled          bool           `json:"enabled"`
	ExpectedActive   bool           `json:"expected_active"`
	Notes            string         `json:"notes,omitempty"`
	Severity         GroupSeverity  `json:"severity"`
	Summary          string         `json:"summary"`
	ProtectedBy      string         `json:"protected_by,omitempty"` // Healthy relay observed during a degraded state.
	ProductionSwitch string         `json:"production_switch"`
	MediaContinuity  string         `json:"media_continuity"`
	Legs             []LegLiveView  `json:"legs"`
	StatsResetTS     int64          `json:"stats_reset_ts,omitempty"`
}
