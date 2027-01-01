use std::collections::{HashMap, VecDeque};
use std::fmt::Write as _;
use std::sync::atomic::{AtomicBool, AtomicI64, AtomicU64, Ordering};
use std::sync::Mutex;
use std::time::{Instant, SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};
use srt_sys::*;

use crate::latency::EngineLatencySnapshot;
use crate::ring::AppAccountingSnapshot;
use crate::srt::{bistats_raw, GroupMemberInfo, SocketBufInspect, SrtSocket};
use crate::ts_cc::TsCcSnapshot;

pub const ENGINE_VERSION: &str = concat!("srt-engine/", env!("CARGO_PKG_VERSION"));

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct StatsSnapshot {
    pub engine_version: String,
    pub srt_version: String,
    /// Unique random per-process identifier so control planes detect restarts reliably
    /// without guessing solely from uptime or sample_seq.
    pub instance_id: String,
    pub channel_id: String,
    pub ts_unix: i64,
    /// UTC epoch milliseconds when the stats sampler last refreshed native libsrt metrics.
    pub sampled_at_ms: i64,
    /// Counter contract with independent single-link, group, and member totals.
    #[serde(default)]
    pub protocol_counters_version: u8,
    pub uptime_sec: i64,
    /// Monotonic counter incremented ONLY by the periodic stats sampler (GET /v1/stats is strictly read-only).
    pub sample_seq: u64,
    pub video_fps: f64,
    pub preview_viewers: usize,
    pub ingest: LegStatsSnapshot,
    pub egress: LegStatsSnapshot,
    pub ingest_bonding: BondingGroupSnapshot,
    pub egress_bonding: BondingGroupSnapshot,
    pub app: AppAccountingSnapshot,
    pub ingest_ts: TsCcSnapshot,
    pub egress_ts: TsCcSnapshot,
    pub latency: EngineLatencySnapshot,
    pub socket_buf: SocketBufSnapshot,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct LegStatsSnapshot {
    pub connected: bool,
    pub peer_ip: String,
    pub encrypted: bool,
    pub is_bonding: bool,
    pub bonding_mode: String,
    /// Legacy field counts every successful session, including the first.
    pub reconnects_total: u64,
    #[serde(default)]
    pub connections_total: u64,
    #[serde(default)]
    pub reconnections_total: u64,
    /// Logical media bitrate in Mb/s (deduplicated under Bonding; NEVER sum of duplicate broadcast links).
    pub mbps: f64,
    /// Application-layer logical payload bitrate measured on media messages (Mb/s).
    pub logical_mbps: f64,
    /// Physical aggregate bitrate across SRT path(s) in Mb/s (equals member sum in Bonding mode).
    pub path_mbps: f64,
    pub rtt_ms: f64,
    pub buf_ms: f64,
    pub tsbpd_ms: f64,
    pub link_bw_mbps: f64,
    pub max_bw_mbps: f64,
    /// Unique protocol packets across single-link and native group sessions.
    pub pkt_total: u64,
    pub pkt_unique_total: u64,
    /// Unique protocol bytes across single-link and native group sessions.
    pub byte_total: u64,
    pub byte_unique_total: u64,
    /// Physical protocol traffic on single-link sessions, including retransmissions.
    #[serde(default)]
    pub single_pkt_total: u64,
    #[serde(default)]
    pub single_byte_total: u64,
    pub pkt_lost_total: u64,
    pub pkt_retrans_total: u64,
    /// Local receive/send drops from single sockets and native groups.
    pub pkt_dropped_total: u64,
    pub pkt_belated_total: u64,
    pub pkt_nak_total: u64,
    /// Packets received that failed SRT AES decryption (e.g. key rotation mismatch).
    #[serde(default)]
    pub pkt_rcv_undecrypt_total: u64,
    /// Explicit semantic availability of remote receiver stats ("local_receiver" on ingest, "unsupported" on egress).
    pub remote_rcv_stats_status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote_rcv_drop_pkts: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote_rcv_loss_pkts: Option<u64>,
    pub sampled_at_ms: i64,
    pub stats_valid: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct GroupNativeStats {
    pub supported: bool,
    #[serde(default)]
    pub valid: bool,
    #[serde(default)]
    pub sampled_at_ms: i64,
    pub unique_pkts_total: u64,
    pub unique_bytes_total: u64,
    pub unique_mbps: f64,
    /// Group-level unrecovered receiver drops (ingest) or sender-side drops (egress).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub group_drop_pkts_total: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub group_drop_bytes_total: Option<u64>,
    /// Explicit availability of remote receiver stats ("local_receiver" on ingest, "unsupported" on egress).
    pub remote_rcv_stats_status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote_rcv_drop_pkts: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote_rcv_loss_pkts: Option<u64>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct BondingGroupSnapshot {
    pub enabled: bool,
    pub direction: String, // "ingest" | "egress"
    pub mode: String,
    pub group_id: i32,
    pub group_state: String, // "inactive" | "connected" | "degraded" | "disconnected"
    pub sampled_at_ms: i64,
    pub valid: bool,
    /// Layer 2: SRT native group-level deduplicated statistics from `srt_bistats(group_id, clear=0)`.
    pub native_group: GroupNativeStats,
    /// Layer 3: Physical aggregate across member links (network overhead, NOT logical media bitrate/drop).
    pub path_total_mbps: f64,
    pub path_total_pkts: u64,
    pub path_total_bytes: u64,
    pub path_total_lost: u64,
    pub path_total_retrans: u64,
    pub path_total_dropped: u64,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub members: Vec<BondingMemberSnapshot>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct BondingMemberSnapshot {
    pub socket_id: i32,
    pub member_token: i32,
    pub peer_ip: String,
    pub status: String,
    pub weight: u16,
    pub joined_at_ms: i64,
    pub sampled_at_ms: i64,
    pub valid: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rtt_ms: Option<f64>,
    pub mbps: f64,
    pub pkt_total: u64,
    pub byte_total: u64,
    pub pkt_lost_total: u64,
    pub pkt_retrans_total: u64,
    pub pkt_dropped_total: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pkt_belated_total: Option<u64>,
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
    pub instance_id: String,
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
        round2(mbps)
    }
}

/// Tracks monotonic `*Total` baselines for a single SRT socket so deltas never rely on destructive clear
/// (except for the two local-only fields `pktRcvRetrans` and `pktRcvBelated`, serialized under TelemetryState mutex).
#[derive(Default)]
struct SocketTotalBaseline {
    initialized: bool,
    pkt_total: u64,
    pkt_unique_total: u64,
    byte_total: u64,
    byte_unique_total: u64,
    pkt_lost_total: u64,
    pkt_retrans_total: u64,
    pkt_dropped_total: u64,
    pkt_nak_total: u64,
    pkt_undecrypt_total: u64,
}

impl SocketTotalBaseline {
    fn delta_u64(cur: u64, prev: &mut u64, initialized: bool) -> u64 {
        let d = if !initialized || cur < *prev {
            cur
        } else {
            cur - *prev
        };
        *prev = cur;
        d
    }

    // libsrt stores these native accumulated counters in C int fields. Convert
    // to the unsigned bit pattern and distinguish a full wrap from a reset.
    fn delta_counter32(cur: i32, prev: &mut u64, initialized: bool) -> u64 {
        let cur = cur as u32;
        let prior = *prev as u32;
        if initialized && prior >= 0xf000_0000 && cur <= 0x0fff_ffff {
            *prev = u64::from(cur);
            return u64::from(cur.wrapping_sub(prior));
        }
        Self::delta_u64(u64::from(cur), prev, initialized)
    }

    fn extract_deltas(&mut self, st: &SRT_TRACEBSTATS, is_ingest: bool) -> SocketDeltas {
        let init = self.initialized;
        self.initialized = true;
        let (raw_pkts, raw_uniq_pkts, raw_bytes, raw_uniq_bytes, raw_lost, raw_dropped, raw_nak, raw_undecrypt) =
            if is_ingest {
                (
                    st.pktRecvTotal.max(0) as u64,
                    st.pktRecvUniqueTotal.max(0) as u64,
                    st.byteRecvTotal,
                    st.byteRecvUniqueTotal,
                    st.pktRcvLossTotal,
                    st.pktRcvDropTotal,
                    st.pktSentNAKTotal,
                    st.pktRcvUndecryptTotal,
                )
            } else {
                (
                    st.pktSentTotal.max(0) as u64,
                    st.pktSentUniqueTotal.max(0) as u64,
                    st.byteSentTotal,
                    st.byteSentUniqueTotal,
                    st.pktSndLossTotal,
                    st.pktSndDropTotal,
                    st.pktRecvNAKTotal,
                    0,
                )
            };
        // libsrt 1.5.4 only provides receiver retransmissions & belated in local interval fields.
        let (retrans, belated) = if is_ingest {
            (st.pktRcvRetrans.max(0) as u64, st.pktRcvBelated.max(0) as u64)
        } else {
            (
                Self::delta_counter32(st.pktRetransTotal, &mut self.pkt_retrans_total, init),
                0,
            )
        };
        SocketDeltas {
            pkts: Self::delta_u64(raw_pkts, &mut self.pkt_total, init),
            unique_pkts: Self::delta_u64(raw_uniq_pkts, &mut self.pkt_unique_total, init),
            bytes: Self::delta_u64(raw_bytes, &mut self.byte_total, init),
            unique_bytes: Self::delta_u64(raw_uniq_bytes, &mut self.byte_unique_total, init),
            lost: Self::delta_counter32(raw_lost, &mut self.pkt_lost_total, init),
            retrans,
            dropped: Self::delta_counter32(raw_dropped, &mut self.pkt_dropped_total, init),
            belated,
            nak: Self::delta_counter32(raw_nak, &mut self.pkt_nak_total, init),
            undecrypt: if is_ingest {
                Self::delta_counter32(raw_undecrypt, &mut self.pkt_undecrypt_total, init)
            } else {
                0
            },
        }
    }
}

struct SocketDeltas {
    pkts: u64,
    unique_pkts: u64,
    bytes: u64,
    unique_bytes: u64,
    lost: u64,
    retrans: u64,
    dropped: u64,
    belated: u64,
    nak: u64,
    undecrypt: u64,
}

#[derive(Default)]
struct GroupTotalBaseline {
    initialized: bool,
    unique_pkts: u64,
    unique_bytes: u64,
    drop_pkts: u64,
    drop_bytes: u64,
}

struct MemberTrack {
    joined_at_ms: i64,
    baseline: SocketTotalBaseline,
    rate_win: RateWindow,
    cum_pkts: u64,
    cum_bytes: u64,
    cum_lost: u64,
    cum_retrans: u64,
    cum_dropped: u64,
    cum_belated: u64,
}

#[inline]
fn set_str_if_changed(dst: &mut String, val: &str) {
    if dst != val {
        dst.clear();
        dst.push_str(val);
    }
}

#[inline]
fn clean_nonneg_f64(v: f64) -> f64 {
    if v.is_finite() && v > 0.0 {
        v
    } else {
        0.0
    }
}

#[inline]
fn effective_rate_mbps(win_rate: f64, instant_rate: f64) -> f64 {
    if win_rate > 0.0 && win_rate.is_finite() {
        win_rate
    } else {
        round2(clean_nonneg_f64(instant_rate))
    }
}

struct LegAccumulator {
    is_ingest: bool,
    snap: LegStatsSnapshot,
    bonding: BondingGroupSnapshot,
    logical_rate_win: RateWindow,
    group_unique_rate_win: RateWindow,
    path_rate_win: RateWindow,
    single_baseline: SocketTotalBaseline,
    group_baseline: GroupTotalBaseline,
    member_tracks: HashMap<(SRTSOCKET, i32), MemberTrack>,
}

impl LegAccumulator {
    fn new(is_ingest: bool) -> Self {
        let dir = if is_ingest { "ingest" } else { "egress" }.to_string();
        let rcv_status = if is_ingest {
            "local_receiver"
        } else {
            "unsupported"
        }
        .to_string();
        let mut snap = LegStatsSnapshot::default();
        snap.remote_rcv_stats_status = rcv_status.clone();

        let mut bonding = BondingGroupSnapshot::default();
        bonding.direction = dir;
        bonding.group_state = "inactive".to_string();
        bonding.native_group.remote_rcv_stats_status = rcv_status;

        Self {
            is_ingest,
            snap,
            bonding,
            logical_rate_win: RateWindow::new(),
            group_unique_rate_win: RateWindow::new(),
            path_rate_win: RateWindow::new(),
            single_baseline: SocketTotalBaseline::default(),
            group_baseline: GroupTotalBaseline::default(),
            member_tracks: HashMap::new(),
        }
    }

    fn on_connected(
        &mut self,
        group_id: i32,
        peer_ip: String,
        encrypted: bool,
        is_bonding: bool,
        bonding_mode: String,
        now_ms: i64,
    ) {
        self.snap.connected = true;
        self.snap.peer_ip = peer_ip;
        self.snap.encrypted = encrypted;
        self.snap.is_bonding = is_bonding;
        self.snap.bonding_mode = bonding_mode.clone();
        self.snap.reconnects_total += 1;
        self.snap.connections_total = self.snap.reconnects_total;
        self.snap.reconnections_total = self.snap.connections_total.saturating_sub(1);
        self.snap.sampled_at_ms = 0;
        self.snap.stats_valid = false;
        self.snap.remote_rcv_drop_pkts = None;
        self.snap.remote_rcv_loss_pkts = None;
        self.logical_rate_win.clear();
        self.group_unique_rate_win.clear();
        self.path_rate_win.clear();
        self.single_baseline = SocketTotalBaseline::default();
        self.group_baseline = GroupTotalBaseline::default();
        self.member_tracks.clear();

        self.bonding.enabled = is_bonding;
        self.bonding.mode = bonding_mode;
        self.bonding.group_id = if is_bonding { group_id } else { 0 };
        set_str_if_changed(
            &mut self.bonding.group_state,
            if is_bonding { "connected" } else { "inactive" },
        );
        self.bonding.sampled_at_ms = now_ms;
        self.bonding.valid = false;
        self.bonding.native_group.valid = false;
        self.bonding.members.clear();
    }

    fn on_disconnected(&mut self, now_ms: i64) {
        self.snap.connected = false;
        self.snap.stats_valid = false;
        self.snap.peer_ip.clear();
        self.snap.encrypted = false;
        self.snap.is_bonding = false;
        self.snap.bonding_mode.clear();
        self.snap.mbps = 0.0;
        self.snap.logical_mbps = 0.0;
        self.snap.path_mbps = 0.0;
        self.snap.rtt_ms = 0.0;
        self.snap.buf_ms = 0.0;
        self.snap.tsbpd_ms = 0.0;
        self.snap.link_bw_mbps = 0.0;
        self.snap.max_bw_mbps = 0.0;
        self.logical_rate_win.clear();
        self.group_unique_rate_win.clear();
        self.path_rate_win.clear();
        self.member_tracks.clear();

        set_str_if_changed(
            &mut self.bonding.group_state,
            if self.bonding.enabled {
                "disconnected"
            } else {
                "inactive"
            },
        );
        self.bonding.path_total_mbps = 0.0;
        self.bonding.native_group.unique_mbps = 0.0;
        self.bonding.sampled_at_ms = now_ms;
        self.bonding.valid = false;
        self.bonding.native_group.valid = false;
        self.bonding.members.clear();
    }

    fn update_logical_app_rate(&mut self, now: Instant, app_logical_bytes: u64) {
        if !self.snap.connected {
            self.snap.logical_mbps = 0.0;
            return;
        }
        self.snap.logical_mbps = self.logical_rate_win.record(now, app_logical_bytes);
    }

    fn apply_raw_sample(
        &mut self,
        raw: &RawLegSample,
        now: Instant,
        now_ms: i64,
        expected_members: usize,
    ) {
        match raw {
            RawLegSample::Single(st_opt) => self.apply_single(st_opt.as_ref(), now, now_ms),
            RawLegSample::Group {
                group_fd,
                group_type,
                group_stats,
                members,
            } => self.apply_group(
                *group_fd,
                group_type,
                group_stats.as_ref(),
                members.as_deref(),
                now,
                now_ms,
                expected_members,
            ),
        }
    }

    fn apply_single(&mut self, st_opt: Option<&SRT_TRACEBSTATS>, now: Instant, now_ms: i64) {
        let Some(st) = st_opt else {
            self.snap.stats_valid = false;
            return;
        };
        let d = self.single_baseline.extract_deltas(st, self.is_ingest);
        self.snap.pkt_total += d.pkts;
        self.snap.pkt_unique_total += d.unique_pkts;
        self.snap.byte_total += d.bytes;
        self.snap.byte_unique_total += d.unique_bytes;
        self.snap.pkt_lost_total += d.lost;
        self.snap.pkt_retrans_total += d.retrans;
        self.snap.pkt_dropped_total += d.dropped;
        self.snap.pkt_belated_total += d.belated;
        self.snap.pkt_nak_total += d.nak;
        self.snap.pkt_rcv_undecrypt_total += d.undecrypt;

        self.snap.rtt_ms = round1(clean_nonneg_f64(st.msRTT));
        self.snap.link_bw_mbps = round2(clean_nonneg_f64(st.mbpsBandwidth));
        self.snap.max_bw_mbps = round2(clean_nonneg_f64(st.mbpsMaxBW));
        if self.is_ingest {
            self.snap.buf_ms = round1(f64::from(st.msRcvBuf.max(0)));
            self.snap.tsbpd_ms = f64::from(st.msRcvTsbPdDelay.max(0));
            self.snap.remote_rcv_loss_pkts = Some(self.snap.pkt_lost_total);
        } else {
            self.snap.buf_ms = round1(f64::from(st.msSndBuf.max(0)));
            self.snap.tsbpd_ms = f64::from(st.msSndTsbPdDelay.max(0));
            self.snap.remote_rcv_loss_pkts = None;
        }

        let avg_mbps = self.path_rate_win.record(now, self.snap.byte_total);
        let instant_rate = if self.is_ingest {
            st.mbpsRecvRate
        } else {
            st.mbpsSendRate
        };
        let rate = effective_rate_mbps(avg_mbps, instant_rate);
        self.snap.path_mbps = rate;
        self.snap.mbps = if self.snap.logical_mbps > 0.0 {
            self.snap.logical_mbps
        } else {
            rate
        };
        self.snap.sampled_at_ms = now_ms;
        self.snap.stats_valid = true;

        self.bonding.enabled = false;
        set_str_if_changed(&mut self.bonding.group_state, "inactive");
        self.bonding.valid = false;
        self.bonding.members.clear();
    }

    #[allow(clippy::too_many_arguments)]
    fn apply_group(
        &mut self,
        group_fd: SRTSOCKET,
        group_type: &str,
        gst_opt: Option<&SRT_TRACEBSTATS>,
        members_opt: Option<&[(GroupMemberInfo, Option<SRT_TRACEBSTATS>)]>,
        now: Instant,
        now_ms: i64,
        expected_members: usize,
    ) {
        // 1. Native SRT group-level deduplicated stats collected with clear=0, instantaneous=1.
        self.bonding.native_group.valid = false;
        self.bonding.native_group.unique_mbps = 0.0;
        if let Some(gst) = gst_opt {
            self.bonding.native_group.valid = true;
            self.bonding.native_group.sampled_at_ms = now_ms;
            let init = self.group_baseline.initialized;
            self.group_baseline.initialized = true;

            let (raw_uniq_pkts, raw_uniq_bytes, raw_drop_pkts, raw_drop_bytes) = if self.is_ingest {
                (
                    gst.pktRecvUniqueTotal.max(0) as u64,
                    gst.byteRecvUniqueTotal,
                    gst.pktRcvDropTotal,
                    gst.byteRcvDropTotal,
                )
            } else {
                (
                    gst.pktSentUniqueTotal.max(0) as u64,
                    gst.byteSentUniqueTotal,
                    gst.pktSndDropTotal,
                    gst.byteSndDropTotal,
                )
            };

            let d_uniq_pkts =
                SocketTotalBaseline::delta_u64(raw_uniq_pkts, &mut self.group_baseline.unique_pkts, init);
            let d_uniq_bytes = SocketTotalBaseline::delta_u64(
                raw_uniq_bytes,
                &mut self.group_baseline.unique_bytes,
                init,
            );
            let d_drop_pkts =
                SocketTotalBaseline::delta_counter32(raw_drop_pkts, &mut self.group_baseline.drop_pkts, init);
            let d_drop_bytes = SocketTotalBaseline::delta_u64(
                raw_drop_bytes,
                &mut self.group_baseline.drop_bytes,
                init,
            );

            self.bonding.native_group.supported = true;
            self.bonding.native_group.unique_pkts_total += d_uniq_pkts;
            self.bonding.native_group.unique_bytes_total += d_uniq_bytes;
            let next_drop_pkts =
                self.bonding.native_group.group_drop_pkts_total.unwrap_or(0) + d_drop_pkts;
            let next_drop_bytes =
                self.bonding.native_group.group_drop_bytes_total.unwrap_or(0) + d_drop_bytes;
            self.bonding.native_group.group_drop_pkts_total = Some(next_drop_pkts);
            self.bonding.native_group.group_drop_bytes_total = Some(next_drop_bytes);
            self.bonding.native_group.unique_mbps = self
                .group_unique_rate_win
                .record(now, self.bonding.native_group.unique_bytes_total);

            if self.is_ingest {
                self.bonding.native_group.remote_rcv_drop_pkts = Some(next_drop_pkts);
                self.bonding.native_group.remote_rcv_loss_pkts = None; // per-path loss is NOT group media loss
            } else {
                self.bonding.native_group.remote_rcv_drop_pkts = None;
                self.bonding.native_group.remote_rcv_loss_pkts = None;
            }
        }

        self.snap.stats_valid = self.bonding.native_group.valid;
        if self.snap.stats_valid {
            self.snap.sampled_at_ms = now_ms;
        }

        // 2. Per-member physical path stats collected off-lock via srt_group_data() + srt_bistats(member_id).
        let Some(members) = members_opt else {
            self.bonding.valid = false;
            set_str_if_changed(&mut self.bonding.group_state, "unknown");
            self.bonding.path_total_mbps = 0.0;
            self.bonding.members.clear();
            return;
        };

        self.bonding.members.clear();
        if self.bonding.members.capacity() < members.len() {
            self.bonding
                .members
                .reserve(members.len() - self.bonding.members.len());
        }
        let mut best_rtt = f64::INFINITY;
        let mut sum_buf_ms = 0.0f64;
        let mut buf_count = 0usize;
        let mut max_tsbpd = 0.0f64;
        let mut sum_link_bw = 0.0f64;
        let mut max_bw = 0.0f64;
        let mut sum_member_mbps = 0.0f64;
        let mut max_member_mbps = 0.0f64;
        let mut active_peer_idx: Option<usize> = None;
        let mut running_members = 0usize;
        // A healthy Backup group keeps its connected spare links idle; Broadcast has no standby role.
        let mut standby_members = 0usize;
        let mut broken_members = 0usize;

        for (idx, (m, mst_opt)) in members.iter().enumerate() {
            let identity = (m.socket_id, m.token);
            let track = self.member_tracks.entry(identity).or_insert_with(|| MemberTrack {
                joined_at_ms: now_ms,
                baseline: SocketTotalBaseline::default(),
                rate_win: RateWindow::new(),
                cum_pkts: 0,
                cum_bytes: 0,
                cum_lost: 0,
                cum_retrans: 0,
                cum_dropped: 0,
                cum_belated: 0,
            });

            if m.member_state == SRT_GST_RUNNING {
                running_members += 1;
                if active_peer_idx.is_none() && !m.peer_ip.is_empty() {
                    active_peer_idx = Some(idx);
                }
            } else if m.member_state == SRT_GST_BROKEN {
                broken_members += 1;
            } else if group_type == "backup"
                && m.member_state == SRT_GST_IDLE
                && m.sock_state == SRTS_CONNECTED
            {
                standby_members += 1;
            }

            let mut m_snap = BondingMemberSnapshot {
                socket_id: m.socket_id,
                member_token: m.token,
                peer_ip: m.peer_ip.clone(),
                status: m.status_str().to_string(),
                weight: m.weight,
                joined_at_ms: track.joined_at_ms,
                sampled_at_ms: now_ms,
                valid: false,
                rtt_ms: None,
                mbps: 0.0,
                pkt_total: 0,
                byte_total: 0,
                pkt_lost_total: 0,
                pkt_retrans_total: 0,
                pkt_dropped_total: 0,
                pkt_belated_total: None,
            };

            if let Some(st) = mst_opt {
                let d = track.baseline.extract_deltas(st, self.is_ingest);
                track.cum_pkts += d.pkts;
                track.cum_bytes += d.bytes;
                track.cum_lost += d.lost;
                track.cum_retrans += d.retrans;
                track.cum_dropped += d.dropped;
                track.cum_belated += d.belated;

                // Accumulate physical network totals across all member paths (including departed members)
                self.bonding.path_total_pkts += d.pkts;
                self.bonding.path_total_bytes += d.bytes;
                self.bonding.path_total_lost += d.lost;
                self.bonding.path_total_retrans += d.retrans;
                self.bonding.path_total_dropped += d.dropped;
                self.snap.pkt_rcv_undecrypt_total += d.undecrypt;

                m_snap.valid = true;
                m_snap.rtt_ms = if st.msRTT >= 0.0 && st.msRTT.is_finite() {
                    Some(round1(st.msRTT))
                } else {
                    None
                };
                m_snap.pkt_total = track.cum_pkts;
                m_snap.byte_total = track.cum_bytes;
                m_snap.pkt_lost_total = track.cum_lost;
                m_snap.pkt_retrans_total = track.cum_retrans;
                m_snap.pkt_dropped_total = track.cum_dropped;
                m_snap.pkt_belated_total = if self.is_ingest {
                    Some(track.cum_belated)
                } else {
                    None // unsupported on sender side
                };

                let win_rate = track.rate_win.record(now, m_snap.byte_total);
                let instant_rate = if self.is_ingest {
                    st.mbpsRecvRate
                } else {
                    st.mbpsSendRate
                };
                m_snap.mbps = effective_rate_mbps(win_rate, instant_rate);
                sum_member_mbps += m_snap.mbps;
                max_member_mbps = max_member_mbps.max(m_snap.mbps);

                if m.member_state == SRT_GST_RUNNING {
                    if st.msRTT > 0.0 && st.msRTT.is_finite() && st.msRTT < best_rtt {
                        best_rtt = st.msRTT;
                    }
                    if self.is_ingest {
                        sum_buf_ms += f64::from(st.msRcvBuf.max(0));
                        max_tsbpd = max_tsbpd.max(f64::from(st.msRcvTsbPdDelay.max(0)));
                    } else {
                        sum_buf_ms += f64::from(st.msSndBuf.max(0));
                        max_tsbpd = max_tsbpd.max(f64::from(st.msSndTsbPdDelay.max(0)));
                    }
                    buf_count += 1;
                    sum_link_bw += clean_nonneg_f64(st.mbpsBandwidth);
                    max_bw = max_bw.max(clean_nonneg_f64(st.mbpsMaxBW));
                }
            }
            self.bonding.members.push(m_snap);
        }

        // Prune departed member sockets cleanly (N <= 16; zero-alloc linear scan).
        self.member_tracks
            .retain(|id, _| members.iter().any(|(m, _)| (m.socket_id, m.token) == *id));

        let path_win_mbps = self.path_rate_win.record(now, self.bonding.path_total_bytes);
        let eff_path_mbps = effective_rate_mbps(path_win_mbps, sum_member_mbps);

        if let Some(idx) = active_peer_idx {
            set_str_if_changed(&mut self.snap.peer_ip, &members[idx].0.peer_ip);
        }
        self.snap.is_bonding = true;
        if self.snap.bonding_mode.is_empty() {
            self.snap.bonding_mode.push_str(group_type);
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
        self.snap.path_mbps = eff_path_mbps;

        // Logical media bitrate: strictly deduplicated (NEVER the sum of duplicate Broadcast paths!).
        self.snap.mbps = if self.snap.logical_mbps > 0.0 {
            self.snap.logical_mbps
        } else if self.bonding.native_group.unique_mbps > 0.0 {
            self.bonding.native_group.unique_mbps
        } else {
            // Only fallback if rate windows have not yet warmed (< 2 ticks): pick max single-member rate, never sum.
            max_member_mbps
        };

        // Do NOT copy physical member sum of lost/retrans into group media loss/drop; keep top-level
        // pkt_lost_total / pkt_retrans_total at 0 unless single-link, while exposing member totals under bonding.
        self.snap.remote_rcv_loss_pkts = None;

        self.bonding.enabled = true;
        set_str_if_changed(&mut self.bonding.mode, &self.snap.bonding_mode);
        self.bonding.group_id = group_fd;
        let missing_expected =
            expected_members > 1 && running_members + standby_members < expected_members;
        let next_state = if running_members == 0 {
            "disconnected"
        } else if broken_members > 0 || missing_expected {
            "degraded"
        } else {
            "connected"
        };
        set_str_if_changed(&mut self.bonding.group_state, next_state);
        self.bonding.sampled_at_ms = now_ms;
        self.bonding.valid = true;
        self.bonding.path_total_mbps = eff_path_mbps;
    }

    // The compatibility totals combine only counter sources with the same units.
    fn snapshot(&self) -> LegStatsSnapshot {
        let mut snap = self.snap.clone();
        snap.single_pkt_total = snap.pkt_total;
        snap.single_byte_total = snap.byte_total;
        snap.pkt_unique_total += self.bonding.native_group.unique_pkts_total;
        snap.byte_unique_total += self.bonding.native_group.unique_bytes_total;
        snap.pkt_total = snap.pkt_unique_total;
        snap.byte_total = snap.byte_unique_total;
        snap.pkt_dropped_total += self.bonding.native_group.group_drop_pkts_total.unwrap_or(0);
        // Keep ingest remote_rcv_drop_pkts monotonic across single <-> bonding transitions.
        snap.remote_rcv_drop_pkts = if self.is_ingest {
            if self.snap.stats_valid {
                Some(snap.pkt_dropped_total)
            } else {
                None
            }
        } else {
            None
        };
        snap
    }
}

/// Raw native libsrt readings collected outside `EngineTelemetry`'s mutex so HTTP `/v1/stats`
/// never stalls behind libsrt FFI locks.
pub enum RawLegSample {
    Single(Option<SRT_TRACEBSTATS>),
    Group {
        group_fd: SRTSOCKET,
        group_type: &'static str,
        group_stats: Option<SRT_TRACEBSTATS>,
        members: Option<Vec<(GroupMemberInfo, Option<SRT_TRACEBSTATS>)>>,
    },
}

pub fn collect_raw_leg_sample(sock: &SrtSocket) -> RawLegSample {
    if !sock.is_group() {
        return RawLegSample::Single(bistats_raw(sock.raw(), true, true).ok());
    }
    let group_stats = bistats_raw(sock.raw(), false, true).ok();
    let members = sock.group_data().ok().map(|list| {
        list.into_iter()
            .map(|m| {
                let st = if matches!(m.sock_state, SRTS_CONNECTED | SRTS_CLOSING | SRTS_BROKEN) {
                    bistats_raw(m.socket_id, true, true).ok()
                } else {
                    None
                };
                (m, st)
            })
            .collect()
    });
    RawLegSample::Group {
        group_fd: sock.raw(),
        group_type: sock.group_type_str(),
        group_stats,
        members,
    }
}

/// Shared telemetry store updated by the ingest/egress workers and 500ms stats sampler.
/// HTTP `GET /v1/stats` is strictly read-only and never invokes `srt_bistats` or clears counters.
pub struct EngineTelemetry {
    channel_id: String,
    srt_version: String,
    instance_id: String,
    started_at: Instant,
    last_ingest_mono_ns: AtomicI64,
    workers_alive: AtomicBool,
    expected_egress_members: AtomicU64,

    // Coarse-grained protocol stats state protected by a short-lived Mutex.
    inner: Mutex<TelemetryState>,
}

struct TelemetryState {
    sample_seq: u64,
    sampled_at_ms: i64,
    ingest: LegAccumulator,
    egress: LegAccumulator,
    src_buf: SocketBufInspect,
    dst_buf: SocketBufInspect,
}

impl EngineTelemetry {
    pub fn new(channel_id: String, srt_version: String) -> Self {
        let now_ms = unix_now_ms();
        Self {
            channel_id,
            srt_version,
            instance_id: generate_instance_id(),
            started_at: Instant::now(),
            last_ingest_mono_ns: AtomicI64::new(0),
            workers_alive: AtomicBool::new(true),
            expected_egress_members: AtomicU64::new(0),
            inner: Mutex::new(TelemetryState {
                sample_seq: 1,
                sampled_at_ms: now_ms,
                ingest: LegAccumulator::new(true),
                egress: LegAccumulator::new(false),
                src_buf: SocketBufInspect::default(),
                dst_buf: SocketBufInspect::default(),
            }),
        }
    }

    pub fn instance_id(&self) -> &str {
        &self.instance_id
    }

    pub fn set_expected_egress_members(&self, n: usize) {
        self.expected_egress_members.store(n as u64, Ordering::Relaxed);
    }

    pub fn set_workers_alive(&self, alive: bool) {
        self.workers_alive.store(alive, Ordering::Release);
    }

    #[inline]
    pub fn mark_ingest_activity_mono(&self, now_mono_ns: i64) {
        self.last_ingest_mono_ns.store(now_mono_ns, Ordering::Relaxed);
    }

    pub fn set_src_buf(&self, buf: SocketBufInspect) {
        self.inner.lock().unwrap().src_buf = buf;
    }

    pub fn set_dst_buf(&self, buf: SocketBufInspect) {
        self.inner.lock().unwrap().dst_buf = buf;
    }

    fn on_leg_connected(
        &self,
        is_ingest: bool,
        group_id: i32,
        peer_ip: String,
        encrypted: bool,
        is_bonding: bool,
        bonding_mode: String,
        buf: SocketBufInspect,
    ) {
        let now_ms = unix_now_ms();
        let mut guard = self.inner.lock().unwrap();
        if is_ingest {
            guard
                .ingest
                .on_connected(group_id, peer_ip, encrypted, is_bonding, bonding_mode, now_ms);
            if buf.udp_rcv_eff > 0 {
                guard.src_buf = buf;
            }
        } else {
            guard
                .egress
                .on_connected(group_id, peer_ip, encrypted, is_bonding, bonding_mode, now_ms);
            if buf.udp_snd_eff > 0 {
                guard.dst_buf = buf;
            }
        }
    }

    fn on_leg_disconnected(
        &self,
        is_ingest: bool,
        final_raw: Option<&RawLegSample>,
        app_logical_bytes: u64,
    ) {
        let now = Instant::now();
        let now_ms = unix_now_ms();
        let expected_egress = self.expected_egress_members.load(Ordering::Relaxed) as usize;
        let mut guard = self.inner.lock().unwrap();
        let leg = if is_ingest {
            &mut guard.ingest
        } else {
            &mut guard.egress
        };
        leg.update_logical_app_rate(now, app_logical_bytes);
        if let Some(raw) = final_raw {
            leg.apply_raw_sample(
                raw,
                now,
                now_ms,
                if is_ingest { 0 } else { expected_egress },
            );
        }
        leg.on_disconnected(now_ms);
    }

    pub fn on_ingest_connected(
        &self,
        group_id: i32,
        peer_ip: String,
        encrypted: bool,
        is_bonding: bool,
        bonding_mode: String,
        buf: SocketBufInspect,
    ) {
        self.on_leg_connected(true, group_id, peer_ip, encrypted, is_bonding, bonding_mode, buf);
    }

    pub fn on_ingest_disconnected(&self, final_raw: Option<&RawLegSample>, app_rx_bytes: u64) {
        self.on_leg_disconnected(true, final_raw, app_rx_bytes);
    }

    pub fn on_egress_connected(
        &self,
        group_id: i32,
        peer_ip: String,
        encrypted: bool,
        is_bonding: bool,
        bonding_mode: String,
        buf: SocketBufInspect,
    ) {
        self.on_leg_connected(false, group_id, peer_ip, encrypted, is_bonding, bonding_mode, buf);
    }

    pub fn on_egress_disconnected(&self, final_raw: Option<&RawLegSample>, app_tx_bytes: u64) {
        self.on_leg_disconnected(false, final_raw, app_tx_bytes);
    }

    /// Invoked ONLY by the single periodic `stats_loop` worker thread using pre-collected FFI samples.
    pub fn apply_tick(
        &self,
        ingest_raw: Option<&RawLegSample>,
        egress_raw: Option<&RawLegSample>,
        app_rx_bytes: u64,
        app_tx_bytes: u64,
    ) {
        let now = Instant::now();
        let now_ms = unix_now_ms();
        let expected_egress = self.expected_egress_members.load(Ordering::Relaxed) as usize;
        let mut guard = self.inner.lock().unwrap();
        guard.ingest.update_logical_app_rate(now, app_rx_bytes);
        if let Some(raw) = ingest_raw {
            guard.ingest.apply_raw_sample(raw, now, now_ms, 0);
        }
        guard.egress.update_logical_app_rate(now, app_tx_bytes);
        if let Some(raw) = egress_raw {
            guard
                .egress
                .apply_raw_sample(raw, now, now_ms, expected_egress);
        }
        guard.sampled_at_ms = now_ms;
        guard.sample_seq += 1;
    }

    pub fn is_flowing(&self) -> bool {
        let last = self.last_ingest_mono_ns.load(Ordering::Relaxed);
        if last == 0 {
            return false;
        }
        monotonic_now_ns().saturating_sub(last) <= 3_000_000_000
    }

    pub fn health_snapshot(
        &self,
        video_fps: f64,
        viewers: usize,
        rx_ok_pkts: u64,
        rx_ok_bytes: u64,
    ) -> HealthSnapshot {
        HealthSnapshot {
            ok: self.workers_alive.load(Ordering::Acquire),
            flowing: self.is_flowing(),
            packets: rx_ok_pkts,
            bytes: rx_ok_bytes,
            viewers,
            video_fps,
            instance_id: self.instance_id.clone(),
            engine_version: ENGINE_VERSION.to_string(),
        }
    }

    /// Strictly read-only snapshot builder for `GET /v1/stats`.
    /// Does NOT call `srt_bistats`, does NOT clear any counters, and does NOT mutate `sample_seq`.
    pub fn stats_snapshot(
        &self,
        video_fps: f64,
        viewers: usize,
        app: AppAccountingSnapshot,
        ingest_ts: TsCcSnapshot,
        egress_ts: TsCcSnapshot,
        latency: EngineLatencySnapshot,
    ) -> StatsSnapshot {
        let (sampled_at_ms, sample_seq, ingest, egress, ingest_bonding, egress_bonding, src_buf, dst_buf) = {
            let guard = self.inner.lock().unwrap();
            (
                guard.sampled_at_ms,
                guard.sample_seq,
                guard.ingest.snapshot(),
                guard.egress.snapshot(),
                guard.ingest.bonding.clone(),
                guard.egress.bonding.clone(),
                guard.src_buf,
                guard.dst_buf,
            )
        };
        StatsSnapshot {
            engine_version: ENGINE_VERSION.to_string(),
            srt_version: self.srt_version.clone(),
            instance_id: self.instance_id.clone(),
            channel_id: self.channel_id.clone(),
            ts_unix: unix_now_sec() as i64,
            sampled_at_ms,
            protocol_counters_version: 1,
            uptime_sec: self.started_at.elapsed().as_secs() as i64,
            sample_seq,
            video_fps,
            preview_viewers: viewers,
            ingest,
            egress,
            ingest_bonding,
            egress_bonding,
            app,
            ingest_ts,
            egress_ts,
            latency,
            socket_buf: SocketBufSnapshot {
                src_req_bytes: src_buf.udp_rcv_req,
                src_eff_bytes: src_buf.udp_rcv_eff,
                dst_req_bytes: dst_buf.udp_snd_req,
                dst_eff_bytes: dst_buf.udp_snd_eff,
                capped: src_buf.rcv_capped || dst_buf.snd_capped,
            },
        }
    }
}

fn generate_instance_id() -> String {
    let mut buf = [0u8; 16];
    let ok = std::fs::File::open("/dev/urandom")
        .and_then(|mut f| std::io::Read::read_exact(&mut f, &mut buf))
        .is_ok();
    if !ok {
        let t = unix_now_ms() as u64;
        let m = monotonic_now_ns() as u64;
        let pid = std::process::id() as u64;
        buf[..8].copy_from_slice(&(t ^ (pid << 32)).to_le_bytes());
        buf[8..].copy_from_slice(&(m ^ 0x9e37_79b9_7f4a_7c15).to_le_bytes());
    }
    let mut out = String::with_capacity(32);
    for b in buf {
        let _ = write!(&mut out, "{b:02x}");
    }
    out
}

pub fn unix_now_sec() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or(0)
}

pub fn unix_now_ms() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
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

#[cfg(test)]
mod counter_tests {
    use super::{LegAccumulator, SocketTotalBaseline};

    #[test]
    fn single_and_group_contribute_unique_counts_without_overwriting() {
        let mut leg = LegAccumulator::new(true);
        leg.snap.pkt_total = 100;
        leg.snap.pkt_unique_total = 80;
        leg.snap.pkt_lost_total = 9;
        assert_eq!(leg.snapshot().pkt_total, 80);

        leg.bonding.native_group.unique_pkts_total = 20;
        leg.bonding.native_group.group_drop_pkts_total = Some(3);
        leg.bonding.path_total_pkts = 40;
        let group = leg.snapshot();
        assert_eq!(group.pkt_total, 100);
        assert_eq!(group.pkt_dropped_total, 3);
        assert_eq!(group.single_pkt_total, 100);
        assert_eq!(group.pkt_lost_total, 9);

        leg.snap.pkt_total += 5;
        leg.snap.pkt_unique_total += 5;
        assert_eq!(leg.snapshot().pkt_total, 105);
        leg.bonding.native_group.unique_pkts_total += 10;
        assert_eq!(leg.snapshot().pkt_total, 115);
    }

    #[test]
    fn signed_native_counter_tracks_signed_boundary_wrap_and_reset() {
        let mut prior = i32::MAX as u64;
        assert_eq!(SocketTotalBaseline::delta_counter32(i32::MIN, &mut prior, true), 1);
        prior = u32::MAX as u64 - 1;
        assert_eq!(SocketTotalBaseline::delta_counter32(3, &mut prior, true), 5);
        prior = 150;
        assert_eq!(SocketTotalBaseline::delta_counter32(4, &mut prior, true), 4);
    }

    #[test]
    fn disconnect_clears_stats_valid_and_session_metadata() {
        let mut leg = LegAccumulator::new(true);
        leg.on_connected(1, "1.2.3.4".to_string(), true, false, String::new(), 1000);
        leg.snap.stats_valid = true;
        leg.snap.max_bw_mbps = 50.0;
        leg.on_disconnected(2000);
        assert!(!leg.snap.connected);
        assert!(!leg.snap.stats_valid);
        assert!(leg.snap.peer_ip.is_empty());
        assert!(!leg.snap.encrypted);
        assert_eq!(leg.snap.max_bw_mbps, 0.0);
        assert!(leg.snapshot().remote_rcv_drop_pkts.is_none());
    }

    #[test]
    fn remote_rcv_drop_pkts_stays_monotonic_across_single_and_group() {
        let mut leg = LegAccumulator::new(true);
        leg.snap.stats_valid = true;
        leg.snap.pkt_dropped_total = 7;
        assert_eq!(leg.snapshot().remote_rcv_drop_pkts, Some(7));
        leg.bonding.native_group.group_drop_pkts_total = Some(3);
        assert_eq!(leg.snapshot().remote_rcv_drop_pkts, Some(10));
        // Switching back to single-link keeps cumulative drop total >= 10.
        leg.snap.pkt_dropped_total = 9;
        assert_eq!(leg.snapshot().remote_rcv_drop_pkts, Some(12));
    }

    #[test]
    fn clean_nonneg_f64_filters_nan_and_inf() {
        assert_eq!(super::clean_nonneg_f64(f64::NAN), 0.0);
        assert_eq!(super::clean_nonneg_f64(f64::INFINITY), 0.0);
        assert_eq!(super::clean_nonneg_f64(-5.0), 0.0);
        assert_eq!(super::clean_nonneg_f64(12.5), 12.5);
    }

    #[test]
    fn group_state_degraded_when_running_members_below_expected() {
        use crate::srt::GroupMemberInfo;
        use srt_sys::{SRT_GST_RUNNING, SRTS_CONNECTED};
        let mut leg = LegAccumulator::new(false);
        let member = GroupMemberInfo {
            socket_id: 1,
            token: 10,
            peer_ip: "127.0.0.1".to_string(),
            peer_addr: None,
            sock_state: SRTS_CONNECTED,
            member_state: SRT_GST_RUNNING,
            weight: 1,
        };
        let members = vec![(member, None)];
        leg.apply_group(99, "broadcast", None, Some(&members), std::time::Instant::now(), 1000, 2);
        assert_eq!(leg.bonding.group_state, "degraded");
        leg.apply_group(99, "broadcast", None, Some(&members), std::time::Instant::now(), 1500, 1);
        assert_eq!(leg.bonding.group_state, "connected");
    }

    #[test]
    fn healthy_backup_standby_counts_toward_expected_members() {
        use crate::srt::GroupMemberInfo;
        use srt_sys::{
            SRTS_BROKEN, SRTS_CONNECTED, SRTS_CONNECTING, SRT_GST_BROKEN, SRT_GST_IDLE,
            SRT_GST_PENDING, SRT_GST_RUNNING,
        };
        let state = |mode: &str, members: &[(i32, i32)]| {
            let mut leg = LegAccumulator::new(false);
            let members: Vec<_> = members
                .iter()
                .enumerate()
                .map(|(idx, &(member_state, sock_state))| {
                    let info = GroupMemberInfo {
                        socket_id: idx as i32 + 1,
                        token: idx as i32 + 1,
                        peer_ip: "127.0.0.1".to_string(),
                        peer_addr: None,
                        sock_state,
                        member_state,
                        weight: 1,
                    };
                    (info, None)
                })
                .collect();
            leg.apply_group(99, mode, None, Some(&members), std::time::Instant::now(), 1000, 2);
            leg.bonding.group_state
        };
        let running = (SRT_GST_RUNNING, SRTS_CONNECTED);
        let standby = (SRT_GST_IDLE, SRTS_CONNECTED);

        assert_eq!(state("backup", &[running, standby]), "connected");
        // Everything that is not a connected standby still degrades the group.
        assert_eq!(state("backup", &[running]), "degraded");
        assert_eq!(state("backup", &[running, (SRT_GST_PENDING, SRTS_CONNECTING)]), "degraded");
        assert_eq!(state("backup", &[running, (SRT_GST_BROKEN, SRTS_BROKEN)]), "degraded");
        assert_eq!(state("backup", &[running, (SRT_GST_IDLE, SRTS_BROKEN)]), "degraded");
        // Standby links alone carry no media, and Broadcast has no standby role.
        assert_eq!(state("backup", &[standby, standby]), "disconnected");
        assert_eq!(state("broadcast", &[running, standby]), "degraded");
    }
}
