package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// v4ExtBlob persists structured V4.0.1 telemetry payloads cleanly alongside numeric SQLite columns
// without schema bloat, preserving bidirectional Bonding, MPEG-TS CC details, and latency percentiles.
type v4ExtBlob struct {
	AppIntervalAccounting   *model.AppIntervalAccounting `json:"app_interval_accounting,omitempty"`
	AppConservationKnown    bool                         `json:"app_conservation_known,omitempty"`
	QueueDropClasses        *model.QueueDropClasses      `json:"queue_drop_classes,omitempty"`
	RelayIntervalBounds     *model.RelayIntervalBounds   `json:"relay_interval_bounds,omitempty"`
	ConnectionChanges       *model.ConnectionCounts      `json:"connection_changes,omitempty"`
	ConnectionTotals        *model.ConnectionCounts      `json:"connection_totals,omitempty"`
	ProtocolCountersVersion int                          `json:"protocol_counters_version,omitempty"`
	SrcProtocolPackets      int64                        `json:"src_protocol_packets,omitempty"`
	DstProtocolPackets      int64                        `json:"dst_protocol_packets,omitempty"`
	IngestStats             *model.LegTelemetry          `json:"ingest_stats,omitempty"`
	EgressStats             *model.LegTelemetry          `json:"egress_stats,omitempty"`
	StatsStatus             string                       `json:"stats_status,omitempty"`
	StatsAgeMs              int64                        `json:"stats_age_ms,omitempty"`
	StatsStale              bool                         `json:"stats_stale,omitempty"`
	EgressRemoteRcvStatus   string                       `json:"egress_remote_rcv_status,omitempty"`
	AppQueuePendingPkts     int64                        `json:"app_queue_pending_pkts,omitempty"`
	AppQueuePendingBytes    int64                        `json:"app_queue_pending_bytes,omitempty"`
	AppInflightPkts         int64                        `json:"app_inflight_pkts,omitempty"`
	AppInflightBytes        int64                        `json:"app_inflight_bytes,omitempty"`
	AppShutdownDropPkts     int64                        `json:"app_shutdown_drop_pkts,omitempty"`
	AppShutdownDropBytes    int64                        `json:"app_shutdown_drop_bytes,omitempty"`
	AppPktImbalance         int64                        `json:"app_pkt_imbalance,omitempty"`
	AppByteImbalance        int64                        `json:"app_byte_imbalance,omitempty"`
	LastSendError           string                       `json:"last_send_error,omitempty"`
	LastRxError             string                       `json:"last_rx_error,omitempty"`
	LastConnectError        string                       `json:"last_connect_error,omitempty"`
	IngestBonding           *model.BondingGroupStatus    `json:"ingest_bonding,omitempty"`
	EgressBonding           *model.BondingGroupStatus    `json:"egress_bonding,omitempty"`
	IngestTS                *model.TSContinuitySample    `json:"ingest_ts,omitempty"`
	EgressTS                *model.TSContinuitySample    `json:"egress_ts,omitempty"`
	EngineLatency           *model.EngineLatencySample   `json:"engine_latency,omitempty"`
}

func encodeV4Ext(c model.ChannelSample) string {
	b := v4ExtBlob{
		AppIntervalAccounting:   c.AppIntervalAccounting,
		AppConservationKnown:    c.AppConservationKnown,
		QueueDropClasses:        c.QueueDropClasses,
		RelayIntervalBounds:     c.RelayIntervalBounds,
		ConnectionChanges:       c.ConnectionChanges,
		ConnectionTotals:        c.ConnectionTotals,
		ProtocolCountersVersion: c.ProtocolCountersVersion,
		SrcProtocolPackets:      c.SrcProtocolPackets,
		DstProtocolPackets:      c.DstProtocolPackets,
		IngestStats:             c.IngestStats,
		EgressStats:             c.EgressStats,
		StatsStatus:             c.StatsStatus,
		StatsAgeMs:              c.StatsAgeMs,
		StatsStale:              c.StatsStale,
		EgressRemoteRcvStatus:   c.EgressRemoteRcvStatus,
		AppQueuePendingPkts:     c.AppQueuePendingPkts,
		AppQueuePendingBytes:    c.AppQueuePendingBytes,
		AppInflightPkts:         c.AppInflightPkts,
		AppInflightBytes:        c.AppInflightBytes,
		AppShutdownDropPkts:     c.AppShutdownDropPkts,
		AppShutdownDropBytes:    c.AppShutdownDropBytes,
		AppPktImbalance:         c.AppPktImbalance,
		AppByteImbalance:        c.AppByteImbalance,
		LastSendError:           c.LastSendError,
		LastRxError:             c.LastRxError,
		LastConnectError:        c.LastConnectError,
		IngestBonding:           c.IngestBonding,
		EgressBonding:           c.EgressBonding,
		IngestTS:                c.IngestTS,
		EgressTS:                c.EgressTS,
		EngineLatency:           c.EngineLatency,
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decodeV4Ext(raw string, c *model.ChannelSample) {
	if raw == "" || raw == "{}" {
		return
	}
	var b v4ExtBlob
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		return
	}
	c.QueueDropClasses = b.QueueDropClasses
	c.RelayIntervalBounds = b.RelayIntervalBounds
	c.ConnectionChanges = b.ConnectionChanges
	c.ConnectionTotals = b.ConnectionTotals
	c.ProtocolCountersVersion = b.ProtocolCountersVersion
	c.SrcProtocolPackets = b.SrcProtocolPackets
	c.DstProtocolPackets = b.DstProtocolPackets
	c.AppIntervalAccounting = b.AppIntervalAccounting
	c.AppConservationKnown = b.AppConservationKnown
	c.IngestStats = b.IngestStats
	c.EgressStats = b.EgressStats
	c.StatsStatus = b.StatsStatus
	c.StatsAgeMs = b.StatsAgeMs
	c.StatsStale = b.StatsStale
	c.EgressRemoteRcvStatus = b.EgressRemoteRcvStatus
	c.AppQueuePendingPkts = b.AppQueuePendingPkts
	c.AppQueuePendingBytes = b.AppQueuePendingBytes
	c.AppInflightPkts = b.AppInflightPkts
	c.AppInflightBytes = b.AppInflightBytes
	c.AppShutdownDropPkts = b.AppShutdownDropPkts
	c.AppShutdownDropBytes = b.AppShutdownDropBytes
	c.AppPktImbalance = b.AppPktImbalance
	c.AppByteImbalance = b.AppByteImbalance
	c.LastSendError = b.LastSendError
	c.LastRxError = b.LastRxError
	c.LastConnectError = b.LastConnectError
	c.IngestBonding = b.IngestBonding
	c.EgressBonding = b.EgressBonding
	if b.IngestBonding != nil {
		c.BondingMode = b.IngestBonding.Mode
		c.BondingMembers = b.IngestBonding.Members
	} else if b.EgressBonding != nil {
		c.BondingMode = b.EgressBonding.Mode
		c.BondingMembers = b.EgressBonding.Members
	}
	c.IngestTS = b.IngestTS
	c.EgressTS = b.EgressTS
	c.EngineLatency = b.EngineLatency
}

// Store wraps a pure-Go SQLite database in WAL mode for 7-day telemetry and evidence retention.
type Store struct {
	db *sql.DB
}

// Open initializes (or opens) the SQLite database at path (":memory:" allowed for tests).
func Open(path string) (*Store, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	dsn := path
	if path != ":memory:" {
		dsn = path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite works best with serialized writers and a small connection pool.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS channel_samples (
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
	src_packets INTEGER NOT NULL DEFAULT 0,
	src_lost INTEGER NOT NULL,
	src_retrans INTEGER NOT NULL,
	src_dropped INTEGER NOT NULL,
	src_belated INTEGER NOT NULL DEFAULT 0,
	src_bytes INTEGER NOT NULL DEFAULT 0,
	src_buf_ms REAL NOT NULL DEFAULT 0,
	src_tsbpd_ms REAL NOT NULL,
	src_link_bw_mbps REAL NOT NULL DEFAULT 0,
	src_max_bw_mbps REAL NOT NULL DEFAULT 0,
	src_reconnects INTEGER NOT NULL DEFAULT 0,
	src_peer_ip TEXT NOT NULL,
	dst_connected INTEGER NOT NULL,
	dst_mbps REAL NOT NULL,
	dst_rtt_ms REAL NOT NULL,
	dst_packets INTEGER NOT NULL DEFAULT 0,
	dst_lost INTEGER NOT NULL,
	dst_retrans INTEGER NOT NULL,
	dst_dropped INTEGER NOT NULL,
	dst_nak_count INTEGER NOT NULL,
	dst_bytes INTEGER NOT NULL DEFAULT 0,
	dst_buf_ms REAL NOT NULL DEFAULT 0,
	dst_link_bw_mbps REAL NOT NULL DEFAULT 0,
	dst_max_bw_mbps REAL NOT NULL DEFAULT 0,
	dst_reconnects INTEGER NOT NULL DEFAULT 0,
	dst_peer_ip TEXT NOT NULL,
	path_medium TEXT NOT NULL,
	has_native_stats INTEGER NOT NULL,
	encrypted INTEGER NOT NULL,
	video_fps REAL NOT NULL DEFAULT 0,
	app_sent_pkts INTEGER NOT NULL DEFAULT 0,
	app_send_errs INTEGER NOT NULL DEFAULT 0,
	app_queue_drops INTEGER NOT NULL DEFAULT 0,
	buf_capped INTEGER NOT NULL DEFAULT 0,
	fault_code TEXT NOT NULL,
	fault_layer TEXT NOT NULL,
	fault_summary TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_channel_samples_lookup
	ON channel_samples(node_id, channel_id, ts);
CREATE INDEX IF NOT EXISTS idx_channel_samples_ts
	ON channel_samples(ts);

CREATE TABLE IF NOT EXISTS host_samples (
	ts INTEGER NOT NULL,
	node_id TEXT NOT NULL,
	cpu_percent REAL NOT NULL,
	mem_percent REAL NOT NULL,
	net_rx_mbps REAL NOT NULL,
	net_tx_mbps REAL NOT NULL,
	udp_rcvbuf_errors INTEGER NOT NULL,
	udp_in_errors INTEGER NOT NULL,
	udp_sndbuf_errors INTEGER NOT NULL,
	load1 REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_host_samples_lookup
	ON host_samples(node_id, ts);
CREATE INDEX IF NOT EXISTS idx_host_samples_ts
	ON host_samples(ts);

CREATE TABLE IF NOT EXISTS fault_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	start_ts INTEGER NOT NULL,
	end_ts INTEGER NOT NULL DEFAULT 0,
	node_id TEXT NOT NULL,
	signal_group_id TEXT NOT NULL,
	signal_name TEXT NOT NULL,
	channel_id TEXT NOT NULL,
	role TEXT NOT NULL,
	severity TEXT NOT NULL,
	fault_code TEXT NOT NULL,
	fault_layer TEXT NOT NULL,
	summary TEXT NOT NULL,
	protected_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_fault_events_time
	ON fault_events(start_ts, end_ts);
CREATE INDEX IF NOT EXISTS idx_fault_events_group
	ON fault_events(signal_group_id, start_ts);

CREATE TABLE IF NOT EXISTS audit_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts INTEGER NOT NULL,
	username TEXT NOT NULL,
	node_id TEXT NOT NULL,
	action TEXT NOT NULL,
	target TEXT NOT NULL,
	detail TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_logs_ts
	ON audit_logs(ts);
`
	_, err := s.db.Exec(schema)
	if err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	// Idempotent migrations for existing V2 / V4.0.0 SQLite files.
	for _, stmt := range []string{
		`ALTER TABLE channel_samples ADD COLUMN src_packets INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN src_link_bw_mbps REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN dst_packets INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN dst_link_bw_mbps REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN src_belated INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN src_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN src_buf_ms REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN src_max_bw_mbps REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN src_reconnects INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN dst_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN dst_buf_ms REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN dst_max_bw_mbps REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN dst_reconnects INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN video_fps REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_sent_pkts INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_send_errs INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_queue_drops INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN buf_capped INTEGER NOT NULL DEFAULT 0`,
		// V4.0.1 columns
		`ALTER TABLE channel_samples ADD COLUMN instance_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE channel_samples ADD COLUMN sampled_at_ms INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN fetched_at_ms INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN stored_at_ms INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN ingest_path_mbps REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN egress_path_mbps REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_rx_ok_pkts INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_rx_ok_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_sent_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_send_err_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_queue_drop_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_reconnect_flush_pkts INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_reconnect_flush_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_rx_errors INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_connect_errors INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN app_conservation_ok INTEGER NOT NULL DEFAULT 1`,
		`ALTER TABLE channel_samples ADD COLUMN queue_peak INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN ingest_ts_cc_errors INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN egress_ts_cc_errors INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE channel_samples ADD COLUMN v4_ext_json TEXT NOT NULL DEFAULT ''`,
	} {
		_, _ = s.db.Exec(stmt)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// InsertSamples atomically persists one HostSample and a batch of ChannelSamples.
func (s *Store) InsertSamples(ctx context.Context, host model.HostSample, channels []model.ChannelSample) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if host.NodeID != "" && host.Timestamp > 0 {
		_, err = tx.ExecContext(ctx, `
INSERT INTO host_samples (
	ts, node_id, cpu_percent, mem_percent, net_rx_mbps, net_tx_mbps,
	udp_rcvbuf_errors, udp_in_errors, udp_sndbuf_errors, load1
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			host.Timestamp, host.NodeID, host.CPUPercent, host.MemPercent,
			host.NetRxMbps, host.NetTxMbps, host.UDPRcvbufErrors,
			host.UDPInErrors, host.UDPSndbufErrors, host.Load1,
		)
		if err != nil {
			return err
		}
	}

	if len(channels) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO channel_samples (
	ts, node_id, channel_id, mode, process_state, restart_count, uptime_sec,
	src_connected, src_mbps, src_rtt_ms, src_packets, src_lost, src_retrans, src_dropped, src_belated, src_bytes, src_buf_ms, src_tsbpd_ms, src_link_bw_mbps, src_max_bw_mbps, src_reconnects, src_peer_ip,
	dst_connected, dst_mbps, dst_rtt_ms, dst_packets, dst_lost, dst_retrans, dst_dropped, dst_nak_count, dst_bytes, dst_buf_ms, dst_link_bw_mbps, dst_max_bw_mbps, dst_reconnects, dst_peer_ip,
	path_medium, has_native_stats, encrypted, video_fps, app_sent_pkts, app_send_errs, app_queue_drops, buf_capped, fault_code, fault_layer, fault_summary,
	instance_id, sampled_at_ms, fetched_at_ms, stored_at_ms, ingest_path_mbps, egress_path_mbps,
	app_rx_ok_pkts, app_rx_ok_bytes, app_sent_bytes, app_send_err_bytes, app_queue_drop_bytes,
	app_reconnect_flush_pkts, app_reconnect_flush_bytes, app_rx_errors, app_connect_errors,
	app_conservation_ok, queue_peak, ingest_ts_cc_errors, egress_ts_cc_errors, v4_ext_json
) VALUES (
	?, ?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?, ?,
	?, ?, ?, ?, ?,
	?, ?, ?, ?,
	?, ?, ?, ?, ?
)`)
		if err != nil {
			return err
		}
		defer stmt.Close()

		storedAtMs := time.Now().UnixMilli()
		for _, c := range channels {
			stMs := c.StoredAtMs
			if stMs == 0 {
				stMs = storedAtMs
			}
			var inCC, outCC int64
			if c.IngestTS != nil {
				inCC = c.IngestTS.CCErrors
			}
			if c.EgressTS != nil {
				outCC = c.EgressTS.CCErrors
			}
			consOK := 1
			if c.AppConservationKnown || c.AppRxOKPkts > 0 || c.AppPktImbalance != 0 || c.AppByteImbalance != 0 {
				consOK = boolToInt(c.AppConservationOK)
			}
			extJSON := encodeV4Ext(c)

			_, err = stmt.ExecContext(ctx,
				c.Timestamp, c.NodeID, c.ChannelID, string(c.Mode),
				c.ProcessState, c.RestartCount, c.UptimeSec,
				boolToInt(c.SrcConnected), c.SrcMbps, c.SrcRTTMs, c.SrcPackets, c.SrcLost, c.SrcRetrans, c.SrcDropped, c.SrcBelated, c.SrcBytes, c.SrcBufMs, c.SrcTSBPDMs, c.SrcLinkBWMbps, c.SrcMaxBWMbps, c.SrcReconnects, c.SrcPeerIP,
				boolToInt(c.DstConnected), c.DstMbps, c.DstRTTMs, c.DstPackets, c.DstLost, c.DstRetrans, c.DstDropped, c.DstNAKCount, c.DstBytes, c.DstBufMs, c.DstLinkBWMbps, c.DstMaxBWMbps, c.DstReconnects, c.DstPeerIP,
				c.PathMedium, boolToInt(c.HasNativeStats), boolToInt(c.Encrypted), c.VideoFPS, c.AppSentPkts, c.AppSendErrs, c.AppQueueDrops, boolToInt(c.BufCapped),
				string(c.FaultCode), c.FaultLayer, c.FaultSummary,
				c.InstanceID, c.SampledAtMs, c.FetchedAtMs, stMs, c.IngestPathMbps, c.EgressPathMbps,
				c.AppRxOKPkts, c.AppRxOKBytes, c.AppSentBytes, c.AppSendErrBytes, c.AppQueueDropBytes,
				c.AppReconnectFlushPkts, c.AppReconnectFlushBytes, c.AppRxErrors, c.AppConnectErrors,
				consOK, c.QueuePeak, inCC, outCC, extJSON,
			)
			if err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

// QueryChannelTimeline returns channel samples in [fromTS, toTS], automatically downsampling
// to at most maxPoints points while preserving exact summed numerator/denominator counts and short-window peaks.
func (s *Store) QueryChannelTimeline(ctx context.Context, nodeID, channelID string, fromTS, toTS int64, maxPoints int) ([]model.ChannelSample, error) {
	if maxPoints <= 0 {
		maxPoints = 900
	}
	span := toTS - fromTS
	if span < 1 {
		span = 1
	}
	bucket := int64(1)
	if span > int64(maxPoints)*2 {
		bucket = span / int64(maxPoints)
		if bucket < 1 {
			bucket = 1
		}
	}

	var rows *sql.Rows
	var err error
	if bucket == 1 {
		rows, err = s.db.QueryContext(ctx, `
SELECT ts, node_id, channel_id, mode, process_state, restart_count, uptime_sec,
	src_connected, src_mbps, src_rtt_ms, src_packets, src_lost, src_retrans, src_dropped, src_belated, src_bytes, src_buf_ms, src_tsbpd_ms, src_link_bw_mbps, src_max_bw_mbps, src_reconnects, src_peer_ip,
	dst_connected, dst_mbps, dst_rtt_ms, dst_packets, dst_lost, dst_retrans, dst_dropped, dst_nak_count, dst_bytes, dst_buf_ms, dst_link_bw_mbps, dst_max_bw_mbps, dst_reconnects, dst_peer_ip,
	path_medium, has_native_stats, encrypted, video_fps, app_sent_pkts, app_send_errs, app_queue_drops, buf_capped, fault_code, fault_layer, fault_summary,
	instance_id, sampled_at_ms, fetched_at_ms, stored_at_ms, ingest_path_mbps, egress_path_mbps,
	app_rx_ok_pkts, app_rx_ok_bytes, app_sent_bytes, app_send_err_bytes, app_queue_drop_bytes,
	app_reconnect_flush_pkts, app_reconnect_flush_bytes, app_rx_errors, app_connect_errors,
	app_conservation_ok, queue_peak, ingest_ts_cc_errors, egress_ts_cc_errors,
	src_lost, src_dropped, dst_dropped, (ingest_ts_cc_errors + egress_ts_cc_errors), v4_ext_json
FROM channel_samples
WHERE node_id = ? AND channel_id = ? AND ts >= ? AND ts <= ?
ORDER BY ts ASC, rowid ASC`, nodeID, channelID, fromTS, toTS)
	} else {
		rows, err = s.db.QueryContext(ctx, `
WITH samples AS (
	SELECT rowid AS sample_row, ts, (ts / ?) * ? AS bucket_ts,
		CASE fault_code
			WHEN 'CLOUD_PROCESS_DOWN' THEN 5
			WHEN 'UPSTREAM_OFFLINE' THEN 5
			WHEN 'DOWNSTREAM_OFFLINE' THEN 5
			WHEN 'CLOUD_UDP_BUF_DROP' THEN 4
			WHEN 'APP_EGRESS_ERROR' THEN 4
			WHEN 'TS_CONTINUITY_ERROR' THEN 4
			WHEN 'UPSTREAM_DEGRADED' THEN 3
			WHEN 'DOWNSTREAM_DEGRADED' THEN 3
			WHEN 'PATH_MEMBER_DEGRADED' THEN 3
			WHEN 'CLOUD_PROCESS_RESTARTED' THEN 3
			WHEN 'NODE_UNREACHABLE' THEN 2
			WHEN 'STATS_STALE' THEN 2
			WHEN 'NO_NATIVE_STATS' THEN 2
			WHEN 'TUNNEL_LO_WARNING' THEN 2
			ELSE 1
		END AS fault_rank
	FROM channel_samples
	WHERE node_id = ? AND channel_id = ? AND ts >= ? AND ts <= ?
), ranked AS (
	SELECT sample_row, bucket_ts,
		FIRST_VALUE(sample_row) OVER (PARTITION BY bucket_ts ORDER BY ts, sample_row) AS first_row,
		FIRST_VALUE(sample_row) OVER (PARTITION BY bucket_ts ORDER BY ts DESC, sample_row DESC) AS latest_row,
		FIRST_VALUE(sample_row) OVER (PARTITION BY bucket_ts ORDER BY fault_rank DESC, ts DESC, sample_row DESC) AS fault_row
	FROM samples
), bucket_samples AS (
	SELECT r.first_row, r.latest_row, r.fault_row, r.bucket_ts, s.rowid AS sample_row, s.*,
		CASE WHEN json_valid(s.v4_ext_json) THEN s.v4_ext_json ELSE '{}' END AS ext
	FROM ranked AS r
	JOIN channel_samples AS s ON s.rowid = r.sample_row
), bounded_samples AS (
	SELECT *,
		has_native_stats <> 0 AND COALESCE(json_extract(ext, '$.stats_status'), 'ok') = 'ok'
			AND COALESCE(json_extract(ext, '$.stats_stale'), 0) = 0 AS native_valid,
		COALESCE(json_extract(ext, '$.protocol_counters_version'), 0) AS contract_version,
		COALESCE(json_extract(ext, '$.ingest_bonding.enabled'), 0) AS ingest_group,
		json_extract(ext, '$.ingest_stats.status') AS ingest_status,
		CASE WHEN json_extract(ext, '$.ingest_bonding.valid') = 1
			AND json_extract(ext, '$.ingest_bonding.native_group.valid') = 1
			AND json_extract(ext, '$.ingest_bonding.native_group.supported') = 1
			THEN json_extract(ext, '$.ingest_bonding.native_group.group_drop_pkts') END AS ingest_group_drops,
		COALESCE(json_extract(ext, '$.egress_bonding.enabled'), 0) AS egress_group,
		json_extract(ext, '$.egress_stats.status') AS egress_status,
		CASE WHEN json_extract(ext, '$.egress_bonding.valid') = 1
			AND json_extract(ext, '$.egress_bonding.native_group.valid') = 1
			AND json_extract(ext, '$.egress_bonding.native_group.supported') = 1
			THEN json_extract(ext, '$.egress_bonding.native_group.group_drop_pkts') END AS egress_group_drops,
		LAG(json_extract(ext, '$.relay_interval_bounds')) OVER (PARTITION BY bucket_ts ORDER BY ts, sample_row) AS previous_bounds
	FROM bucket_samples
), observed_samples AS (
	SELECT *,
		CASE WHEN native_valid AND ingest_group = 0 AND (ingest_status = 'ok'
			OR (contract_version = 0 AND COALESCE(ingest_status, 'unsupported') = 'unsupported' AND src_packets > 0))
			THEN 1 ELSE 0 END AS ingest_single,
		CASE WHEN native_valid AND egress_group = 0 AND (egress_status = 'ok'
			OR (contract_version = 0 AND COALESCE(egress_status, 'unsupported') = 'unsupported' AND dst_packets > 0))
			THEN 1 ELSE 0 END AS egress_single
	FROM bounded_samples
), aggregate AS MATERIALIZED (
	SELECT bucket_ts, MIN(first_row) AS first_row, MIN(latest_row) AS latest_row, MIN(fault_row) AS fault_row, COUNT(*) AS sample_count,
		SUM(native_valid) AS native_count,
		SUM(CASE WHEN native_valid AND json_extract(ext, '$.app_conservation_known') = 1 THEN 1 ELSE 0 END) AS app_conservation_samples,
		COUNT(DISTINCT NULLIF(instance_id, '')) > 1 AS changed_instance,
		COALESCE(AVG(CASE WHEN has_native_stats <> 0 THEN src_mbps END), 0) AS src_rate,
		COALESCE(AVG(CASE WHEN has_native_stats <> 0 THEN dst_mbps END), 0) AS dst_rate,
		COALESCE(MAX(CASE WHEN has_native_stats <> 0 THEN src_rtt_ms END), 0) AS src_rtt,
		COALESCE(MAX(CASE WHEN has_native_stats <> 0 THEN dst_rtt_ms END), 0) AS dst_rtt,
		SUM(src_packets) AS src_packets, SUM(src_lost) AS src_lost, SUM(src_retrans) AS src_retrans,
		SUM(src_dropped) AS src_dropped, SUM(src_belated) AS src_belated, SUM(src_bytes) AS src_bytes,
		SUM(src_reconnects) AS src_reconnects, MAX(src_lost) AS peak_src_lost, MAX(src_dropped) AS peak_src_drop,
		SUM(dst_packets) AS dst_packets, SUM(dst_lost) AS dst_lost, SUM(dst_retrans) AS dst_retrans,
		SUM(dst_dropped) AS dst_dropped, SUM(dst_nak_count) AS dst_nak_count, SUM(dst_bytes) AS dst_bytes,
		SUM(dst_reconnects) AS dst_reconnects, MAX(dst_dropped) AS peak_dst_drop,
		SUM(app_sent_pkts) AS app_sent_pkts, SUM(app_send_errs) AS app_send_errs, SUM(app_queue_drops) AS app_queue_drops,
		SUM(app_rx_ok_pkts) AS app_rx_ok_pkts, SUM(app_rx_ok_bytes) AS app_rx_ok_bytes, SUM(app_sent_bytes) AS app_sent_bytes,
		SUM(app_send_err_bytes) AS app_send_err_bytes, SUM(app_queue_drop_bytes) AS app_queue_drop_bytes,
		SUM(app_reconnect_flush_pkts) AS app_reconnect_flush_pkts, SUM(app_reconnect_flush_bytes) AS app_reconnect_flush_bytes,
		SUM(app_rx_errors) AS app_rx_errors, SUM(app_connect_errors) AS app_connect_errors,
		SUM(COALESCE(json_extract(ext, '$.app_shutdown_drop_pkts'), 0)) AS shutdown_pkts,
		SUM(COALESCE(json_extract(ext, '$.app_shutdown_drop_bytes'), 0)) AS shutdown_bytes,
		SUM(CASE WHEN native_valid AND contract_version = 1 THEN COALESCE(json_extract(ext, '$.src_protocol_packets'), 0) ELSE 0 END) AS src_protocol_packets,
		SUM(CASE WHEN native_valid AND contract_version = 1 THEN COALESCE(json_extract(ext, '$.dst_protocol_packets'), 0) ELSE 0 END) AS dst_protocol_packets,
		CASE WHEN MIN(contract_version) = MAX(contract_version) THEN MIN(contract_version) ELSE 0 END AS protocol_counters_version,
		SUM(ingest_single) AS ingest_single_samples,
		SUM(CASE WHEN ingest_single = 1 AND ingest_status = 'ok' AND contract_version = 1 THEN 1 ELSE 0 END) AS ingest_comparable_samples,
		SUM(CASE WHEN native_valid AND ingest_group = 1 THEN 1 ELSE 0 END) AS ingest_group_samples,
		COUNT(CASE WHEN native_valid AND contract_version = 1 AND ingest_group = 1 AND ingest_group_drops >= 0 THEN 1 END) AS ingest_group_drop_samples,
		SUM(CASE WHEN native_valid AND contract_version = 1 AND ingest_group = 1 AND ingest_group_drops >= 0 THEN ingest_group_drops END) AS ingest_group_drop_pkts,
		SUM(CASE WHEN ingest_single = 1 OR (native_valid AND ingest_group = 0 AND src_lost > 0)
			THEN src_lost END) AS ingest_single_lost,
		SUM(CASE WHEN ingest_single = 1 OR (native_valid AND ingest_group = 0 AND src_retrans > 0)
			THEN src_retrans END) AS ingest_single_retrans,
		SUM(CASE WHEN ingest_single = 1 OR (native_valid AND ingest_group = 0 AND src_dropped > 0)
			THEN src_dropped END) AS ingest_single_dropped,
		SUM(CASE WHEN ingest_single = 1 OR (native_valid AND ingest_group = 0 AND src_belated > 0)
			THEN src_belated END) AS ingest_single_belated,
		SUM(CASE WHEN native_valid AND json_extract(ext, '$.ingest_ts.has_ts_lock') = 1
			AND json_extract(ext, '$.ingest_ts.ts_packets') > 0 THEN 1 ELSE 0 END) AS ingest_ts_observed,
		SUM(egress_single) AS egress_single_samples,
		SUM(CASE WHEN egress_single = 1 AND egress_status = 'ok' AND contract_version = 1 THEN 1 ELSE 0 END) AS egress_comparable_samples,
		SUM(CASE WHEN native_valid AND egress_group = 1 THEN 1 ELSE 0 END) AS egress_group_samples,
		COUNT(CASE WHEN native_valid AND contract_version = 1 AND egress_group = 1 AND egress_group_drops >= 0 THEN 1 END) AS egress_group_drop_samples,
		SUM(CASE WHEN native_valid AND contract_version = 1 AND egress_group = 1 AND egress_group_drops >= 0 THEN egress_group_drops END) AS egress_group_drop_pkts,
		SUM(CASE WHEN egress_single = 1 OR (native_valid AND egress_group = 0 AND dst_lost > 0)
			THEN dst_lost END) AS egress_single_lost,
		SUM(CASE WHEN egress_single = 1 OR (native_valid AND egress_group = 0 AND dst_retrans > 0)
			THEN dst_retrans END) AS egress_single_retrans,
		SUM(CASE WHEN egress_single = 1 OR (native_valid AND egress_group = 0 AND dst_dropped > 0)
			THEN dst_dropped END) AS egress_single_dropped,
		SUM(CASE WHEN native_valid AND json_extract(ext, '$.egress_ts.has_ts_lock') = 1
			AND json_extract(ext, '$.egress_ts.ts_packets') > 0 THEN 1 ELSE 0 END) AS egress_ts_observed,
		COUNT(CASE WHEN native_valid THEN json_extract(ext, '$.ingest_ts') END) AS ingest_ts_samples,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.ts_packets'), 0) ELSE 0 END) AS ingest_ts_packets,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.sync_errors'), 0) ELSE 0 END) AS ingest_sync_errors,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.tei_errors'), 0) ELSE 0 END) AS ingest_tei_errors,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.duplicate_packets'), 0) ELSE 0 END) AS ingest_duplicate_packets,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.discontinuity_events'), 0) ELSE 0 END) AS ingest_discontinuity_events,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.adaptation_only_pkts'), 0) ELSE 0 END) AS ingest_adaptation_only_pkts,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.null_packets'), 0) ELSE 0 END) AS ingest_null_packets,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.non_ts_payloads'), 0) ELSE 0 END) AS ingest_non_ts_payloads,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.ingest_ts.partial_ts_bytes'), 0) ELSE 0 END) AS ingest_partial_ts_bytes,
		COUNT(CASE WHEN native_valid THEN json_extract(ext, '$.egress_ts') END) AS egress_ts_samples,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.ts_packets'), 0) ELSE 0 END) AS egress_ts_packets,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.sync_errors'), 0) ELSE 0 END) AS egress_sync_errors,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.tei_errors'), 0) ELSE 0 END) AS egress_tei_errors,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.duplicate_packets'), 0) ELSE 0 END) AS egress_duplicate_packets,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.discontinuity_events'), 0) ELSE 0 END) AS egress_discontinuity_events,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.adaptation_only_pkts'), 0) ELSE 0 END) AS egress_adaptation_only_pkts,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.null_packets'), 0) ELSE 0 END) AS egress_null_packets,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.non_ts_payloads'), 0) ELSE 0 END) AS egress_non_ts_payloads,
		SUM(CASE WHEN native_valid THEN COALESCE(json_extract(ext, '$.egress_ts.partial_ts_bytes'), 0) ELSE 0 END) AS egress_partial_ts_bytes,
		COUNT(json_extract(ext, '$.queue_drop_classes')) AS queue_drop_classes_samples,
		SUM(COALESCE(json_extract(ext, '$.queue_drop_classes.waiting_pkts'), 0)) AS queue_drop_classes_waiting_pkts,
		SUM(COALESCE(json_extract(ext, '$.queue_drop_classes.waiting_bytes'), 0)) AS queue_drop_classes_waiting_bytes,
		SUM(COALESCE(json_extract(ext, '$.queue_drop_classes.connected_pkts'), 0)) AS queue_drop_classes_connected_pkts,
		SUM(COALESCE(json_extract(ext, '$.queue_drop_classes.connected_bytes'), 0)) AS queue_drop_classes_connected_bytes,
		SUM(COALESCE(json_extract(ext, '$.queue_drop_classes.unknown_pkts'), 0)) AS queue_drop_classes_unknown_pkts,
		SUM(COALESCE(json_extract(ext, '$.queue_drop_classes.unknown_bytes'), 0)) AS queue_drop_classes_unknown_bytes,
		COUNT(json_extract(ext, '$.connection_changes')) AS connection_changes_samples,
		SUM(COALESCE(json_extract(ext, '$.connection_changes.source_success'), 0)) AS connection_changes_source_success,
		SUM(COALESCE(json_extract(ext, '$.connection_changes.source_reconnect'), 0)) AS connection_changes_source_reconnect,
		SUM(COALESCE(json_extract(ext, '$.connection_changes.destination_success'), 0)) AS connection_changes_destination_success,
		SUM(COALESCE(json_extract(ext, '$.connection_changes.destination_reconnect'), 0)) AS connection_changes_destination_reconnect,
		COUNT(json_extract(ext, '$.relay_interval_bounds')) AS bounded_samples,
		SUM(CASE WHEN previous_bounds IS NOT NULL AND
			(json_extract(previous_bounds, '$.to_ms') IS NOT json_extract(ext, '$.relay_interval_bounds.from_ms')
			OR json_extract(previous_bounds, '$.close_pkts') IS NOT json_extract(ext, '$.relay_interval_bounds.open_pkts')
			OR json_extract(previous_bounds, '$.close_bytes') IS NOT json_extract(ext, '$.relay_interval_bounds.open_bytes'))
			THEN 1 ELSE 0 END) AS broken_boundaries,
		MAX(CASE WHEN COALESCE(json_extract(ext, '$.app_interval_accounting.pkt_imbalance'), 0) <> 0
			OR COALESCE(json_extract(ext, '$.app_interval_accounting.byte_imbalance'), 0) <> 0
			OR json_extract(ext, '$.relay_interval_bounds.any_mismatch') = 1 THEN 1 ELSE 0 END) AS any_mismatch,
		COUNT(json_extract(ext, '$.app_interval_accounting')) AS interval_samples,
		SUM(json_extract(ext, '$.app_interval_accounting.pending_delta_pkts')) AS interval_pending_delta_pkts,
		SUM(json_extract(ext, '$.app_interval_accounting.pending_delta_bytes')) AS interval_pending_delta_bytes,
		SUM(json_extract(ext, '$.app_interval_accounting.pkt_imbalance')) AS interval_pkt_imbalance,
		SUM(json_extract(ext, '$.app_interval_accounting.byte_imbalance')) AS interval_byte_imbalance,
		MAX(queue_peak) AS queue_peak, SUM(CASE WHEN native_valid THEN ingest_ts_cc_errors ELSE 0 END) AS ingest_cc,
		SUM(CASE WHEN native_valid THEN egress_ts_cc_errors ELSE 0 END) AS egress_cc,
		MAX(CASE WHEN native_valid THEN ingest_ts_cc_errors + egress_ts_cc_errors ELSE 0 END) AS peak_cc
	FROM observed_samples GROUP BY bucket_ts
)
SELECT a.bucket_ts, l.node_id, l.channel_id, l.mode, l.process_state, l.restart_count, l.uptime_sec,
	l.src_connected, a.src_rate, a.src_rtt, a.src_packets, a.src_lost, a.src_retrans, a.src_dropped, a.src_belated, a.src_bytes, l.src_buf_ms, l.src_tsbpd_ms, l.src_link_bw_mbps, l.src_max_bw_mbps, a.src_reconnects, l.src_peer_ip,
	l.dst_connected, a.dst_rate, a.dst_rtt, a.dst_packets, a.dst_lost, a.dst_retrans, a.dst_dropped, a.dst_nak_count, a.dst_bytes, l.dst_buf_ms, l.dst_link_bw_mbps, l.dst_max_bw_mbps, a.dst_reconnects, l.dst_peer_ip,
	l.path_medium, l.has_native_stats, l.encrypted, l.video_fps, a.app_sent_pkts, a.app_send_errs, a.app_queue_drops, l.buf_capped, f.fault_code, f.fault_layer, f.fault_summary,
	l.instance_id, l.sampled_at_ms, l.fetched_at_ms, l.stored_at_ms, l.ingest_path_mbps, l.egress_path_mbps,
	a.app_rx_ok_pkts, a.app_rx_ok_bytes, a.app_sent_bytes, a.app_send_err_bytes, a.app_queue_drop_bytes,
	a.app_reconnect_flush_pkts, a.app_reconnect_flush_bytes, a.app_rx_errors, a.app_connect_errors,
	l.app_conservation_ok, a.queue_peak, a.ingest_cc, a.egress_cc,
	a.peak_src_lost, a.peak_src_drop, a.peak_dst_drop, a.peak_cc,
	json_set(CASE WHEN json_valid(l.v4_ext_json) THEN l.v4_ext_json ELSE '{}' END, '$.app_shutdown_drop_pkts', a.shutdown_pkts, '$.app_shutdown_drop_bytes', a.shutdown_bytes,
		'$.src_protocol_packets', a.src_protocol_packets, '$.dst_protocol_packets', a.dst_protocol_packets,
		'$.protocol_counters_version', a.protocol_counters_version,
		'$.queue_drop_classes', json(CASE WHEN a.queue_drop_classes_samples > 0 THEN json_object('waiting_pkts', a.queue_drop_classes_waiting_pkts, 'waiting_bytes', a.queue_drop_classes_waiting_bytes, 'connected_pkts', a.queue_drop_classes_connected_pkts, 'connected_bytes', a.queue_drop_classes_connected_bytes, 'unknown_pkts', a.queue_drop_classes_unknown_pkts, 'unknown_bytes', a.queue_drop_classes_unknown_bytes) END),
		'$.connection_changes', json(CASE WHEN a.connection_changes_samples = a.sample_count THEN json_object('source_success', a.connection_changes_source_success, 'source_reconnect', a.connection_changes_source_reconnect, 'destination_success', a.connection_changes_destination_success, 'destination_reconnect', a.connection_changes_destination_reconnect) END),
		'$.relay_interval_bounds', json(CASE WHEN a.bounded_samples = a.sample_count AND NOT a.changed_instance
			AND a.broken_boundaries = 0
			THEN json_object(
				'any_mismatch', json(CASE WHEN a.any_mismatch = 1 THEN 'true' ELSE 'false' END),
				'from_ms', json_extract(o.v4_ext_json, '$.relay_interval_bounds.from_ms'),
				'to_ms', json_extract(l.v4_ext_json, '$.relay_interval_bounds.to_ms'),
				'open_pkts', json_extract(o.v4_ext_json, '$.relay_interval_bounds.open_pkts'),
				'open_bytes', json_extract(o.v4_ext_json, '$.relay_interval_bounds.open_bytes'),
				'close_pkts', json_extract(l.v4_ext_json, '$.relay_interval_bounds.close_pkts'),
				'close_bytes', json_extract(l.v4_ext_json, '$.relay_interval_bounds.close_bytes')) END),
		'$.app_interval_accounting', json(CASE WHEN a.interval_samples = a.sample_count AND NOT a.changed_instance
			THEN json_object('pending_delta_pkts', a.interval_pending_delta_pkts, 'pending_delta_bytes', a.interval_pending_delta_bytes, 'pkt_imbalance', a.interval_pkt_imbalance, 'byte_imbalance', a.interval_byte_imbalance) END)),
	a.sample_count, a.native_count, a.app_conservation_samples, l.ts, f.ts, a.changed_instance,
	json_object('single_samples', a.ingest_single_samples, 'comparable_samples', a.ingest_comparable_samples,
		'group_samples', a.ingest_group_samples, 'group_drop_samples', a.ingest_group_drop_samples,
		'group_drop_pkts', a.ingest_group_drop_pkts,
		'single_lost', a.ingest_single_lost, 'single_retrans', a.ingest_single_retrans, 'single_dropped', a.ingest_single_dropped, 'single_belated', a.ingest_single_belated,
		'ts_observed_samples', a.ingest_ts_observed),
	json_object('single_samples', a.egress_single_samples, 'comparable_samples', a.egress_comparable_samples,
		'group_samples', a.egress_group_samples, 'group_drop_samples', a.egress_group_drop_samples,
		'group_drop_pkts', a.egress_group_drop_pkts,
		'single_lost', a.egress_single_lost, 'single_retrans', a.egress_single_retrans, 'single_dropped', a.egress_single_dropped,
		'ts_observed_samples', a.egress_ts_observed),
	CASE WHEN a.ingest_ts_samples > 0 OR a.ingest_cc > 0 THEN json_object(
		'ts_packets', a.ingest_ts_packets,
		'cc_errors', a.ingest_cc,
		'sync_errors', a.ingest_sync_errors,
		'tei_errors', a.ingest_tei_errors,
		'duplicate_packets', a.ingest_duplicate_packets,
		'discontinuity_events', a.ingest_discontinuity_events,
		'adaptation_only_pkts', a.ingest_adaptation_only_pkts,
		'null_packets', a.ingest_null_packets,
		'non_ts_payloads', a.ingest_non_ts_payloads,
		'partial_ts_bytes', a.ingest_partial_ts_bytes) END,
	CASE WHEN a.egress_ts_samples > 0 OR a.egress_cc > 0 THEN json_object(
		'ts_packets', a.egress_ts_packets,
		'cc_errors', a.egress_cc,
		'sync_errors', a.egress_sync_errors,
		'tei_errors', a.egress_tei_errors,
		'duplicate_packets', a.egress_duplicate_packets,
		'discontinuity_events', a.egress_discontinuity_events,
		'adaptation_only_pkts', a.egress_adaptation_only_pkts,
		'null_packets', a.egress_null_packets,
		'non_ts_payloads', a.egress_non_ts_payloads,
		'partial_ts_bytes', a.egress_partial_ts_bytes) END
FROM aggregate AS a
JOIN channel_samples AS l ON l.rowid = a.latest_row
JOIN channel_samples AS o ON o.rowid = a.first_row
JOIN channel_samples AS f ON f.rowid = a.fault_row
ORDER BY a.bucket_ts ASC`, bucket, bucket, nodeID, channelID, fromTS, toTS)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.ChannelSample
	for rows.Next() {
		var c model.ChannelSample
		var modeStr, fcStr, extJSON string
		var srcConn, dstConn, hasStats, enc, bufCap, consOK int
		var inCC, outCC int64
		var inHistoryTS, outHistoryTS sql.NullString
		var ingestEvidence, egressEvidence string
		columns := []any{
			&c.Timestamp, &c.NodeID, &c.ChannelID, &modeStr, &c.ProcessState, &c.RestartCount, &c.UptimeSec,
			&srcConn, &c.SrcMbps, &c.SrcRTTMs, &c.SrcPackets, &c.SrcLost, &c.SrcRetrans, &c.SrcDropped, &c.SrcBelated, &c.SrcBytes, &c.SrcBufMs, &c.SrcTSBPDMs, &c.SrcLinkBWMbps, &c.SrcMaxBWMbps, &c.SrcReconnects, &c.SrcPeerIP,
			&dstConn, &c.DstMbps, &c.DstRTTMs, &c.DstPackets, &c.DstLost, &c.DstRetrans, &c.DstDropped, &c.DstNAKCount, &c.DstBytes, &c.DstBufMs, &c.DstLinkBWMbps, &c.DstMaxBWMbps, &c.DstReconnects, &c.DstPeerIP,
			&c.PathMedium, &hasStats, &enc, &c.VideoFPS, &c.AppSentPkts, &c.AppSendErrs, &c.AppQueueDrops, &bufCap, &fcStr, &c.FaultLayer, &c.FaultSummary,
			&c.InstanceID, &c.SampledAtMs, &c.FetchedAtMs, &c.StoredAtMs, &c.IngestPathMbps, &c.EgressPathMbps,
			&c.AppRxOKPkts, &c.AppRxOKBytes, &c.AppSentBytes, &c.AppSendErrBytes, &c.AppQueueDropBytes,
			&c.AppReconnectFlushPkts, &c.AppReconnectFlushBytes, &c.AppRxErrors, &c.AppConnectErrors,
			&consOK, &c.QueuePeak, &inCC, &outCC,
			&c.PeakSrcLost, &c.PeakSrcDropped, &c.PeakDstDropped, &c.PeakTSCCErrors, &extJSON,
		}
		if bucket > 1 {
			h := &model.TimelineBucket{}
			columns = append(columns, &h.Samples, &h.NativeSamples, &h.AppConservationSamples, &h.LatestTS, &h.FaultTS, &h.InstanceChanged, &ingestEvidence, &egressEvidence, &inHistoryTS, &outHistoryTS)
			c.TimelineBucket = h
		}
		err := rows.Scan(columns...)
		if err != nil {
			return nil, err
		}
		c.Mode = model.ChannelMode(modeStr)
		c.IngestLogicalMbps = c.SrcMbps
		c.EgressLogicalMbps = c.DstMbps
		c.SrcConnected = srcConn != 0
		c.DstConnected = dstConn != 0
		c.HasNativeStats = hasStats != 0
		c.Encrypted = enc != 0
		c.BufCapped = bufCap != 0
		c.AppConservationOK = consOK != 0
		decodeV4Ext(extJSON, &c)
		if c.TimelineBucket != nil {
			if err := json.Unmarshal([]byte(ingestEvidence), &c.TimelineBucket.IngestEvidence); err != nil {
				return nil, fmt.Errorf("decode ingest history evidence: %w", err)
			}
			if err := json.Unmarshal([]byte(egressEvidence), &c.TimelineBucket.EgressEvidence); err != nil {
				return nil, fmt.Errorf("decode egress history evidence: %w", err)
			}
			if inHistoryTS.Valid {
				if err := json.Unmarshal([]byte(inHistoryTS.String), &c.TimelineBucket.IngestTS); err != nil {
					return nil, fmt.Errorf("decode ingest TS history: %w", err)
				}
			}
			if outHistoryTS.Valid {
				if err := json.Unmarshal([]byte(outHistoryTS.String), &c.TimelineBucket.EgressTS); err != nil {
					return nil, fmt.Errorf("decode egress TS history: %w", err)
				}
			}
		} else if inCC > 0 || c.IngestTS != nil {
			if c.IngestTS == nil {
				c.IngestTS = &model.TSContinuitySample{}
			}
			c.IngestTS.CCErrors = inCC
		}
		if c.TimelineBucket == nil && (outCC > 0 || c.EgressTS != nil) {
			if c.EgressTS == nil {
				c.EgressTS = &model.TSContinuitySample{}
			}
			c.EgressTS.CCErrors = outCC
		}
		if fcStr == "" {
			c.FaultCode = model.FaultHealthy
			c.FaultLayer = "none"
		} else {
			c.FaultCode = model.FaultCode(fcStr)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// QueryHostTimeline returns Layer 2 host health samples in [fromTS, toTS].
func (s *Store) QueryHostTimeline(ctx context.Context, nodeID string, fromTS, toTS int64, maxPoints int) ([]model.HostSample, error) {
	if maxPoints <= 0 {
		maxPoints = 900
	}
	span := toTS - fromTS
	bucket := int64(1)
	if span > int64(maxPoints)*2 {
		bucket = span / int64(maxPoints)
		if bucket < 1 {
			bucket = 1
		}
	}

	var rows *sql.Rows
	var err error
	if bucket == 1 {
		rows, err = s.db.QueryContext(ctx, `
SELECT ts, node_id, cpu_percent, mem_percent, net_rx_mbps, net_tx_mbps,
	udp_rcvbuf_errors, udp_in_errors, udp_sndbuf_errors, load1
FROM host_samples
WHERE node_id = ? AND ts >= ? AND ts <= ?
ORDER BY ts ASC`, nodeID, fromTS, toTS)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT (ts / ?) * ? AS bucket_ts, node_id,
	MAX(cpu_percent), MAX(mem_percent), AVG(net_rx_mbps), AVG(net_tx_mbps),
	SUM(udp_rcvbuf_errors), SUM(udp_in_errors), SUM(udp_sndbuf_errors), MAX(load1)
FROM host_samples
WHERE node_id = ? AND ts >= ? AND ts <= ?
GROUP BY bucket_ts
ORDER BY bucket_ts ASC`, bucket, bucket, nodeID, fromTS, toTS)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.HostSample
	for rows.Next() {
		var h model.HostSample
		if err := rows.Scan(
			&h.Timestamp, &h.NodeID, &h.CPUPercent, &h.MemPercent,
			&h.NetRxMbps, &h.NetTxMbps, &h.UDPRcvbufErrors,
			&h.UDPInErrors, &h.UDPSndbufErrors, &h.Load1,
		); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// OpenFaultEvent inserts a new active incident record and returns its ID.
func (s *Store) OpenFaultEvent(ctx context.Context, ev model.FaultEvent) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
INSERT INTO fault_events (
	start_ts, end_ts, node_id, signal_group_id, signal_name, channel_id, role,
	severity, fault_code, fault_layer, summary, protected_by
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.StartTS, ev.EndTS, ev.NodeID, ev.SignalGroupID, ev.SignalName,
		ev.ChannelID, ev.Role, string(ev.Severity), string(ev.FaultCode),
		ev.FaultLayer, ev.Summary, ev.ProtectedBy,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// CloseFaultEvent marks an incident closed at endTS.
func (s *Store) CloseFaultEvent(ctx context.Context, id, endTS int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE fault_events SET end_ts = ? WHERE id = ? AND end_ts = 0`, endTS, id)
	return err
}

// QueryFaultEvents lists fault events overlapping [fromTS, toTS], optionally filtered by signalGroupID.
func (s *Store) QueryFaultEvents(ctx context.Context, signalGroupID string, fromTS, toTS int64, limit int) ([]model.FaultEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	var rows *sql.Rows
	var err error
	if signalGroupID != "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, start_ts, end_ts, node_id, signal_group_id, signal_name, channel_id, role,
	severity, fault_code, fault_layer, summary, protected_by
FROM fault_events
WHERE signal_group_id = ? AND start_ts <= ? AND (end_ts = 0 OR end_ts >= ?)
ORDER BY start_ts DESC LIMIT ?`, signalGroupID, toTS, fromTS, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, start_ts, end_ts, node_id, signal_group_id, signal_name, channel_id, role,
	severity, fault_code, fault_layer, summary, protected_by
FROM fault_events
WHERE start_ts <= ? AND (end_ts = 0 OR end_ts >= ?)
ORDER BY start_ts DESC LIMIT ?`, toTS, fromTS, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.FaultEvent
	for rows.Next() {
		var ev model.FaultEvent
		var sevStr, fcStr string
		if err := rows.Scan(
			&ev.ID, &ev.StartTS, &ev.EndTS, &ev.NodeID, &ev.SignalGroupID,
			&ev.SignalName, &ev.ChannelID, &ev.Role, &sevStr, &fcStr,
			&ev.FaultLayer, &ev.Summary, &ev.ProtectedBy,
		); err != nil {
			return nil, err
		}
		ev.Severity = model.GroupSeverity(sevStr)
		ev.FaultCode = model.FaultCode(fcStr)
		out = append(out, ev)
	}
	return out, rows.Err()
}

// InsertAudit records an operator action such as safe single-channel restart or config edit.
func (s *Store) InsertAudit(ctx context.Context, entry model.AuditEntry) error {
	if entry.Timestamp == 0 {
		entry.Timestamp = time.Now().Unix()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO audit_logs (ts, username, node_id, action, target, detail)
VALUES (?, ?, ?, ?, ?, ?)`,
		entry.Timestamp, entry.Username, entry.NodeID, entry.Action, entry.Target, entry.Detail,
	)
	return err
}

// QueryAudit returns recent operator audit entries.
func (s *Store) QueryAudit(ctx context.Context, limit int) ([]model.AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, ts, username, node_id, action, target, detail
FROM audit_logs ORDER BY ts DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.AuditEntry
	for rows.Next() {
		var e model.AuditEntry
		if err := rows.Scan(&e.ID, &e.Timestamp, &e.Username, &e.NodeID, &e.Action, &e.Target, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PruneOlderThan deletes telemetry and closed events older than cutoffTS (e.g., 7 days ago).
func (s *Store) PruneOlderThan(ctx context.Context, cutoffTS int64) (int64, error) {
	var total int64
	queries := []string{
		`DELETE FROM channel_samples WHERE ts < ?`,
		`DELETE FROM host_samples WHERE ts < ?`,
		`DELETE FROM fault_events WHERE end_ts > 0 AND end_ts < ?`,
		`DELETE FROM audit_logs WHERE ts < ?`,
	}
	for _, q := range queries {
		res, err := s.db.ExecContext(ctx, q, cutoffTS)
		if err != nil {
			return total, err
		}
		if n, err := res.RowsAffected(); err == nil {
			total += n
		}
	}
	return total, nil
}
