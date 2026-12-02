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
type FaultCode string

const (
	FaultHealthy            FaultCode = "HEALTHY"
	FaultIdleExpectedOff    FaultCode = "IDLE_EXPECTED_OFF"
	FaultStreamStopped      FaultCode = "STREAM_STOPPED"
	FaultCloudProcessDown   FaultCode = "CLOUD_PROCESS_DOWN"
	FaultCloudUDPBufDrop    FaultCode = "CLOUD_UDP_BUF_DROP"
	FaultUpstreamOffline    FaultCode = "UPSTREAM_OFFLINE"
	FaultDownstreamOffline  FaultCode = "DOWNSTREAM_OFFLINE"
	FaultUpstreamDegraded   FaultCode = "UPSTREAM_DEGRADED"
	FaultDownstreamDegraded FaultCode = "DOWNSTREAM_DEGRADED"
	FaultTunnelLOWarning    FaultCode = "TUNNEL_LO_WARNING"
	FaultNoNativeStats      FaultCode = "NO_NATIVE_STATS"
	FaultNodeUnreachable    FaultCode = "NODE_UNREACHABLE"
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
)

// BondingMemberStatus describes one member link inside a native libsrt SRT_GROUP bonded session.
type BondingMemberStatus struct {
	Token     int     `json:"token"`
	Status    string  `json:"status"` // pending, idle, running, broken
	PeerIP    string  `json:"peer_ip,omitempty"`
	Weight    int     `json:"weight,omitempty"`
	Mbps      float64 `json:"mbps"`
	RTTMs     float64 `json:"rtt_ms"`
	Lost      int64   `json:"lost"`
	Dropped   int64   `json:"dropped"`
}

// ChannelSample is a single point-in-time telemetry snapshot for one physical channel leg.
// It powers Layer 1 (upstream), Layer 2 (process/host), Layer 3 (downstream), and Layer 4 (diagnosis).
type ChannelSample struct {
	Timestamp int64       `json:"ts"`
	NodeID    string      `json:"node_id"`
	ChannelID string      `json:"channel_id"` // e.g., "srt-cam1"
	Mode      ChannelMode `json:"mode"`

	// Layer 2: container / process health
	ProcessState  string `json:"process_state"` // running, exited, restarting, not_found
	RestartCount  int    `json:"restart_count"`
	UptimeSec     int64  `json:"uptime_sec"`
	EngineVersion string `json:"engine_version,omitempty"`

	// Layer 1: upstream (Sender -> Cloud)
	SrcConnected  bool    `json:"src_connected"`
	SrcMbps       float64 `json:"src_mbps"`
	SrcRTTMs      float64 `json:"src_rtt_ms"`
	SrcPackets    int64   `json:"src_packets,omitempty"`
	SrcLost       int64   `json:"src_lost"`
	SrcRetrans    int64   `json:"src_retrans"`
	SrcDropped    int64   `json:"src_dropped"`
	SrcBelated    int64   `json:"src_belated,omitempty"`
	SrcBytes      int64   `json:"src_bytes,omitempty"`
	SrcBufMs      float64 `json:"src_buf_ms,omitempty"`
	SrcTSBPDMs    float64 `json:"src_tsbpd_ms"`
	SrcLinkBWMbps float64 `json:"src_link_bw_mbps,omitempty"`
	SrcMaxBWMbps  float64 `json:"src_max_bw_mbps,omitempty"`
	SrcReconnects int64   `json:"src_reconnects,omitempty"`
	SrcPeerIP     string  `json:"src_peer_ip"`

	// Layer 3: downstream (Cloud -> Receiver)
	DstConnected  bool    `json:"dst_connected"`
	DstMbps       float64 `json:"dst_mbps"`
	DstRTTMs      float64 `json:"dst_rtt_ms"`
	DstPackets    int64   `json:"dst_packets,omitempty"`
	DstLost       int64   `json:"dst_lost"`
	DstRetrans    int64   `json:"dst_retrans"`
	DstDropped    int64   `json:"dst_dropped"`
	DstNAKCount   int64   `json:"dst_nak_count"`
	DstBytes      int64   `json:"dst_bytes,omitempty"`
	DstBufMs      float64 `json:"dst_buf_ms,omitempty"`
	DstLinkBWMbps float64 `json:"dst_link_bw_mbps,omitempty"`
	DstMaxBWMbps  float64 `json:"dst_max_bw_mbps,omitempty"`
	DstReconnects int64   `json:"dst_reconnects,omitempty"`
	DstPeerIP     string  `json:"dst_peer_ip"`

	// V4 Native Engine: independent application-layer egress counters & socket buffer verification
	AppSentPkts    int64  `json:"app_sent_pkts,omitempty"`
	AppSentBytes   int64  `json:"app_sent_bytes,omitempty"`
	AppSendErrs    int64  `json:"app_send_errs,omitempty"`
	AppQueueDrops  int64  `json:"app_queue_drops,omitempty"`
	QueueDepth     int    `json:"queue_depth,omitempty"`
	QueueCap       int    `json:"queue_cap,omitempty"`
	LastSendError  string `json:"last_send_error,omitempty"`
	SrcBufReqBytes int64  `json:"src_buf_req_bytes,omitempty"`
	SrcBufEffBytes int64  `json:"src_buf_eff_bytes,omitempty"`
	DstBufReqBytes int64  `json:"dst_buf_req_bytes,omitempty"`
	DstBufEffBytes int64  `json:"dst_buf_eff_bytes,omitempty"`
	BufCapped      bool   `json:"buf_capped,omitempty"`

	// V4 Native SRT Bonding (libsrt SRT_GROUP) telemetry
	BondingMode    string                `json:"bonding_mode,omitempty"` // none, broadcast, backup
	BondingMembers []BondingMemberStatus `json:"bonding_members,omitempty"`

	// Path metadata & telemetry quality
	PathMedium       string  `json:"path_medium"`                  // WAN, LO, WAN+LO, -
	HasNativeStats   bool    `json:"has_native_stats"`             // true if native libsrt API stats observed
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
	FaultLayer   string    `json:"fault_layer"`   // none, upstream, cloud, downstream, tunnel
	FaultSummary string    `json:"fault_summary"` // human-readable Chinese attribution text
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
	NodeOnline  bool          `json:"node_online"`
	Sample      ChannelSample `json:"sample"`
	Host        HostSample    `json:"host"`
}

// SignalGroupLiveView is the top-level card shown in the bidirectional overview & timeline header.
type SignalGroupLiveView struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Direction       Direction      `json:"direction"`
	DirectionLabel  string         `json:"direction_label"`
	RedundancyType  RedundancyType `json:"redundancy_type"`
	Enabled         bool           `json:"enabled"`
	ExpectedActive  bool           `json:"expected_active"`
	Notes           string         `json:"notes,omitempty"`
	Severity        GroupSeverity  `json:"severity"`
	Summary         string         `json:"summary"`
	ProtectedBy     string         `json:"protected_by,omitempty"`
	Legs            []LegLiveView  `json:"legs"`
}
