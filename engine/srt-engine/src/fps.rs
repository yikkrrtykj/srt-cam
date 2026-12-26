use std::sync::atomic::{AtomicI64, AtomicU64, Ordering};

const TS_PACKET_SIZE: usize = 188;
const TS_SYNC_BYTE: u8 = 0x47;
const FPS_RING_SIZE: usize = 512;
const FPS_TARGET_WINDOW_NS: i64 = 3_000_000_000;
const FPS_MIN_WINDOW_NS: i64 = 500_000_000;
const FPS_GAP_RESET_NS: i64 = 2_000_000_000;
const FPS_STALE_NS: i64 = 3_000_000_000;

const PTS_MODULUS: u64 = 1u64 << 33;
const PTS_HALF_MODULUS: u64 = 1u64 << 32;
const PTS_REORDER_MARGIN: usize = 6; // covers up to 5-frame B-frame reorder depth
const PTS_BURST_MARGIN_NS: i64 = 120_000_000;
const PTS_MIN_SPAN_NS: i64 = 400_000_000;
const PTS_MAX_SPAN_NS: i64 = 12_000_000_000;
const FPS_RECALC_INTERVAL_NS: i64 = 200_000_000;

#[derive(Clone, Copy, Default)]
struct FrameMark {
    wall_ns: i64,
    pts: u64,
    has_pts: bool,
}

/// Inline zero-allocation MPEG-TS video PES FPS meter with B-frame-safe PTS-exact measurement.
///
/// Only the ingest thread mutates the internal parser state via `observe`, while the HTTP/stats
/// threads read the latest published FPS lock-free via `FpsReader`.
pub struct TsFpsMeter {
    pmt_pid: u16,
    video_pid: u16,
    has_last_pts: bool,
    last_pts: u64,
    last_calc_ns: i64,

    ring: [FrameMark; FPS_RING_SIZE],
    ring_head: usize,
    ring_count: usize,

    shared: std::sync::Arc<FpsShared>,
}

pub struct FpsShared {
    fps_bits: AtomicU64,
    last_frame_ns: AtomicI64,
}

#[derive(Clone)]
pub struct FpsReader {
    shared: std::sync::Arc<FpsShared>,
}

impl FpsReader {
    pub fn fps(&self, now_ns: i64) -> f64 {
        let last = self.shared.last_frame_ns.load(Ordering::Acquire);
        if last == 0 || now_ns.saturating_sub(last) > FPS_STALE_NS {
            return 0.0;
        }
        f64::from_bits(self.shared.fps_bits.load(Ordering::Relaxed))
    }
}

impl TsFpsMeter {
    pub fn new() -> (Self, FpsReader) {
        let shared = std::sync::Arc::new(FpsShared {
            fps_bits: AtomicU64::new(0),
            last_frame_ns: AtomicI64::new(0),
        });
        let reader = FpsReader {
            shared: std::sync::Arc::clone(&shared),
        };
        (
            Self {
                pmt_pid: 0,
                video_pid: 0,
                has_last_pts: false,
                last_pts: 0,
                last_calc_ns: 0,
                ring: [FrameMark::default(); FPS_RING_SIZE],
                ring_head: 0,
                ring_count: 0,
                shared,
            },
            reader,
        )
    }

    pub fn reset(&mut self) {
        self.pmt_pid = 0;
        self.video_pid = 0;
        self.has_last_pts = false;
        self.last_pts = 0;
        self.last_calc_ns = 0;
        self.ring_head = 0;
        self.ring_count = 0;
        self.shared.fps_bits.store(0, Ordering::Relaxed);
        self.shared.last_frame_ns.store(0, Ordering::Relaxed);
    }

    pub fn observe(&mut self, payload: &[u8], now_ns: i64) {
        let n = payload.len();
        if n < TS_PACKET_SIZE {
            return;
        }
        let mut off = 0;
        while off + TS_PACKET_SIZE <= n {
            if payload[off] != TS_SYNC_BYTE {
                let mut found = None;
                for j in (off + 1)..=(n - TS_PACKET_SIZE) {
                    if payload[j] == TS_SYNC_BYTE {
                        found = Some(j);
                        break;
                    }
                }
                match found {
                    Some(j) => off = j,
                    None => return,
                }
            }
            self.inspect_packet(&payload[off..off + TS_PACKET_SIZE], now_ns);
            off += TS_PACKET_SIZE;
        }
    }

    /// Inspect a single already-synced 188-byte MPEG-TS packet (used in the single-pass ingest path).
    #[inline]
    pub(crate) fn observe_ts_packet(&mut self, pkt: &[u8], now_ns: i64) {
        self.inspect_packet(pkt, now_ns);
    }

    fn inspect_packet(&mut self, pkt: &[u8], now_ns: i64) {
        // Fast path: ignore packets without Payload Unit Start Indicator (PUSI).
        if (pkt[1] & 0x40) == 0 {
            return;
        }
        let afc = (pkt[3] >> 4) & 0x03;
        if afc != 1 && afc != 3 {
            return;
        }
        let pay_off = if afc == 3 {
            5 + usize::from(pkt[4])
        } else {
            4
        };
        if pay_off >= TS_PACKET_SIZE {
            return;
        }
        let pay = &pkt[pay_off..];
        if pay.len() < 4 {
            return;
        }

        let pid = (u16::from(pkt[1] & 0x1F) << 8) | u16::from(pkt[2]);

        if pid == 0x0000 {
            self.parse_pat(pay);
            return;
        }
        if self.pmt_pid != 0 && pid == self.pmt_pid {
            self.parse_pmt(pay);
            return;
        }

        // Skip scrambled TS packets (transport_scrambling_control != 0).
        if (pkt[3] & 0xC0) != 0 {
            return;
        }
        // Video PES start code: 00 00 01 E0..EF
        if pay[0] == 0x00 && pay[1] == 0x00 && pay[2] == 0x01 && (0xE0..=0xEF).contains(&pay[3]) {
            if self.video_pid == 0 {
                self.video_pid = pid;
            }
            if pid == self.video_pid {
                let mut pts = 0u64;
                let mut has_pts = false;
                if pay.len() >= 14
                    && (pay[6] & 0xC0) == 0x80
                    && (pay[7] & 0x80) != 0
                    && pay[8] >= 5
                {
                    pts = parse_pts(&pay[9..14]);
                    has_pts = true;
                    if self.has_last_pts && pts == self.last_pts {
                        return;
                    }
                    self.has_last_pts = true;
                    self.last_pts = pts;
                }
                self.record_frame(now_ns, pts, has_pts);
            }
        }
    }

    fn parse_pat(&mut self, pay: &[u8]) {
        let sec_start = 1 + usize::from(pay[0]);
        if sec_start + 12 > pay.len() {
            return;
        }
        let sec = &pay[sec_start..];
        if sec[0] != 0x00 {
            return;
        }
        let sec_len = (usize::from(sec[1] & 0x0F) << 8) | usize::from(sec[2]);
        let end = (3 + sec_len).saturating_sub(4).min(sec.len());
        let mut i = 8;
        while i + 4 <= end {
            let prog_num = (u16::from(sec[i]) << 8) | u16::from(sec[i + 1]);
            if prog_num != 0 {
                let pmt_pid = (u16::from(sec[i + 2] & 0x1F) << 8) | u16::from(sec[i + 3]);
                if pmt_pid != 0 {
                    self.pmt_pid = pmt_pid;
                }
                return;
            }
            i += 4;
        }
    }

    fn parse_pmt(&mut self, pay: &[u8]) {
        let sec_start = 1 + usize::from(pay[0]);
        if sec_start + 16 > pay.len() {
            return;
        }
        let sec = &pay[sec_start..];
        if sec[0] != 0x02 {
            return;
        }
        let sec_len = (usize::from(sec[1] & 0x0F) << 8) | usize::from(sec[2]);
        let end = (3 + sec_len).saturating_sub(4).min(sec.len());
        let prog_info_len = (usize::from(sec[10] & 0x0F) << 8) | usize::from(sec[11]);
        let mut i = 12 + prog_info_len;
        while i + 5 <= end {
            let stream_type = sec[i];
            let elem_pid = (u16::from(sec[i + 1] & 0x1F) << 8) | u16::from(sec[i + 2]);
            let es_info_len = (usize::from(sec[i + 3] & 0x0F) << 8) | usize::from(sec[i + 4]);
            if is_video_stream_type(stream_type) && elem_pid != 0 {
                if self.video_pid != elem_pid {
                    self.video_pid = elem_pid;
                    self.ring_count = 0;
                    self.has_last_pts = false;
                }
                return;
            }
            i += 5 + es_info_len;
        }
    }

    fn record_frame(&mut self, mut now_ns: i64, pts: u64, has_pts: bool) {
        if self.ring_count > 0 {
            let prev_idx = (self.ring_head + FPS_RING_SIZE - 1) % FPS_RING_SIZE;
            let prev_ns = self.ring[prev_idx].wall_ns;
            if now_ns < prev_ns {
                now_ns = prev_ns;
            } else if now_ns - prev_ns > FPS_GAP_RESET_NS {
                self.ring_count = 0;
            }
        }

        self.ring[self.ring_head] = FrameMark {
            wall_ns: now_ns,
            pts,
            has_pts,
        };
        self.ring_head = (self.ring_head + 1) % FPS_RING_SIZE;
        if self.ring_count < FPS_RING_SIZE {
            self.ring_count += 1;
        }
        if self.ring_count < 3 {
            return;
        }

        if self.ring_count >= 32
            && self.last_calc_ns > 0
            && now_ns.saturating_sub(self.last_calc_ns) < FPS_RECALC_INTERVAL_NS
        {
            if self.shared.last_frame_ns.load(Ordering::Relaxed) != 0 {
                self.shared.last_frame_ns.store(now_ns, Ordering::Relaxed);
            }
            return;
        }

        let mut best_steps = 0usize;
        let mut best_dt = 0i64;
        let mut best_pts_diff = 0i64;
        let mut has_base_pts = has_pts;
        let mut base_pts = pts;
        let mut min_pts_off = 0i64;
        let mut max_pts_off = 0i64;

        for steps in 1..self.ring_count {
            let idx = (self.ring_head + FPS_RING_SIZE - 1 - steps) % FPS_RING_SIZE;
            let mark = self.ring[idx];
            if mark.has_pts {
                if !has_base_pts {
                    has_base_pts = true;
                    base_pts = mark.pts;
                } else {
                    let off = signed_pts_diff(mark.pts, base_pts);
                    if off < min_pts_off {
                        min_pts_off = off;
                    }
                    if off > max_pts_off {
                        max_pts_off = off;
                    }
                }
            }
            let dt = now_ns - mark.wall_ns;
            if dt >= FPS_MIN_WINDOW_NS {
                best_steps = steps;
                best_dt = dt;
                best_pts_diff = if has_base_pts && max_pts_off > min_pts_off {
                    max_pts_off - min_pts_off
                } else {
                    0
                };
                if dt >= FPS_TARGET_WINDOW_NS {
                    break;
                }
            }
        }

        if best_steps < 2 || best_dt < FPS_MIN_WINDOW_NS {
            return;
        }

        self.last_calc_ns = now_ns;
        if let Some(fps) = self.measure_pts_window_fps(best_steps + 1, best_dt) {
            self.publish_fps(fps, now_ns);
            return;
        }

        let mut eff_dt = best_dt;
        if best_pts_diff > 0 {
            let best_pts_span_ns = (best_pts_diff as i128 * 100_000 / 9) as i64;
            if best_pts_span_ns > best_dt + PTS_BURST_MARGIN_NS && best_pts_span_ns <= PTS_MAX_SPAN_NS {
                eff_dt = best_pts_span_ns;
            }
        }
        let fps = (best_steps as f64) / ((eff_dt as f64) / 1e9);
        self.publish_fps(fps, now_ns);
    }

    fn measure_pts_window_fps(&self, count: usize, wall_dt: i64) -> Option<f64> {
        if count < 2 * PTS_REORDER_MARGIN + 6 {
            return None;
        }
        let oldest_offset = count - 1;
        let mark_at = |k: usize| -> FrameMark {
            let idx = (self.ring_head + FPS_RING_SIZE - 1 - (oldest_offset - k)) % FPS_RING_SIZE;
            self.ring[idx]
        };

        let first = mark_at(0);
        if !first.has_pts {
            return None;
        }
        let base_pts = first.pts;

        let mut lo_off = 0i64;
        for k in 0..PTS_REORDER_MARGIN {
            let mk = mark_at(k);
            if !mk.has_pts {
                return None;
            }
            let off = signed_pts_diff(mk.pts, base_pts);
            if k == 0 || off > lo_off {
                lo_off = off;
            }
        }

        let mut hi_off = 0i64;
        for k in (count - PTS_REORDER_MARGIN)..count {
            let mk = mark_at(k);
            if !mk.has_pts {
                return None;
            }
            let off = signed_pts_diff(mk.pts, base_pts);
            if k == count - PTS_REORDER_MARGIN || off < hi_off {
                hi_off = off;
            }
        }
        if hi_off <= lo_off {
            return None;
        }

        let pts_span_ns = ((hi_off - lo_off) as i128 * 100_000 / 9) as i64;
        if !(PTS_MIN_SPAN_NS..=PTS_MAX_SPAN_NS).contains(&pts_span_ns) {
            return None;
        }
        if wall_dt > pts_span_ns * 2 {
            return None;
        }

        let mut in_range = 0usize;
        for k in 0..count {
            let mk = mark_at(k);
            if !mk.has_pts {
                return None;
            }
            let off = signed_pts_diff(mk.pts, base_pts);
            if off > lo_off && off <= hi_off {
                in_range += 1;
            }
        }
        if in_range < 4 {
            return None;
        }
        Some((in_range as f64) / ((pts_span_ns as f64) / 1e9))
    }

    fn publish_fps(&self, fps: f64, now_ns: i64) {
        if !(1.0..=240.0).contains(&fps) {
            return;
        }
        let rounded = (fps * 100.0).round() / 100.0;
        self.shared
            .fps_bits
            .store(rounded.to_bits(), Ordering::Relaxed);
        self.shared.last_frame_ns.store(now_ns, Ordering::Release);
    }
}

fn signed_pts_diff(a: u64, b: u64) -> i64 {
    let d = a.wrapping_sub(b) & (PTS_MODULUS - 1);
    if d >= PTS_HALF_MODULUS {
        (d as i64) - (PTS_MODULUS as i64)
    } else {
        d as i64
    }
}

fn is_video_stream_type(st: u8) -> bool {
    matches!(st, 0x01 | 0x02 | 0x10 | 0x1B | 0x24 | 0x42 | 0xEA)
}

fn parse_pts(b: &[u8]) -> u64 {
    (u64::from(b[0] & 0x0E) << 29)
        | (u64::from(b[1]) << 22)
        | (u64::from(b[2] & 0xFE) << 14)
        | (u64::from(b[3]) << 7)
        | (u64::from(b[4]) >> 1)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn encode_pts(pts: u64) -> [u8; 5] {
        [
            0x21 | (((pts >> 29) & 0x0E) as u8),
            ((pts >> 22) & 0xFF) as u8,
            0x01 | (((pts >> 14) & 0xFE) as u8),
            ((pts >> 7) & 0xFF) as u8,
            0x01 | (((pts << 1) & 0xFE) as u8),
        ]
    }

    pub fn make_video_pes_ts(pid: u16, pts: u64) -> [u8; 188] {
        let mut pkt = [0xFFu8; 188];
        pkt[0] = 0x47;
        pkt[1] = 0x40 | ((pid >> 8) as u8 & 0x1F);
        pkt[2] = (pid & 0xFF) as u8;
        pkt[3] = 0x10;
        pkt[4] = 0x00;
        pkt[5] = 0x00;
        pkt[6] = 0x01;
        pkt[7] = 0xE0;
        pkt[8] = 0x00;
        pkt[9] = 0x00;
        pkt[10] = 0x80;
        pkt[11] = 0x80; // PTS present
        pkt[12] = 0x05;
        let pts_bytes = encode_pts(pts);
        pkt[13..18].copy_from_slice(&pts_bytes);
        pkt
    }

    #[test]
    fn b_frame_reordered_5994_fps_is_exact_under_arrival_jitter() {
        let (mut meter, reader) = TsFpsMeter::new();
        // 59.94 fps -> 90000 / (60000/1001) = 1501.5 ticks/frame
        // Simulate IBBP decode-order B-frame reordering + +/- 35ms arrival jitter
        let gop_offsets: [i64; 4] = [0, 3, 1, 2];
        let mut now_ns = 1_000_000_000i64;
        for i in 0..240usize {
            let gop_base = (i / 4) * 4;
            let disp_idx = gop_base + gop_offsets[i % 4] as usize;
            let pts = ((disp_idx as f64) * 1501.5).round() as u64;
            let pkt = make_video_pes_ts(0x0100, pts);
            let jitter = if i % 2 == 0 { 25_000_000 } else { -18_000_000 };
            let wall = now_ns + (i as i64) * 16_683_333 + jitter;
            meter.observe(&pkt, wall);
        }
        now_ns += 240 * 16_683_333;
        let fps = reader.fps(now_ns);
        assert!(
            (fps - 59.94).abs() < 0.15,
            "expected ~59.94 fps with B-frame reorder & jitter, got {fps}"
        );
        // After >3s silence, fps becomes 0
        assert_eq!(reader.fps(now_ns + 4_000_000_000), 0.0);
    }

    #[test]
    fn b_frame_reordered_5994_fps_survives_33bit_pts_wraparound() {
        let (mut meter, reader) = TsFpsMeter::new();
        // Start 120 frames before 2^33 so the window crosses the 33-bit PTS wrap boundary.
        let start_pts = PTS_MODULUS - 120 * 1502;
        let gop_offsets: [i64; 4] = [0, 3, 1, 2];
        let mut now_ns = 1_000_000_000i64;
        for i in 0..240usize {
            let gop_base = (i / 4) * 4;
            let disp_idx = gop_base + gop_offsets[i % 4] as usize;
            let delta = ((disp_idx as f64) * 1501.5).round() as u64;
            let pts = (start_pts + delta) & (PTS_MODULUS - 1);
            let pkt = make_video_pes_ts(0x0100, pts);
            let jitter = if i % 2 == 0 { 25_000_000 } else { -25_000_000 };
            let wall = now_ns + (i as i64) * 16_683_333 + jitter;
            meter.observe_ts_packet(&pkt, wall);
        }
        now_ns += 240 * 16_683_333;
        let fps = reader.fps(now_ns);
        assert!(
            (fps - 59.94).abs() < 0.15,
            "expected ~59.94 fps across 33-bit PTS wraparound, got {fps}"
        );
    }
}
