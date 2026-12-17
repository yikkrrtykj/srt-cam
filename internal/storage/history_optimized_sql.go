package storage

// The ordered scan keeps the window projection on the channel/time index. Resolve
// the three representative row identities with narrow index probes per bucket.
// Keep the raw JSON text and latest-only fields out of the window sorter.
const historyBucketsSQL = `
WITH bucket_samples AS (
	SELECT rowid AS sample_row, ts, (ts / ?1) * ?2 AS bucket_ts,
		has_native_stats, instance_id, src_connected, dst_connected, src_mbps, dst_mbps, src_rtt_ms, dst_rtt_ms,
		src_packets, src_lost, src_retrans, src_dropped, src_belated, src_bytes, src_reconnects,
		dst_packets, dst_lost, dst_retrans, dst_dropped, dst_nak_count, dst_bytes, dst_reconnects,
		app_sent_pkts, app_send_errs, app_queue_drops, app_rx_ok_pkts, app_rx_ok_bytes,
		app_sent_bytes, app_send_err_bytes, app_queue_drop_bytes, app_reconnect_flush_pkts,
		app_reconnect_flush_bytes, app_rx_errors, app_connect_errors, queue_peak,
		ingest_ts_cc_errors, egress_ts_cc_errors,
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
		END AS fault_rank,
		CASE WHEN json_valid(v4_ext_json) THEN jsonb(v4_ext_json) ELSE jsonb('{}') END AS ext
	FROM channel_samples
	WHERE node_id = ?3 AND channel_id = ?4 AND ts >= ?5 AND ts <= ?6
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
		LAG(jsonb_extract(ext, '$.relay_interval_bounds')) OVER sample_order AS previous_bounds,
		LAG(bucket_ts) OVER sample_order AS previous_bucket
	FROM bucket_samples
	WINDOW sample_order AS (ORDER BY ts, sample_row)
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
	SELECT bucket_ts, MIN(ts) AS first_ts, MAX(ts) AS latest_ts, MAX(fault_rank) AS fault_rank,
		COALESCE(
			MAX(CASE WHEN fault_rank = 5 THEN ts END),
			MAX(CASE WHEN fault_rank = 4 THEN ts END),
			MAX(CASE WHEN fault_rank = 3 THEN ts END),
			MAX(CASE WHEN fault_rank = 2 THEN ts END),
			MAX(ts)
		) AS fault_ts,
		COUNT(*) AS sample_count,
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
		COUNT(CASE WHEN ingest_status = 'unavailable' AND native_valid AND contract_version = 1 AND ingest_group = 0
			AND src_connected = 0 AND src_mbps = 0 AND src_packets = 0 AND src_bytes = 0 AND src_lost = 0
			AND src_retrans = 0 AND src_dropped = 0 AND src_belated = 0 AND COALESCE(json_extract(ext, '$.src_protocol_packets'), 0) = 0
			THEN 1 END) AS ingest_idle_samples,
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
		COUNT(CASE WHEN egress_status = 'unavailable' AND native_valid AND contract_version = 1 AND egress_group = 0
			AND dst_connected = 0 AND dst_mbps = 0 AND dst_packets = 0 AND dst_bytes = 0 AND dst_lost = 0
			AND dst_retrans = 0 AND dst_dropped = 0 AND dst_nak_count = 0 AND COALESCE(json_extract(ext, '$.dst_protocol_packets'), 0) = 0
			THEN 1 END) AS egress_idle_samples,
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
		SUM(CASE WHEN previous_bucket = bucket_ts AND previous_bounds IS NOT NULL AND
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
		MAX(CASE WHEN native_valid THEN ingest_ts_cc_errors + egress_ts_cc_errors ELSE 0 END) AS peak_cc,
		json_group_array(json_extract(ext, '$.diagnostic_observations')) FILTER (
			WHERE json_type(ext, '$.diagnostic_observations') = 'object') AS diagnostic_observations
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
		'idle_samples', CASE WHEN a.protocol_counters_version = 1 AND a.native_count = a.sample_count
			AND a.ingest_group_samples = 0 AND a.ingest_comparable_samples < a.sample_count THEN a.ingest_idle_samples END,
		'group_samples', a.ingest_group_samples, 'group_drop_samples', a.ingest_group_drop_samples,
		'group_drop_pkts', a.ingest_group_drop_pkts,
		'single_lost', a.ingest_single_lost, 'single_retrans', a.ingest_single_retrans, 'single_dropped', a.ingest_single_dropped, 'single_belated', a.ingest_single_belated,
		'ts_observed_samples', a.ingest_ts_observed),
	json_object('single_samples', a.egress_single_samples, 'comparable_samples', a.egress_comparable_samples,
		'idle_samples', CASE WHEN a.protocol_counters_version = 1 AND a.native_count = a.sample_count
			AND a.egress_group_samples = 0 AND a.egress_comparable_samples < a.sample_count THEN a.egress_idle_samples END,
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
		'partial_ts_bytes', a.egress_partial_ts_bytes) END,
	NULLIF(a.diagnostic_observations, '[]')
FROM aggregate AS a
JOIN channel_samples AS l ON l.rowid = (
	SELECT rowid FROM channel_samples WHERE node_id = ?3 AND channel_id = ?4 AND ts = a.latest_ts
	ORDER BY rowid DESC LIMIT 1
)
JOIN channel_samples AS o ON o.rowid = (
	SELECT rowid FROM channel_samples WHERE node_id = ?3 AND channel_id = ?4 AND ts = a.first_ts
	ORDER BY rowid LIMIT 1
)
JOIN channel_samples AS f ON f.rowid = CASE
	WHEN a.fault_rank = 1 THEN l.rowid
	ELSE (
		SELECT z.rowid FROM channel_samples AS z
		WHERE z.node_id = ?3 AND z.channel_id = ?4 AND z.ts = a.fault_ts
			AND (CASE z.fault_code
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
			END) = a.fault_rank
		ORDER BY z.rowid DESC LIMIT 1
	)
END
ORDER BY a.bucket_ts ASC`
