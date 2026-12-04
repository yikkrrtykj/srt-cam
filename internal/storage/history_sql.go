package storage

const channelRowsSQL = `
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
ORDER BY ts ASC, rowid ASC`
