package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// v4ExtBlob persists structured V4.0.1 telemetry payloads cleanly alongside numeric SQLite columns
// without schema bloat, preserving bidirectional Bonding, MPEG-TS CC details, and latency percentiles.
type v4ExtBlob struct {
	DiagnosticObservations  model.DiagnosticObservations `json:"diagnostic_observations,omitempty"`
	AppIntervalAccounting   *model.AppIntervalAccounting `json:"app_interval_accounting,omitempty"`
	AppConservationKnown    bool                         `json:"app_conservation_known,omitempty"`
	QueueDropClasses        *model.QueueDropClasses      `json:"queue_drop_classes,omitempty"`
	RelayIntervalBounds     *model.RelayIntervalBounds   `json:"relay_interval_bounds,omitempty"`
	ConnectionChanges       *model.ConnectionCounts      `json:"connection_changes,omitempty"`
	ConnectionTotals        *model.ConnectionCounts      `json:"connection_totals,omitempty"`
	ProtocolCountersVersion int                          `json:"protocol_counters_version,omitempty"`
	SrcProtocolPackets      int64                        `json:"src_protocol_packets,omitempty"`
	DstProtocolPackets      int64                        `json:"dst_protocol_packets,omitempty"`
	DstTSBPDMs              float64                      `json:"dst_tsbpd_ms,omitempty"`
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

func encodeV4Ext(c *model.ChannelSample) string {
	b := v4ExtBlob{
		DiagnosticObservations:  c.DiagnosticObservations,
		AppIntervalAccounting:   c.AppIntervalAccounting,
		AppConservationKnown:    c.AppConservationKnown,
		QueueDropClasses:        c.QueueDropClasses,
		RelayIntervalBounds:     c.RelayIntervalBounds,
		ConnectionChanges:       c.ConnectionChanges,
		ConnectionTotals:        c.ConnectionTotals,
		ProtocolCountersVersion: c.ProtocolCountersVersion,
		SrcProtocolPackets:      c.SrcProtocolPackets,
		DstProtocolPackets:      c.DstProtocolPackets,
		DstTSBPDMs:              c.DstTSBPDMs,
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

func decodeV4Ext(raw []byte, c *model.ChannelSample) {
	if len(raw) == 0 || (len(raw) == 2 && raw[0] == '{' && raw[1] == '}') {
		return
	}
	var b v4ExtBlob
	if err := json.Unmarshal(raw, &b); err != nil {
		return
	}
	applyV4Ext(&b, c)
}

func applyV4Ext(b *v4ExtBlob, c *model.ChannelSample) {
	c.DiagnosticObservations = b.DiagnosticObservations
	c.QueueDropClasses = b.QueueDropClasses
	c.RelayIntervalBounds = b.RelayIntervalBounds
	c.ConnectionChanges = b.ConnectionChanges
	c.ConnectionTotals = b.ConnectionTotals
	c.ProtocolCountersVersion = b.ProtocolCountersVersion
	c.SrcProtocolPackets = b.SrcProtocolPackets
	c.DstProtocolPackets = b.DstProtocolPackets
	c.DstTSBPDMs = b.DstTSBPDMs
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
	c.SyncLegacyBonding()
	c.IngestTS = b.IngestTS
	c.EgressTS = b.EgressTS
	c.EngineLatency = b.EngineLatency
}

func mergeDiagnosticHistory(raw []byte) (model.DiagnosticObservations, error) {
	var observations []model.DiagnosticObservations
	if err := json.Unmarshal(raw, &observations); err != nil {
		return nil, err
	}
	var out model.DiagnosticObservations
	for _, observed := range observations {
		for code, span := range observed {
			if out == nil {
				out = make(model.DiagnosticObservations)
			}
			if prev, ok := out[code]; ok {
				span.FirstTS = min(prev.FirstTS, span.FirstTS)
				span.LastTS = max(prev.LastTS, span.LastTS)
			}
			out[code] = span
		}
	}
	return out, nil
}

// Store wraps a pure-Go SQLite database in WAL mode for 7-day telemetry and evidence retention.
type Store struct {
	db      *sql.DB
	reader  *sql.DB
	history *historyWorker
}

// Open initializes (or opens) the SQLite database at path (":memory:" allowed for tests).
func Open(path string) (*Store, error) {
	return openStore(path, true)
}

func openStore(path string, warmHistory bool) (*Store, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	writerDSN := path
	readDSN := path
	if path != ":memory:" {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("resolve db path: %w", err)
		}
		uriPath := filepath.ToSlash(abs)
		if !strings.HasPrefix(uriPath, "/") {
			uriPath = "/" + uriPath
		}
		base := (&url.URL{Scheme: "file", Path: uriPath}).String()
		writerDSN = base + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(67108864)&_pragma=cache_size(-16000)&_pragma=temp_store(MEMORY)"
		readDSN = base + "?mode=ro&_pragma=busy_timeout(5000)&_pragma=cache_size(-16000)&_pragma=temp_store(MEMORY)"
	}
	db, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite writer: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &Store{db: db, reader: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != ":memory:" {
		reader, err := sql.Open("sqlite", readDSN)
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open sqlite readers: %w", err)
		}
		reader.SetMaxOpenConns(2)
		reader.SetMaxIdleConns(2)
		if err := reader.Ping(); err != nil {
			_ = reader.Close()
			_ = db.Close()
			return nil, fmt.Errorf("open sqlite readers: %w", err)
		}
		s.reader = reader
		if _, err := db.Exec(historySchema); err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("create history rollups: %w", err)
		}
		if warmHistory {
			s.startHistoryWorker()
		}
	}
	return s, nil
}

// Close closes the reader pool and the serialized writer.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if s.history != nil {
		s.history.cancel()
		<-s.history.done
	}
	if s.reader != s.db {
		return errors.Join(s.reader.Close(), s.db.Close())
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

CREATE TABLE IF NOT EXISTS signal_stats_resets (
	signal_group_id TEXT PRIMARY KEY,
	reset_ts INTEGER NOT NULL,
	updated_by TEXT NOT NULL DEFAULT ''
);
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
		for i := range channels {
			c := &channels[i]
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

	if err := tx.Commit(); err != nil {
		return err
	}
	s.queueHistoryWarm(channels)
	return nil
}

// QueryChannelTimeline returns channel samples in [fromTS, toTS], automatically downsampling
// to at most maxPoints points while preserving exact summed numerator/denominator counts and short-window peaks.
func (s *Store) QueryChannelTimeline(ctx context.Context, nodeID, channelID string, fromTS, toTS int64, maxPoints int) ([]model.ChannelSample, error) {
	bucket := timelineBucketWidth(fromTS, toTS, maxPoints)
	if s.reader != s.db && historyLookback(bucket) > 0 && fromTS >= 0 && fromTS <= toTS && toTS <= math.MaxInt64-96 {
		return s.queryHistoryRollups(ctx, nodeID, channelID, fromTS, toTS, bucket)
	}
	return queryChannelIntervalStream(ctx, s.reader, nodeID, channelID, fromTS, toTS, bucket)
}

func timelineBucketWidth(fromTS, toTS int64, maxPoints int) int64 {
	if maxPoints <= 0 {
		maxPoints = 900
	}
	if toTS <= fromTS {
		return 1
	}
	span := uint64(toTS) - uint64(fromTS)
	if span < 1 {
		span = 1
	}
	limit := uint64(maxPoints)
	bucket := uint64(1)
	if span > limit*2 {
		bucket = span / limit
		if bucket < 1 {
			bucket = 1
		}
	}
	if bucket > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(bucket)
}

type timelineReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func queryChannelInterval(ctx context.Context, reader timelineReader, nodeID, channelID string, fromTS, toTS, bucket int64, bucketSQL string) ([]model.ChannelSample, error) {
	var rows *sql.Rows
	var err error
	if bucket == 1 {
		rows, err = reader.QueryContext(ctx, channelRowsSQL, nodeID, channelID, fromTS, toTS)
	} else {
		rows, err = reader.QueryContext(ctx, bucketSQL, bucket, bucket, nodeID, channelID, fromTS, toTS)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var capHint int
	if bucket > 0 && toTS >= fromTS {
		est := (toTS-fromTS)/bucket + 1
		if est > 1024 {
			est = 1024
		}
		capHint = int(est)
	}
	var out []model.ChannelSample
	if capHint > 0 {
		out = make([]model.ChannelSample, 0, capHint)
	}

	var (
		c                                        model.ChannelSample
		h                                        model.TimelineBucket
		modeStr, fcStr                           string
		srcConn, dstConn, hasStats, enc          int
		bufCap, consOK                           int
		inCC, outCC                              int64
		extJSON, ingestEvidence, egressEvidence  sql.RawBytes
		inHistoryTS, outHistoryTS                sql.RawBytes
		diagnosticHistory                        sql.RawBytes
	)
	hasDiagHistory := bucket > 1 && bucketSQL == historyBucketsSQL
	columns := make([]any, 0, 81)
	columns = append(columns,
		&c.Timestamp, &c.NodeID, &c.ChannelID, &modeStr, &c.ProcessState, &c.RestartCount, &c.UptimeSec,
		&srcConn, &c.SrcMbps, &c.SrcRTTMs, &c.SrcPackets, &c.SrcLost, &c.SrcRetrans, &c.SrcDropped, &c.SrcBelated, &c.SrcBytes, &c.SrcBufMs, &c.SrcTSBPDMs, &c.SrcLinkBWMbps, &c.SrcMaxBWMbps, &c.SrcReconnects, &c.SrcPeerIP,
		&dstConn, &c.DstMbps, &c.DstRTTMs, &c.DstPackets, &c.DstLost, &c.DstRetrans, &c.DstDropped, &c.DstNAKCount, &c.DstBytes, &c.DstBufMs, &c.DstLinkBWMbps, &c.DstMaxBWMbps, &c.DstReconnects, &c.DstPeerIP,
		&c.PathMedium, &hasStats, &enc, &c.VideoFPS, &c.AppSentPkts, &c.AppSendErrs, &c.AppQueueDrops, &bufCap, &fcStr, &c.FaultLayer, &c.FaultSummary,
		&c.InstanceID, &c.SampledAtMs, &c.FetchedAtMs, &c.StoredAtMs, &c.IngestPathMbps, &c.EgressPathMbps,
		&c.AppRxOKPkts, &c.AppRxOKBytes, &c.AppSentBytes, &c.AppSendErrBytes, &c.AppQueueDropBytes,
		&c.AppReconnectFlushPkts, &c.AppReconnectFlushBytes, &c.AppRxErrors, &c.AppConnectErrors,
		&consOK, &c.QueuePeak, &inCC, &outCC,
		&c.PeakSrcLost, &c.PeakSrcDropped, &c.PeakDstDropped, &c.PeakTSCCErrors, &extJSON,
	)
	if bucket > 1 {
		columns = append(columns, &h.Samples, &h.NativeSamples, &h.AppConservationSamples, &h.LatestTS, &h.FaultTS, &h.InstanceChanged, &ingestEvidence, &egressEvidence, &inHistoryTS, &outHistoryTS)
		if hasDiagHistory {
			columns = append(columns, &diagnosticHistory)
		}
	}

	for rows.Next() {
		c = model.ChannelSample{}
		if bucket > 1 {
			h = model.TimelineBucket{}
		}
		if err := rows.Scan(columns...); err != nil {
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
		if hasDiagHistory && len(diagnosticHistory) > 0 {
			c.DiagnosticObservations, err = mergeDiagnosticHistory(diagnosticHistory)
			if err != nil {
				return nil, fmt.Errorf("decode diagnostic history: %w", err)
			}
		}
		if bucket > 1 {
			if err := json.Unmarshal(ingestEvidence, &h.IngestEvidence); err != nil {
				return nil, fmt.Errorf("decode ingest history evidence: %w", err)
			}
			if err := json.Unmarshal(egressEvidence, &h.EgressEvidence); err != nil {
				return nil, fmt.Errorf("decode egress history evidence: %w", err)
			}
			if len(inHistoryTS) > 0 {
				if err := json.Unmarshal(inHistoryTS, &h.IngestTS); err != nil {
					return nil, fmt.Errorf("decode ingest TS history: %w", err)
				}
			}
			if len(outHistoryTS) > 0 {
				if err := json.Unmarshal(outHistoryTS, &h.EgressTS); err != nil {
					return nil, fmt.Errorf("decode egress TS history: %w", err)
				}
			}
			hc := h
			c.TimelineBucket = &hc
		} else {
			if inCC > 0 || c.IngestTS != nil {
				if c.IngestTS == nil {
					c.IngestTS = &model.TSContinuitySample{}
				}
				c.IngestTS.CCErrors = inCC
			}
			if outCC > 0 || c.EgressTS != nil {
				if c.EgressTS == nil {
					c.EgressTS = &model.TSContinuitySample{}
				}
				c.EgressTS.CCErrors = outCC
			}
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
	bucket := timelineBucketWidth(fromTS, toTS, maxPoints)

	var rows *sql.Rows
	var err error
	if bucket == 1 {
		rows, err = s.reader.QueryContext(ctx, `
SELECT ts, node_id, cpu_percent, mem_percent, net_rx_mbps, net_tx_mbps,
	udp_rcvbuf_errors, udp_in_errors, udp_sndbuf_errors, load1
FROM host_samples
WHERE node_id = ? AND ts >= ? AND ts <= ?
ORDER BY ts ASC`, nodeID, fromTS, toTS)
	} else {
		rows, err = s.reader.QueryContext(ctx, `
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

// UpdateFaultEventSeverity persists severity escalations on an open incident.
func (s *Store) UpdateFaultEventSeverity(ctx context.Context, id int64, sev model.GroupSeverity, summary string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE fault_events SET severity = ?, summary = ? WHERE id = ? AND end_ts = 0`, string(sev), summary, id)
	return err
}

// CloseOrphanFaultEvents closes any unclosed incidents left over from a previous daemon run.
func (s *Store) CloseOrphanFaultEvents(ctx context.Context, endTS int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE fault_events SET end_ts = ? WHERE end_ts = 0`, endTS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// QueryFaultEvents lists fault events overlapping [fromTS, toTS], optionally filtered by signalGroupID.
func (s *Store) QueryFaultEvents(ctx context.Context, signalGroupID string, fromTS, toTS int64, limit int) ([]model.FaultEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	query := `
SELECT id, start_ts, end_ts, node_id, signal_group_id, signal_name, channel_id, role,
	severity, fault_code, fault_layer, summary, protected_by
FROM fault_events
WHERE `
	args := make([]any, 0, 4)
	if signalGroupID != "" {
		query += `signal_group_id = ? AND `
		args = append(args, signalGroupID)
	}
	query += `start_ts <= ? AND (end_ts = 0 OR end_ts >= ?)
ORDER BY start_ts DESC LIMIT ?`
	args = append(args, toTS, fromTS, limit)

	rows, err := s.reader.QueryContext(ctx, query, args...)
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
	rows, err := s.reader.QueryContext(ctx, `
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

const pruneBatchLimit = 2000

func (s *Store) pruneBatched(ctx context.Context, query string, cutoffTS int64) (int64, error) {
	var deleted int64
	for {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		res, err := s.db.ExecContext(ctx, query, cutoffTS)
		if err != nil {
			return deleted, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += n
		if n < pruneBatchLimit {
			return deleted, nil
		}
		// Yield briefly between bounded batches so concurrent 2s InsertSamples writers can interleave.
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return deleted, ctx.Err()
		case <-timer.C:
		}
	}
}

// PruneOlderThan deletes telemetry and closed events older than cutoffTS (e.g., 7 days ago)
// in bounded batches so bulk cleanup never starves concurrent writes, cleans expired orphaned
// rollup buckets on file-backed stores, and performs WAL/planner maintenance.
func (s *Store) PruneOlderThan(ctx context.Context, cutoffTS int64) (int64, error) {
	var total int64
	queries := []string{
		`DELETE FROM channel_samples WHERE rowid IN (SELECT rowid FROM channel_samples WHERE ts < ? LIMIT 2000)`,
		`DELETE FROM host_samples WHERE rowid IN (SELECT rowid FROM host_samples WHERE ts < ? LIMIT 2000)`,
		`DELETE FROM fault_events WHERE id IN (SELECT id FROM fault_events WHERE end_ts > 0 AND end_ts < ? LIMIT 2000)`,
		`DELETE FROM audit_logs WHERE id IN (SELECT id FROM audit_logs WHERE ts < ? LIMIT 2000)`,
	}
	for _, q := range queries {
		n, err := s.pruneBatched(ctx, q, cutoffTS)
		total += n
		if err != nil {
			return total, err
		}
	}
	var rollupsDeleted int64
	if s.reader != s.db {
		// Clean fully expired/orphaned rollups (e.g. removed channels); straddling buckets
		// whose raw rows were deleted above are already invalidated by AFTER DELETE triggers.
		res, err := s.db.ExecContext(ctx, `DELETE FROM history_rollup_v1 WHERE bucket_ts + bucket_seconds <= ?`, cutoffTS)
		if err != nil {
			return total, err
		}
		if n, err := res.RowsAffected(); err == nil {
			rollupsDeleted = n
		}
	}
	if s.reader != s.db && (total > 0 || rollupsDeleted > 0) {
		_, _ = s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
		_, _ = s.db.ExecContext(ctx, "PRAGMA optimize")
	}
	return total, nil
}

// SetStatsReset persists a per-signal manual statistics reset timestamp without modifying telemetry history.
func (s *Store) SetStatsReset(ctx context.Context, groupID string, resetTS int64, updatedBy string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO signal_stats_resets (signal_group_id, reset_ts, updated_by)
VALUES (?, ?, ?)
ON CONFLICT(signal_group_id) DO UPDATE SET
	reset_ts = excluded.reset_ts,
	updated_by = excluded.updated_by`,
		groupID, resetTS, updatedBy,
	)
	return err
}

// ClearStatsReset removes the persisted manual statistics reset point for a signal group.
func (s *Store) ClearStatsReset(ctx context.Context, groupID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM signal_stats_resets WHERE signal_group_id = ?`, groupID)
	return err
}

// LoadStatsResets returns all persisted positive per-signal reset timestamps.
func (s *Store) LoadStatsResets(ctx context.Context) (map[string]int64, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT signal_group_id, reset_ts FROM signal_stats_resets WHERE reset_ts > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]int64)
	for rows.Next() {
		var id string
		var ts int64
		if err := rows.Scan(&id, &ts); err != nil {
			return nil, err
		}
		out[id] = ts
	}
	return out, rows.Err()
}

