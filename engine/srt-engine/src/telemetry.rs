use std::collections::VecDeque;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Mutex;
use std::time::{Instant, SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};
use srt_sys::*;

use crate::srt::{bistats_raw, SocketBufInspect, SrtSocket};

pub const ENGINE_VERSION: &str = concat!("srt-engine/", env!("CARGO_PKG_VERSION"));

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct StatsSnapshot {
    pub engine_version: String,
    pub srt_version: String,
    pub channel_id: String,
    pub ts_unix: i64,
    pub uptime_sec: i64,
    pub sample_seq: u64,
    pub video_fps: f64,
    pub preview_viewers: usize,
    pub ingest: LegStatsSnapshot,
    pub egress: LegStatsSnapshot,
    pub app: AppEgressSnapshot,
    pub socket_buf: SocketBufSnapshot,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct LegStatsSnapshot {
    pub connected: bool,
    pub peer_ip: String,
    pub encrypted: bool,
    pub is_bonding: bool,
    pub bonding_mode: String,
    pub reconnects_total: u64,
    pub mbps: f64,
    pub rtt_ms: f64,
    pub buf_ms: f64,
    pub tsbpd_ms: f64,
    pub link_bw_mbps: f64,
    pub max_bw_mbps: f64,
    pub pkt_total: u64,
    pub pkt_unique_total: u64,
    pub byte_total: u64,
    pub byte_unique_total: u64,
    pub pkt_lost_total: u64,
    pub pkt_retrans_total: u64,
    pub pkt_dropped_total: u64,
    pub pkt_belated_total: u64,
    pub pkt_nak_total: u64,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub bonding_members: Vec<BondingMemberSnapshot>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct BondingMemberSnapshot {
    pub socket_id: i32,
    pub peer_ip: String,
    pub status: String,
    pub weight: u16,
    pub rtt_ms: f64,
    pub mbps: f64,
    pub pkt_lost_total: u64,
    pub pkt_dropped_total: u64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct AppEgressSnapshot {
    pub sent_ok_pkts: u64,
    pub sent_ok_bytes: u64,
    pub send_err_pkts: u64,
    pub queue_drop_pkts: u64,
    pub queue_depth: usize,
    pub queue_cap: usize,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub last_error: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct SocketBufSnapshot {
    pub src_req_bytes: i64,
    pub src_eff_bytes: i64,
    pub dst_req_bytes: i64,
    pub dst_eff_bytes: i64,
    pub capped: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct HealthSnapshot {
    pub ok: bool,
    pub flowing: bool,
    pub packets: u64,
    pub bytes: u64,
    pub viewers: usize,
    pub video_fps: f64,
    pub engine_version: String,
}

/// 3-second sliding byte-rate window so CBR broadcast streams display rock-steady Mb/s.
struct RateWindow {
    samples: VecDeque<(Instant, u64)>,
}

impl RateWindow {
    fn new() -> Self {
        Self {
            samples: VecDeque::with_capacity(16),
        }
    }

    fn clear(&mut self) {
        self.samples.clear();
    }

    fn record(&mut self, now: Instant, total_bytes: u64) -> f64 {
        self.samples.push_back((now, total_bytes));
        while self.samples.len() > 2 {
            if let Some(&(t0, _)) = self.samples.front() {
                if now.duration_since(t0).as_secs_f64() > 3.5 {
                    self.samples.pop_front();
                    continue;
                }
            }
            break;
        }
        if self.samples.len() < 2 {
            return 0.0;
        }
        let (t0, b0) = self.samples.front().copied().unwrap();
        let dt = now.duration_since(t0).as_secs_f64();
        if dt <= 0.05 || total_bytes < b0 {
            return 0.0;
        }
        let mbps = ((total_bytes - b0) as f64 * 8.0) / (dt * 1_000_000.0);
        (mbps * 100.0).round() / 100.0
    }
}

struct LegAccumulator {
    snap: LegStatsSnapshot,
    rate_win: RateWindow,
    /// Per-member last known total bytes for bonding member bitrate estimation.
    member_prev: std::collections::HashMap<SRTSOCKET, (Instant, u64)>,
}

impl LegAccumulator {
    fn new() -> Self {
        Self {
            snap: LegStatsSnapshot::default(),
            rate_win: RateWindow::new(),
            member_prev: std::collections::HashMap::new(),
        }
    }

    fn on_connected(
        &mut self,
        peer_ip: String,
        encrypted: bool,
        is_bonding: bool,
        bonding_mode: String,
    ) {
        self.snap.connected = true;
        self.snap.peer_ip = peer_ip;
        self.snap.encrypted = encrypted;
        self.snap.is_bonding = is_bonding;
        self.snap.bonding_mode = bonding_mode;
        self.snap.reconnects_total += 1;
        self.rate_win.clear();
        self.member_prev.clear();
    }

    fn on_disconnected(&mut self) {
        self.snap.connected = false;
        self.snap.peer_ip.clear();
        self.snap.encrypted = false;
        self.snap.is_bonding = false;
        self.snap.bonding_mode.clear();
        self.snap.mbps = 0.0;
        self.snap.rtt_ms = 0.0;
        self.snap.buf_ms = 0.0;
        self.snap.tsbpd_ms = 0.0;
        self.snap.link_bw_mbps = 0.0;
        self.snap.max_bw_mbps = 0.0;
        self.snap.bonding_members.clear();
        self.rate_win.clear();
        self.member_prev.clear();
    }

    /// Poll `srt_bistats(..., clear=true, instantaneous=true)` on the active socket (or every member
    /// of an active `SRT_GROUP`) and fold interval deltas into monotonically increasing cumulative totals.
    fn sample_socket(&mut self, sock: &SrtSocket, is_ingest: bool, now: Instant) {
        if !self.snap.connected {
            return;
        }
        if sock.is_group() {
            self.sample_group(sock, is_ingest, now);
            return;
        }
        let Ok(st) = sock.bistats(true, true) else {
            return;
        };
        self.fold_single_stats(&st, is_ingest);
        self.snap.rtt_ms = round1(st.msRTT.max(0.0));
        self.snap.link_bw_mbps = round2(st.mbpsBandwidth.max(0.0));
        self.snap.max_bw_mbps = round2(st.mbpsMaxBW.max(0.0));
        if is_ingest {
            self.snap.buf_ms = f64::from(st.msRcvBuf.max(0));
            self.snap.tsbpd_ms = f64::from(st.msRcvTsbPdDelay.max(0));
        } else {
            self.snap.buf_ms = f64::from(st.msSndBuf.max(0));
            self.snap.tsbpd_ms = f64::from(st.msSndTsbPdDelay.max(0));
        }
        let avg_mbps = self.rate_win.record(now, self.snap.byte_total);
        if avg_mbps > 0.0 {
            self.snap.mbps = avg_mbps;
        } else {
            let instant_rate = if is_ingest {
                st.mbpsRecvRate
            } else {
                st.mbpsSendRate
            };
            self.snap.mbps = round2(instant_rate.max(0.0));
        }
    }

    fn sample_group(&mut self, sock: &SrtSocket, is_ingest: bool, now: Instant) {
        let Ok(members) = sock.group_data() else {
            return;
        };
        let mut out_members = Vec::with_capacity(members.len());
        let mut best_rtt = f64::INFINITY;
        let mut sum_buf_ms = 0.0f64;
        let mut buf_count = 0usize;
        let mut max_tsbpd = 0.0f64;
        let mut sum_link_bw = 0.0f64;
        let mut max_bw = 0.0f64;
        let mut active_peer = String::new();

        for m in &members {
            let mut m_snap = BondingMemberSnapshot {
                socket_id: m.socket_id,
                peer_ip: m.peer_ip.clone(),
                status: m.status_str().to_string(),
                weight: m.weight,
                ..Default::default()
            };
            if m.member_state == SRT_GST_RUNNING && active_peer.is_empty() && !m.peer_ip.is_empty()
            {
                active_peer = m.peer_ip.clone();
            }

            if matches!(m.sock_state, SRTS_CONNECTED | SRTS_CLOSING | SRTS_BROKEN) {
                if let Ok(st) = bistats_raw(m.socket_id, true, true) {
                    self.fold_single_stats(&st, is_ingest);
                    m_snap.rtt_ms = round1(st.msRTT.max(0.0));
                    if is_ingest {
                        m_snap.pkt_lost_total = st.pktRcvLossTotal.max(0) as u64;
                        m_snap.pkt_dropped_total = st.pktRcvDropTotal.max(0) as u64;
                    } else {
                        m_snap.pkt_lost_total = st.pktSndLossTotal.max(0) as u64;
                        m_snap.pkt_dropped_total = st.pktSndDropTotal.max(0) as u64;
                    }

                    let cur_bytes = if is_ingest {
                        st.byteRecvTotal
                    } else {
                        st.byteSentTotal
                    };
                    if let Some((prev_t, prev_b)) = self.member_prev.insert(m.socket_id, (now, cur_bytes)) {
                        let dt = now.duration_since(prev_t).as_secs_f64();
                        if dt > 0.05 && cur_bytes >= prev_b {
                            m_snap.mbps = round2(((cur_bytes - prev_b) as f64 * 8.0) / (dt * 1_000_000.0));
                        }
                    } else {
                        m_snap.mbps = round2(if is_ingest {
                            st.mbpsRecvRate.max(0.0)
                        } else {
                            st.mbpsSendRate.max(0.0)
                        });
                    }

                    if m.member_state == SRT_GST_RUNNING {
                        if st.msRTT > 0.0 && st.msRTT < best_rtt {
                            best_rtt = st.msRTT;
                        }
                        if is_ingest {
                            sum_buf_ms += f64::from(st.msRcvBuf.max(0));
                            max_tsbpd = max_tsbpd.max(f64::from(st.msRcvTsbPdDelay.max(0)));
                        } else {
                            sum_buf_ms += f64::from(st.msSndBuf.max(0));
                            max_tsbpd = max_tsbpd.max(f64::from(st.msSndTsbPdDelay.max(0)));
                        }
                        buf_count += 1;
                        sum_link_bw += st.mbpsBandwidth.max(0.0);
                        max_bw = max_bw.max(st.mbpsMaxBW.max(0.0));
                    }
                }
            }
            out_members.push(m_snap);
        }

        if !active_peer.is_empty() {
            self.snap.peer_ip = active_peer;
        }
        self.snap.is_bonding = true;
        if self.snap.bonding_mode.is_empty() {
            self.snap.bonding_mode = sock.group_type_str().to_string();
        }
        self.snap.rtt_ms = if best_rtt.is_finite() {
            round1(best_rtt)
        } else {
            0.0
        };
        self.snap.buf_ms = if buf_count > 0 {
            round1(sum_buf_ms / buf_count as f64)
        } else {
            0.0
        };
        self.snap.tsbpd_ms = max_tsbpd;
        self.snap.link_bw_mbps = round2(sum_link_bw);
        self.snap.max_bw_mbps = round2(max_bw);
        self.snap.bonding_members = out_members;
        self.snap.mbps = self.rate_win.record(now, self.snap.byte_total);
    }

    fn fold_single_stats(&mut self, st: &SRT_TRACEBSTATS, is_ingest: bool) {
        if is_ingest {
            self.snap.pkt_total += st.pktRecv.max(0) as u64;
            self.snap.pkt_unique_total += st.pktRecvUnique.max(0) as u64;
            self.snap.byte_total += st.byteRecv;
            self.snap.byte_unique_total += st.byteRecvUnique;
            self.snap.pkt_lost_total += st.pktRcvLoss.max(0) as u64;
            self.snap.pkt_retrans_total += st.pktRcvRetrans.max(0) as u64;
            self.snap.pkt_dropped_total += st.pktRcvDrop.max(0) as u64;
            self.snap.pkt_belated_total += st.pktRcvBelated.max(0) as u64;
            self.snap.pkt_nak_total += st.pktSentNAK.max(0) as u64;
        } else {
            self.snap.pkt_total += st.pktSent.max(0) as u64;
            self.snap.pkt_unique_total += st.pktSentUnique.max(0) as u64;
            self.snap.byte_total += st.byteSent;
            self.snap.byte_unique_total += st.byteSentUnique;
            self.snap.pkt_lost_total += st.pktSndLoss.max(0) as u64;
            self.snap.pkt_retrans_total += st.pktRetrans.max(0) as u64;
            self.snap.pkt_dropped_total += st.pktSndDrop.max(0) as u64;
            self.snap.pkt_nak_total += st.pktRecvNAK.max(0) as u64;
        }
    }
}

/// Shared telemetry store updated by the ingest/egress workers and 500ms stats sampler.
pub struct EngineTelemetry {
    channel_id: String,
    srt_version: String,
    started_at: Instant,
    sample_seq: AtomicU64,

    // Lock-free hot-path counters updated on every forwarded packet
    ingest_app_pkts: AtomicU64,
    ingest_app_bytes: AtomicU64,
    last_ingest_unix: AtomicU64,
    app_sent_ok_pkts: AtomicU64,
    app_sent_ok_bytes: AtomicU64,
    app_send_err_pkts: AtomicU64,

    // Coarse-grained state protected by a short-lived Mutex
    inner: Mutex<TelemetryState>,
}

struct TelemetryState {
    ingest: LegAccumulator,
    egress: LegAccumulator,
    last_send_error: String,
    src_buf: SocketBufInspect,
    dst_buf: SocketBufInspect,
}

impl EngineTelemetry {
    pub fn new(channel_id: String, srt_version: String) -> Self {
        Self {
            channel_id,
            srt_version,
            started_at: Instant::now(),
            sample_seq: AtomicU64::new(0),
            ingest_app_pkts: AtomicU64::new(0),
            ingest_app_bytes: AtomicU64::new(0),
            last_ingest_unix: AtomicU64::new(0),
            app_sent_ok_pkts: AtomicU64::new(0),
            app_sent_ok_bytes: AtomicU64::new(0),
            app_send_err_pkts: AtomicU64::new(0),
            inner: Mutex::new(TelemetryState {
                ingest: LegAccumulator::new(),
                egress: LegAccumulator::new(),
                last_send_error: String::new(),
                src_buf: SocketBufInspect::default(),
                dst_buf: SocketBufInspect::default(),
            }),
        }
    }

    #[inline]
    pub fn record_ingest_packet(&self, bytes: usize, now_unix: u64) {
        self.ingest_app_pkts.fetch_add(1, Ordering::Relaxed);
        self.ingest_app_bytes
            .fetch_add(bytes as u64, Ordering::Relaxed);
        self.last_ingest_unix.store(now_unix, Ordering::Relaxed);
    }

    #[inline]
    pub fn record_egress_send_ok(&self, bytes: usize) {
        self.app_sent_ok_pkts.fetch_add(1, Ordering::Relaxed);
        self.app_sent_ok_bytes
            .fetch_add(bytes as u64, Ordering::Relaxed);
    }

    pub fn record_egress_send_err(&self, err_msg: String) {
        self.app_send_err_pkts.fetch_add(1, Ordering::Relaxed);
        let mut guard = self.inner.lock().unwrap();
        guard.last_send_error = err_msg;
    }

    pub fn set_src_buf(&self, buf: SocketBufInspect) {
        let mut guard = self.inner.lock().unwrap();
        guard.src_buf = buf;
    }

    pub fn set_dst_buf(&self, buf: SocketBufInspect) {
        let mut guard = self.inner.lock().unwrap();
        guard.dst_buf = buf;
    }

    pub fn on_ingest_connected(
        &self,
        peer_ip: String,
        encrypted: bool,
        is_bonding: bool,
        bonding_mode: String,
        buf: SocketBufInspect,
    ) {
        let mut guard = self.inner.lock().unwrap();
        guard
            .ingest
            .on_connected(peer_ip, encrypted, is_bonding, bonding_mode);
        if buf.udp_rcv_eff > 0 {
            guard.src_buf = buf;
        }
    }

    pub fn on_ingest_disconnected(&self, final_sock: Option<&SrtSocket>) {
        let mut guard = self.inner.lock().unwrap();
        if let Some(sock) = final_sock {
            guard.ingest.sample_socket(sock, true, Instant::now());
        }
        guard.ingest.on_disconnected();
    }

    pub fn on_egress_connected(
        &self,
        peer_ip: String,
        encrypted: bool,
        is_bonding: bool,
        bonding_mode: String,
        buf: SocketBufInspect,
    ) {
        let mut guard = self.inner.lock().unwrap();
        guard
            .egress
            .on_connected(peer_ip, encrypted, is_bonding, bonding_mode);
        guard.last_send_error.clear();
        if buf.udp_snd_eff > 0 {
            guard.dst_buf = buf;
        }
    }

    pub fn on_egress_disconnected(&self, final_sock: Option<&SrtSocket>) {
        let mut guard = self.inner.lock().unwrap();
        if let Some(sock) = final_sock {
            guard.egress.sample_socket(sock, false, Instant::now());
        }
        guard.egress.on_disconnected();
    }

    pub fn poll_ingest(&self, sock: &SrtSocket) {
        let mut guard = self.inner.lock().unwrap();
        guard.ingest.sample_socket(sock, true, Instant::now());
    }

    pub fn poll_egress(&self, sock: &SrtSocket) {
        let mut guard = self.inner.lock().unwrap();
        guard.egress.sample_socket(sock, false, Instant::now());
    }

    pub fn is_flowing(&self) -> bool {
        let last = self.last_ingest_unix.load(Ordering::Relaxed);
        if last == 0 {
            return false;
        }
        unix_now_sec().saturating_sub(last) <= 3
    }

    pub fn health_snapshot(&self, video_fps: f64, viewers: usize) -> HealthSnapshot {
        HealthSnapshot {
            ok: true,
            flowing: self.is_flowing(),
            packets: self.ingest_app_pkts.load(Ordering::Relaxed),
            bytes: self.ingest_app_bytes.load(Ordering::Relaxed),
            viewers,
            video_fps,
            engine_version: ENGINE_VERSION.to_string(),
        }
    }

    pub fn stats_snapshot(
        &self,
        video_fps: f64,
        viewers: usize,
        queue_depth: usize,
        queue_cap: usize,
        queue_drop_pkts: u64,
    ) -> StatsSnapshot {
        let seq = self.sample_seq.fetch_add(1, Ordering::Relaxed) + 1;
        let guard = self.inner.lock().unwrap();
        let src_capped = guard.src_buf.rcv_capped;
        let dst_capped = guard.dst_buf.snd_capped;
        StatsSnapshot {
            engine_version: ENGINE_VERSION.to_string(),
            srt_version: self.srt_version.clone(),
            channel_id: self.channel_id.clone(),
            ts_unix: unix_now_sec() as i64,
            uptime_sec: self.started_at.elapsed().as_secs() as i64,
            sample_seq: seq,
            video_fps,
            preview_viewers: viewers,
            ingest: guard.ingest.snap.clone(),
            egress: guard.egress.snap.clone(),
            app: AppEgressSnapshot {
                sent_ok_pkts: self.app_sent_ok_pkts.load(Ordering::Relaxed),
                sent_ok_bytes: self.app_sent_ok_bytes.load(Ordering::Relaxed),
                send_err_pkts: self.app_send_err_pkts.load(Ordering::Relaxed),
                queue_drop_pkts,
                queue_depth,
                queue_cap,
                last_error: guard.last_send_error.clone(),
            },
            socket_buf: SocketBufSnapshot {
                src_req_bytes: guard.src_buf.udp_rcv_req,
                src_eff_bytes: guard.src_buf.udp_rcv_eff,
                dst_req_bytes: guard.dst_buf.udp_snd_req,
                dst_eff_bytes: guard.dst_buf.udp_snd_eff,
                capped: src_capped || dst_capped,
            },
        }
    }
}

pub fn unix_now_sec() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or(0)
}

pub fn monotonic_now_ns() -> i64 {
    let mut ts = libc::timespec {
        tv_sec: 0,
        tv_nsec: 0,
    };
    unsafe {
        libc::clock_gettime(libc::CLOCK_MONOTONIC, &mut ts);
    }
    (ts.tv_sec as i64)
        .saturating_mul(1_000_000_000)
        .saturating_add(ts.tv_nsec as i64)
}

fn round1(v: f64) -> f64 {
    (v * 10.0).round() / 10.0
}

fn round2(v: f64) -> f64 {
    (v * 100.0).round() / 100.0
}
