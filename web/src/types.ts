export type ChannelMode = "srt-relay";
export type Direction = "venue_to_hub" | "hub_to_venue";
export type RedundancyType = "single" | "dual_hardware" | "makito_bonding";
export type GroupSeverity =
  | "HEALTHY"
  | "IDLE"
  | "STOPPED"
  | "DEGRADED_PROTECTED"
  | "DEGRADED_SINGLE"
  | "CRITICAL_OUTAGE"
  | "TELEMETRY_UNKNOWN";

export interface BondingMemberStatus {
  socket_id?: number;
  token: number;
  status: string;
  peer_ip?: string;
  weight?: number;
  joined_at_ms?: number;
  sampled_at_ms?: number;
  valid?: boolean;
  mbps: number;
  rtt_ms: number;
  rtt_valid?: boolean;
  pkt_total?: number;
  byte_total?: number;
  lost: number;
  retrans?: number;
  dropped: number;
  belated?: number | null;
}

export interface GroupNativeStatsStatus {
  valid?: boolean;
  sampled_at_ms?: number;
  supported: boolean;
  unique_pkts: number;
  unique_bytes: number;
  unique_mbps: number;
  group_drop_pkts?: number | null;
  group_drop_bytes?: number | null;
  remote_rcv_stats_status?: string;
  remote_rcv_drop_pkts?: number | null;
  remote_rcv_loss_pkts?: number | null;
}

export interface BondingGroupStatus {
  enabled: boolean;
  direction: "ingest" | "egress" | string;
  mode?: string;
  group_id?: number;
  group_state?: string;
  sampled_at_ms?: number;
  valid: boolean;
  native_group: GroupNativeStatsStatus;
  path_total_mbps: number;
  path_total_pkts: number;
  path_total_bytes: number;
  path_total_lost: number;
  path_total_retrans: number;
  path_total_dropped: number;
  members?: BondingMemberStatus[];
}

export interface TSContinuitySample {
  ts_packets: number;
  cc_errors: number;
  sync_errors: number;
  tei_errors: number;
  duplicate_packets: number;
  discontinuity_events: number;
  adaptation_only_pkts: number;
  null_packets: number;
  non_ts_payloads: number;
  partial_ts_bytes: number;
  active_pids: number;
  has_ts_lock: boolean;
}

export interface LatencyMetricSample {
  window_ms?: number;
  last_sample_age_ms?: number;
  interval_max_ms?: number | null;
  lifetime_max_ms?: number | null;
  samples_total: number;
  window_samples: number;
  p50_ms?: number | null;
  p95_ms?: number | null;
  p99_ms?: number | null;
  max_ms?: number | null;
}

export interface EngineLatencySample {
  queue_wait: LatencyMetricSample;
  srt_send: LatencyMetricSample;
  ingest_to_egress: LatencyMetricSample;
  queue_peak: number;
}

export interface QueueDropClasses {
  waiting_pkts: number;
  waiting_bytes: number;
  connected_pkts: number;
  connected_bytes: number;
  unknown_pkts: number;
  unknown_bytes: number;
}

export interface RelayIntervalBounds {
  any_mismatch?: boolean;
  from_ms: number;
  to_ms: number;
  open_pkts: number;
  open_bytes: number;
  close_pkts: number;
  close_bytes: number;
}

export interface ConnectionCounts {
  source_success: number;
  source_reconnect: number;
  destination_success: number;
  destination_reconnect: number;
}

export interface TimelineLegEvidence {
  single_samples: number;
  comparable_samples: number;
  idle_samples?: number;
  group_samples: number;
  group_drop_samples: number;
  group_drop_pkts?: number | null;
  single_lost?: number | null;
  single_retrans?: number | null;
  single_dropped?: number | null;
  single_belated?: number | null;
  ts_observed_samples: number;
}

export interface ObservationSpan { first_ts: number; last_ts: number; }

export interface ChannelSample {
  diagnostic_observations?: Record<string, ObservationSpan>;
  queue_drop_classes?: QueueDropClasses;
  relay_interval_bounds?: RelayIntervalBounds;
  connection_changes?: ConnectionCounts;
  connection_totals?: ConnectionCounts;
  ts: number;
  node_id: string;
  channel_id: string;
  mode: ChannelMode;
  process_state: string;
  restart_count: number;
  uptime_sec: number;
  engine_version?: string;
  instance_id?: string;
  sampled_at_ms?: number;
  fetched_at_ms?: number;
  stored_at_ms?: number;
  stats_age_ms?: number;
  stats_stale?: boolean;
  stats_status?: string;
  ingest_stats?: { status: string; sampled_at_ms?: number };
  egress_stats?: { status: string; sampled_at_ms?: number };
  protocol_counters_version?: number;
  src_protocol_packets?: number;
  dst_protocol_packets?: number;
  timeline_bucket?: {
    samples: number;
    native_samples: number;
    app_conservation_samples?: number;
    ingest_evidence?: TimelineLegEvidence;
    egress_evidence?: TimelineLegEvidence;
    latest_ts: number;
    fault_ts: number;
    instance_changed?: boolean;
    ingest_ts?: Omit<TSContinuitySample, "active_pids" | "has_ts_lock">;
    egress_ts?: Omit<TSContinuitySample, "active_pids" | "has_ts_lock">;
  };
  app_interval_accounting?: {
    pending_delta_pkts: number;
    pending_delta_bytes: number;
    pkt_imbalance: number;
    byte_imbalance: number;
  };
  src_connected: boolean;
  src_mbps: number;
  ingest_logical_mbps?: number;
  ingest_path_mbps?: number;
  src_rtt_ms: number;
  src_packets?: number;
  src_lost: number;
  src_retrans: number;
  src_dropped: number;
  src_belated?: number;
  src_bytes?: number;
  src_buf_ms?: number;
  src_tsbpd_ms: number;
  src_link_bw_mbps?: number;
  src_max_bw_mbps?: number;
  src_reconnects?: number;
  src_peer_ip: string;
  dst_connected: boolean;
  dst_mbps: number;
  egress_logical_mbps?: number;
  egress_path_mbps?: number;
  egress_remote_rcv_status?: string;
  dst_rtt_ms: number;
  dst_packets?: number;
  dst_lost: number;
  dst_retrans: number;
  dst_dropped: number;
  dst_nak_count: number;
  dst_bytes?: number;
  dst_buf_ms?: number;
  dst_tsbpd_ms?: number;
  dst_link_bw_mbps?: number;
  dst_max_bw_mbps?: number;
  dst_reconnects?: number;
  dst_peer_ip: string;
  app_rx_ok_pkts?: number;
  app_rx_ok_bytes?: number;
  app_sent_pkts?: number;
  app_sent_bytes?: number;
  app_send_errs?: number;
  app_send_err_bytes?: number;
  app_queue_drops?: number;
  app_queue_drop_bytes?: number;
  app_reconnect_flush_pkts?: number;
  app_reconnect_flush_bytes?: number;
  app_shutdown_drop_pkts?: number;
  app_shutdown_drop_bytes?: number;
  app_queue_pending_pkts?: number;
  app_queue_pending_bytes?: number;
  app_inflight_pkts?: number;
  app_inflight_bytes?: number;
  app_rx_errors?: number;
  app_connect_errors?: number;
  app_conservation_ok?: boolean;
  app_conservation_known?: boolean;
  app_pkt_imbalance?: number;
  app_byte_imbalance?: number;
  queue_depth?: number;
  queue_cap?: number;
  queue_peak?: number;
  last_send_error?: string;
  last_rx_error?: string;
  last_connect_error?: string;
  src_buf_req_bytes?: number;
  src_buf_eff_bytes?: number;
  dst_buf_req_bytes?: number;
  dst_buf_eff_bytes?: number;
  buf_capped?: boolean;
  ingest_bonding?: BondingGroupStatus;
  egress_bonding?: BondingGroupStatus;
  bonding_mode?: string;
  bonding_members?: BondingMemberStatus[];
  ingest_ts?: TSContinuitySample;
  egress_ts?: TSContinuitySample;
  engine_latency?: EngineLatencySample;
  peak_src_lost?: number;
  peak_src_dropped?: number;
  peak_dst_dropped?: number;
  peak_ts_cc_errors?: number;
  path_medium: string;
  has_native_stats: boolean;
  encrypted: boolean;
  video_fps?: number;
  video_resolution?: string;
  video_codec?: string;
  audio_codec?: string;
  audio_sample_rate?: number;
  audio_bitrate_kbps?: number;
  audio_channels?: string;
  audio_tracks?: number;
  audio_detail?: string;
  fault_code: string;
  fault_layer: string;
  fault_summary: string;
}

export interface HostSample {
  ts: number;
  node_id: string;
  cpu_percent: number;
  mem_percent: number;
  net_rx_mbps: number;
  net_tx_mbps: number;
  udp_rcvbuf_errors: number;
  udp_in_errors: number;
  udp_sndbuf_errors: number;
  load1: number;
}

export interface NodeLiveStatus {
  node_id: string;
  display_name: string;
  region: string;
  public_ip: string;
  online: boolean;
  error?: string;
  updated_at: number;
  host: HostSample;
  channels: Record<string, ChannelSample>;
}

export interface LegConfig {
  role: string;
  node_id: string;
  channel_id: string;
  mode: ChannelMode;
  carrier: string;
  src_device: string;
  dst_device: string;
  in_port: number;
  out_port: number;
  target_addr?: string;
}

export interface SignalGroupConfig {
  id: string;
  name: string;
  direction: Direction;
  redundancy_type: RedundancyType;
  enabled?: boolean;
  expected_active: boolean;
  notes?: string;
  legs: LegConfig[];
}

export interface EventSheet {
  event_name: string;
  sites: {
    venue: string;
    hub: string;
  };
  signal_groups: SignalGroupConfig[];
}

export interface LegLiveView {
  role: string;
  node_id: string;
  node_name: string;
  channel_id: string;
  mode: ChannelMode;
  carrier: string;
  src_device: string;
  dst_device: string;
  in_port: number;
  out_port: number;
  target_addr?: string;
  node_online: boolean;
  clock_skew_ms?: number;
  sample: ChannelSample;
  host: HostSample;
}

export interface SignalGroupLiveView {
  peer_revision?: number;
  id: string;
  name: string;
  direction: Direction;
  direction_label: string;
  redundancy_type: RedundancyType;
  enabled: boolean;
  expected_active: boolean;
  notes?: string;
  severity: GroupSeverity;
  summary: string;
  protected_by?: string;
  production_switch?: "unknown";
  media_continuity?: "unknown";
  legs: LegLiveView[];
  stats_reset_ts?: number;
}

export interface OverviewResponse {
  event_name: string;
  sites: { venue: string; hub: string };
  node_id: string;
  demo_mode: boolean;
  high_rtt_ms?: number;
  updated_at: number;
  nodes: NodeLiveStatus[];
  groups: SignalGroupLiveView[];
}

export interface FaultEvent {
  id: number;
  start_ts: number;
  end_ts: number;
  node_id: string;
  signal_group_id: string;
  signal_name: string;
  channel_id: string;
  role: string;
  severity: GroupSeverity;
  fault_code: string;
  fault_layer: string;
  summary: string;
  protected_by?: string;
}

export interface LegTimeline {
  sample_interval_sec?: number;
  retained_range?: { from: number; to: number };
  retained_events?: FaultEvent[];
  leg: LegConfig;
  node_name: string;
  samples: ChannelSample[];
  host: HostSample[];
  error?: string;
  retryable?: boolean;
}

export interface GroupTimelineResponse {
  event_name: string;
  from_ts: number;
  to_ts: number;
  high_rtt_ms?: number;
  group: SignalGroupConfig;
  direction_label: string;
  live_group: SignalGroupLiveView;
  legs: LegTimeline[];
  events: FaultEvent[];
}

export interface AuditEntry {
  id: number;
  ts: number;
  username: string;
  node_id: string;
  action: string;
  target: string;
  detail: string;
}

export interface AuthStatus {
  auth_enabled: boolean;
  authenticated: boolean;
  username: string;
  demo_mode: boolean;
  node_id: string;
  display_name: string;
}

export interface LogLine {
  ts?: string;
  level: "error" | "warn" | "connect" | "stats" | "info";
  is_stats: boolean;
  text: string;
}

export interface ChannelLogsResponse {
  node_id: string;
  channel_id: string;
  fetched_at: number;
  total_lines: number;
  lines: LogLine[];
}

export interface FeishuConfigView {
  enabled: boolean;
  webhook_masked: string;
  webhook_configured: boolean;
  secret_configured: boolean;
  debounce_sec: number;
  cooldown_sec: number;
  watchdog_sec: number;
  dashboard_base_url: string;
}

export interface ThresholdConfig {
  min_flow_mbps: number;
  high_rtt_ms: number;
  high_loss_per_sample: number;
  high_retrans: number;
  high_nak_lost: number;
  udp_buf_drop_trigger: number;
}

export interface AlertConfigView {
  feishu: FeishuConfigView;
  thresholds: ThresholdConfig;
  persistent: boolean;
}

export interface AlertConfigUpdate {
  feishu: {
    enabled: boolean;
    webhook_url: string;
    clear_webhook?: boolean;
    secret: string;
    clear_secret?: boolean;
    debounce_sec: number;
    cooldown_sec: number;
    watchdog_sec: number;
    dashboard_base_url: string;
  };
  thresholds: ThresholdConfig;
}

export interface LocalNodeView {
  node_id: string;
  display_name: string;
  region: string;
  public_ip: string;
}

export interface PeerNodeView {
  node_id: string;
  display_name: string;
  region: string;
  public_ip: string;
  api_url: string;
  token_configured: boolean;
}

export interface NodesConfigView {
  local: LocalNodeView;
  peers: PeerNodeView[];
}

export interface LocalNodeUpdate {
  display_name: string;
  region: string;
  public_ip: string;
}

export interface PeerNodeUpsert {
  node_id: string;
  display_name: string;
  region: string;
  public_ip: string;
  api_url: string;
  api_token: string;
}


