use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};

use serde::{Deserialize, Serialize};

const TS_PACKET_SIZE: usize = 188;
const TS_SYNC_BYTE: u8 = 0x47;
const NULL_PID: u16 = 0x1FFF;
const MAX_TRACKED_PIDS: usize = 256;

/// Snapshot of lightweight MPEG-TS Continuity Counter (CC) integrity analysis.
///
/// NOTE: CC errors indicate detected MPEG-TS media continuity anomalies only;
/// they MUST NOT be equated to exact UDP/SRT packet loss counts or decoded video frame drops.
#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct TsCcSnapshot {
    /// Total valid 188-byte MPEG-TS packets inspected (unit: 188-byte TS packets, NOT SRT packets).
    pub ts_packets_total: u64,
    /// Detected continuity counter errors across non-null PIDs.
    pub cc_errors_total: u64,
    /// Lost 0x47 sync alignment events after TS lock was established.
    pub sync_errors_total: u64,
    /// Packets carrying Transport Error Indicator (TEI = 1).
    pub tei_errors_total: u64,
    /// Legal ISO/IEC 13818-1 single duplicate packets (not counted as CC errors).
    pub duplicate_packets_total: u64,
    /// Adaptation field discontinuity_indicator=1 events (expected CC reset, not counted as CC error).
    pub discontinuity_events_total: u64,
    /// Adaptation-only packets (AFC=2, no payload; CC does not increment per spec).
    pub adaptation_only_pkts_total: u64,
    /// Null stuffing packets (PID 0x1FFF; exempt from CC continuity checks).
    pub null_packets_total: u64,
    /// Payloads that did not contain valid 188-byte aligned MPEG-TS packets.
    pub non_ts_payloads_total: u64,
    /// Trailing partial bytes left over when payload length is not a multiple of 188.
    pub partial_ts_bytes_total: u64,
    /// Number of active non-null PIDs currently tracked in this session.
    pub active_pids: usize,
    /// True once at least one valid 188-byte TS packet has been observed in the current session.
    pub has_ts_lock: bool,
    /// Number of packets for untracked PIDs skipped because the PID table reached MAX_TRACKED_PIDS.
    #[serde(default)]
    pub pid_table_overflows_total: u64,
}

#[derive(Clone, Copy, Default)]
struct PidEntry {
    used: bool,
    pid: u16,
    last_cc: u8,
    dup_streak: u8,
    last_payload_hash: u64,
}

struct TsCcState {
    snap: TsCcSnapshot,
    pids: [PidEntry; MAX_TRACKED_PIDS],
    last_pid: u16,
    last_idx: usize,
    has_last: bool,
}

impl TsCcState {
    fn new() -> Self {
        Self {
            snap: TsCcSnapshot::default(),
            pids: [PidEntry::default(); MAX_TRACKED_PIDS],
            last_pid: 0,
            last_idx: 0,
            has_last: false,
        }
    }

    /// Reset per-session PID CC expectations on session switch / reconnect without resetting
    /// monotonic process-level cumulative counters.
    fn reset_session(&mut self) {
        self.pids = [PidEntry::default(); MAX_TRACKED_PIDS];
        self.last_pid = 0;
        self.last_idx = 0;
        self.has_last = false;
        self.snap.active_pids = 0;
        self.snap.has_ts_lock = false;
    }

    #[inline]
    fn lookup_or_insert_pid(&mut self, pid: u16) -> Option<(usize, bool)> {
        if self.has_last && self.last_pid == pid {
            let entry = &self.pids[self.last_idx];
            if entry.used && entry.pid == pid {
                return Some((self.last_idx, true));
            }
        }
        let mask = MAX_TRACKED_PIDS - 1;
        let start = (pid as usize * 40503) & mask;
        let mut first_empty = None;
        for step in 0..MAX_TRACKED_PIDS {
            let idx = (start + step) & mask;
            let entry = &self.pids[idx];
            if entry.used {
                if entry.pid == pid {
                    self.last_pid = pid;
                    self.last_idx = idx;
                    self.has_last = true;
                    return Some((idx, true));
                }
            } else {
                first_empty = Some(idx);
                break;
            }
        }
        if let Some(idx) = first_empty {
            self.pids[idx] = PidEntry {
                used: true,
                pid,
                last_cc: 0,
                dup_streak: 0,
                last_payload_hash: 0,
            };
            self.snap.active_pids += 1;
            self.last_pid = pid;
            self.last_idx = idx;
            self.has_last = true;
            return Some((idx, false));
        }
        None
    }

    fn observe_payload(&mut self, payload: &[u8]) {
        self.observe_payload_with(payload, |_| {});
    }

    fn observe_payload_with<F: FnMut(&[u8])>(&mut self, payload: &[u8], mut on_ts_packet: F) {
        let n = payload.len();
        if n < TS_PACKET_SIZE {
            if n > 0 {
                self.snap.non_ts_payloads_total += 1;
                self.snap.partial_ts_bytes_total += n as u64;
            }
            return;
        }

        // Check whether this payload looks like MPEG-TS at offset 0 (or after a sync rescan).
        let mut off = 0usize;
        let mut parsed_any = false;
        while off + TS_PACKET_SIZE <= n {
            if payload[off] != TS_SYNC_BYTE {
                if self.snap.has_ts_lock || parsed_any {
                    self.snap.sync_errors_total += 1;
                }
                // Try resyncing to a valid 0x47 boundary (require next 188-byte boundary sync if room).
                let mut found = None;
                for j in (off + 1)..=(n - TS_PACKET_SIZE) {
                    if payload[j] == TS_SYNC_BYTE
                        && (j + TS_PACKET_SIZE >= n || payload[j + TS_PACKET_SIZE] == TS_SYNC_BYTE)
                    {
                        found = Some(j);
                        break;
                    }
                }
                match found {
                    Some(j) => {
                        off = j;
                    }
                    None => {
                        if !parsed_any {
                            self.snap.non_ts_payloads_total += 1;
                        } else {
                            self.snap.partial_ts_bytes_total += (n - off) as u64;
                        }
                        return;
                    }
                }
            }

            // Before accepting the very first TS lock on an unknown payload, require a second
            // 0x47 sync byte when a full following packet exists at `off + TS_PACKET_SIZE`.
            if !self.snap.has_ts_lock && !parsed_any && off + 2 * TS_PACKET_SIZE <= n {
                if payload[off + TS_PACKET_SIZE] != TS_SYNC_BYTE {
                    self.snap.non_ts_payloads_total += 1;
                    return;
                }
            }

            let pkt = &payload[off..off + TS_PACKET_SIZE];
            self.inspect_ts_packet(pkt);
            if (pkt[1] & 0x80) == 0 {
                on_ts_packet(pkt);
            }
            parsed_any = true;
            self.snap.has_ts_lock = true;
            off += TS_PACKET_SIZE;
        }

        if off < n {
            self.snap.partial_ts_bytes_total += (n - off) as u64;
        }
    }

    fn inspect_ts_packet(&mut self, pkt: &[u8]) {
        self.snap.ts_packets_total += 1;

        // Transport Error Indicator (TEI)
        if (pkt[1] & 0x80) != 0 {
            self.snap.tei_errors_total += 1;
            return;
        }

        let pid = (u16::from(pkt[1] & 0x1F) << 8) | u16::from(pkt[2]);
        if pid == NULL_PID {
            self.snap.null_packets_total += 1;
            return;
        }

        let afc = (pkt[3] >> 4) & 0x03;
        let cc = pkt[3] & 0x0F;

        let mut discontinuity = false;
        let mut payload_start = 4usize;

        if afc == 2 || afc == 3 {
            let afl = usize::from(pkt[4]);
            if afl > 0 && (pkt[5] & 0x80) != 0 {
                discontinuity = true;
                self.snap.discontinuity_events_total += 1;
            }
            payload_start = 5 + afl;
        }

        if afc == 0 {
            // Reserved AFC; no payload, do not advance CC.
            return;
        }

        if afc == 2 {
            // Adaptation-only packet (no payload): CC does not increment per ISO/IEC 13818-1.
            self.snap.adaptation_only_pkts_total += 1;
            if discontinuity {
                if let Some((idx, _)) = self.lookup_or_insert_pid(pid) {
                    // Reset expectation to current CC so next payload packet expects (cc + 1) & 0x0F.
                    self.pids[idx].last_cc = cc;
                    self.pids[idx].dup_streak = 0;
                    self.pids[idx].last_payload_hash = 0;
                } else {
                    self.snap.pid_table_overflows_total += 1;
                }
            }
            return;
        }

        // AFC == 1 (payload only) or AFC == 3 (adaptation + payload)
        if payload_start >= TS_PACKET_SIZE {
            // Malformed adaptation field length consuming entire packet; treat safely without panicking.
            self.snap.sync_errors_total += 1;
            return;
        }
        let pay_hash = fast_hash_64(&pkt[payload_start..]);

        let Some((idx, existed)) = self.lookup_or_insert_pid(pid) else {
            self.snap.pid_table_overflows_total += 1;
            return;
        };

        if !existed || discontinuity {
            self.pids[idx].last_cc = cc;
            self.pids[idx].dup_streak = 0;
            self.pids[idx].last_payload_hash = pay_hash;
            return;
        }

        let prev_cc = self.pids[idx].last_cc;
        let expected_cc = (prev_cc + 1) & 0x0F;

        if cc == expected_cc {
            self.pids[idx].last_cc = cc;
            self.pids[idx].dup_streak = 0;
            self.pids[idx].last_payload_hash = pay_hash;
        } else if cc == prev_cc {
            // ISO/IEC 13818-1 §2.4.3.3 allows at most ONE consecutive duplicate packet
            // carrying the same continuity counter and identical payload.
            if self.pids[idx].dup_streak == 0 && self.pids[idx].last_payload_hash == pay_hash {
                self.snap.duplicate_packets_total += 1;
                self.pids[idx].dup_streak = 1;
            } else {
                self.snap.cc_errors_total += 1;
                self.pids[idx].dup_streak = self.pids[idx].dup_streak.saturating_add(1);
                self.pids[idx].last_payload_hash = pay_hash;
            }
        } else {
            self.snap.cc_errors_total += 1;
            self.pids[idx].last_cc = cc;
            self.pids[idx].dup_streak = 0;
            self.pids[idx].last_payload_hash = pay_hash;
        }
    }
}

#[derive(Default)]
struct TsCcShared {
    ts_packets_total: AtomicU64,
    cc_errors_total: AtomicU64,
    sync_errors_total: AtomicU64,
    tei_errors_total: AtomicU64,
    duplicate_packets_total: AtomicU64,
    discontinuity_events_total: AtomicU64,
    adaptation_only_pkts_total: AtomicU64,
    null_packets_total: AtomicU64,
    non_ts_payloads_total: AtomicU64,
    partial_ts_bytes_total: AtomicU64,
    active_pids: AtomicUsize,
    has_ts_lock: AtomicBool,
    pid_table_overflows_total: AtomicU64,
}

/// Lock-free reader handle for publishing MPEG-TS CC snapshots to the read-only HTTP API.
#[derive(Clone)]
pub struct TsCcReader {
    shared: Arc<TsCcShared>,
}

impl TsCcReader {
    pub fn snapshot(&self) -> TsCcSnapshot {
        let has_ts_lock = self.shared.has_ts_lock.load(Ordering::Acquire);
        TsCcSnapshot {
            ts_packets_total: self.shared.ts_packets_total.load(Ordering::Relaxed),
            cc_errors_total: self.shared.cc_errors_total.load(Ordering::Relaxed),
            sync_errors_total: self.shared.sync_errors_total.load(Ordering::Relaxed),
            tei_errors_total: self.shared.tei_errors_total.load(Ordering::Relaxed),
            duplicate_packets_total: self.shared.duplicate_packets_total.load(Ordering::Relaxed),
            discontinuity_events_total: self.shared.discontinuity_events_total.load(Ordering::Relaxed),
            adaptation_only_pkts_total: self.shared.adaptation_only_pkts_total.load(Ordering::Relaxed),
            null_packets_total: self.shared.null_packets_total.load(Ordering::Relaxed),
            non_ts_payloads_total: self.shared.non_ts_payloads_total.load(Ordering::Relaxed),
            partial_ts_bytes_total: self.shared.partial_ts_bytes_total.load(Ordering::Relaxed),
            active_pids: self.shared.active_pids.load(Ordering::Relaxed),
            has_ts_lock,
            pid_table_overflows_total: self.shared.pid_table_overflows_total.load(Ordering::Relaxed),
        }
    }
}

/// Single-writer MPEG-TS CC analyzer with zero mutex locking on the media hot path.
/// Only changed counters are flushed to atomics once per SRT message.
pub struct TsCcWriter {
    state: TsCcState,
    published: TsCcSnapshot,
    shared: Arc<TsCcShared>,
}

impl TsCcWriter {
    pub fn new() -> (Self, TsCcReader) {
        let shared = Arc::new(TsCcShared::default());
        let reader = TsCcReader {
            shared: Arc::clone(&shared),
        };
        (
            Self {
                state: TsCcState::new(),
                published: TsCcSnapshot::default(),
                shared,
            },
            reader,
        )
    }

    pub fn observe(&mut self, payload: &[u8]) {
        self.observe_with(payload, |_| {});
    }

    pub fn observe_with<F: FnMut(&[u8])>(&mut self, payload: &[u8], on_ts_packet: F) {
        self.state.observe_payload_with(payload, on_ts_packet);
        self.publish_delta();
    }

    pub fn reset_session(&mut self) {
        self.state.reset_session();
        self.publish_delta();
    }

    #[inline]
    fn publish_delta(&mut self) {
        let cur = &self.state.snap;
        let pub_snap = &mut self.published;
        macro_rules! sync_u64 {
            ($field:ident) => {
                if cur.$field != pub_snap.$field {
                    self.shared.$field.store(cur.$field, Ordering::Relaxed);
                    pub_snap.$field = cur.$field;
                }
            };
        }
        sync_u64!(ts_packets_total);
        sync_u64!(cc_errors_total);
        sync_u64!(sync_errors_total);
        sync_u64!(tei_errors_total);
        sync_u64!(duplicate_packets_total);
        sync_u64!(discontinuity_events_total);
        sync_u64!(adaptation_only_pkts_total);
        sync_u64!(null_packets_total);
        sync_u64!(non_ts_payloads_total);
        sync_u64!(partial_ts_bytes_total);
        sync_u64!(pid_table_overflows_total);
        if cur.active_pids != pub_snap.active_pids {
            self.shared
                .active_pids
                .store(cur.active_pids, Ordering::Relaxed);
            pub_snap.active_pids = cur.active_pids;
        }
        if cur.has_ts_lock != pub_snap.has_ts_lock {
            self.shared
                .has_ts_lock
                .store(cur.has_ts_lock, Ordering::Release);
            pub_snap.has_ts_lock = cur.has_ts_lock;
        }
    }
}

/// Thread-safe, non-blocking MPEG-TS CC analyzer shared between a media worker and read-only stats API.
pub struct TsCcMeter {
    inner: Mutex<TsCcState>,
}

impl Default for TsCcMeter {
    fn default() -> Self {
        Self::new()
    }
}

impl TsCcMeter {
    pub fn new() -> Self {
        Self {
            inner: Mutex::new(TsCcState::new()),
        }
    }

    pub fn observe(&self, payload: &[u8]) {
        let mut guard = self.inner.lock().unwrap();
        guard.observe_payload(payload);
    }

    pub fn reset_session(&self) {
        let mut guard = self.inner.lock().unwrap();
        guard.reset_session();
    }

    pub fn snapshot(&self) -> TsCcSnapshot {
        self.inner.lock().unwrap().snap.clone()
    }
}

#[inline]
fn fast_hash_64(bytes: &[u8]) -> u64 {
    const K1: u64 = 0x9e37_79b9_7f4a_7c15;
    const K2: u64 = 0xbf58_476d_1ce4_e5b9;
    let mut h1 = (bytes.len() as u64).wrapping_mul(K1) ^ 0xcbf2_9ce4_8422_2325;
    let mut h2 = 0x94d0_49bb_1331_11eb_u64;
    let mut chunks = bytes.chunks_exact(16);
    for chunk in &mut chunks {
        let a = u64::from_le_bytes(chunk[0..8].try_into().unwrap());
        let b = u64::from_le_bytes(chunk[8..16].try_into().unwrap());
        h1 = (h1 ^ a).wrapping_mul(K1).rotate_left(27);
        h2 = (h2 ^ b).wrapping_mul(K2).rotate_left(31);
    }
    let rem = chunks.remainder();
    if rem.len() >= 8 {
        let a = u64::from_le_bytes(rem[0..8].try_into().unwrap());
        h1 = (h1 ^ a).wrapping_mul(K1);
        for &byte in &rem[8..] {
            h2 = (h2 ^ u64::from(byte)).wrapping_mul(K2);
        }
    } else {
        for &byte in rem {
            h1 = (h1 ^ u64::from(byte)).wrapping_mul(K1);
        }
    }
    let mut h = h1 ^ h2.rotate_left(19);
    h ^= h >> 30;
    h = h.wrapping_mul(K2);
    h ^= h >> 27;
    h
}

#[cfg(test)]
mod tests {
    use super::*;

    fn make_ts(pid: u16, cc: u8, afc: u8, discont: bool, tei: bool, fill: u8) -> [u8; 188] {
        let mut p = [fill; 188];
        p[0] = 0x47;
        p[1] = (if tei { 0x80 } else { 0x00 }) | ((pid >> 8) as u8 & 0x1F);
        p[2] = (pid & 0xFF) as u8;
        p[3] = ((afc & 0x03) << 4) | (cc & 0x0F);
        if afc == 2 {
            p[4] = 183;
            p[5] = if discont { 0x80 } else { 0x00 };
        } else if afc == 3 {
            p[4] = 1;
            p[5] = if discont { 0x80 } else { 0x00 };
        }
        p
    }

    #[test]
    fn valid_multi_pid_wrap_adaptation_null_dup_and_discontinuity() {
        let meter = TsCcMeter::new();
        let mut stream = Vec::new();

        // Interleave PID 0x100 (wraps 14->15->0->1) and PID 0x101 (0->1) + null PID + adaptation-only
        stream.extend_from_slice(&make_ts(0x100, 14, 1, false, false, 0xA1));
        stream.extend_from_slice(&make_ts(0x101, 0, 1, false, false, 0xB1));
        stream.extend_from_slice(&make_ts(0x1FFF, 7, 1, false, false, 0xFF)); // null PID (any CC)
        stream.extend_from_slice(&make_ts(0x100, 15, 1, false, false, 0xA2));
        // Legal exact 1 duplicate packet for PID 0x100 (same CC=15, identical payload 0xA2)
        stream.extend_from_slice(&make_ts(0x100, 15, 1, false, false, 0xA2));
        // Adaptation-only packet on PID 0x100 (CC stays 15, no error)
        stream.extend_from_slice(&make_ts(0x100, 15, 2, false, false, 0x00));
        // Wrap 15 -> 0
        stream.extend_from_slice(&make_ts(0x100, 0, 1, false, false, 0xA3));
        stream.extend_from_slice(&make_ts(0x101, 1, 1, false, false, 0xB2));
        // Discontinuity indicator jumps PID 0x100 to CC=9 without counting a CC error
        stream.extend_from_slice(&make_ts(0x100, 9, 3, true, false, 0xA4));
        stream.extend_from_slice(&make_ts(0x100, 10, 1, false, false, 0xA5));
        stream.extend_from_slice(&make_ts(0x1FFF, 3, 1, false, false, 0xFF)); // another null PID

        meter.observe(&stream);
        let snap = meter.snapshot();
        assert!(snap.has_ts_lock);
        assert_eq!(snap.ts_packets_total, 11);
        assert_eq!(snap.cc_errors_total, 0);
        assert_eq!(snap.sync_errors_total, 0);
        assert_eq!(snap.tei_errors_total, 0);
        assert_eq!(snap.duplicate_packets_total, 1);
        assert_eq!(snap.discontinuity_events_total, 1);
        assert_eq!(snap.adaptation_only_pkts_total, 1);
        assert_eq!(snap.null_packets_total, 2);
        assert_eq!(snap.active_pids, 2);
    }

    #[test]
    fn detects_cc_jump_triple_duplicate_tei_sync_and_session_reset() {
        let meter = TsCcMeter::new();
        let mut s = Vec::new();
        s.extend_from_slice(&make_ts(0x100, 0, 1, false, false, 0x11));
        s.extend_from_slice(&make_ts(0x100, 1, 1, false, false, 0x12));
        // Missing CC=2 -> jump to 3 => 1 CC error
        s.extend_from_slice(&make_ts(0x100, 3, 1, false, false, 0x13));
        // Legal dup (CC=3, same payload) => dup +1, no error
        s.extend_from_slice(&make_ts(0x100, 3, 1, false, false, 0x13));
        // Illegal 3rd consecutive same CC=3 => CC error +1
        s.extend_from_slice(&make_ts(0x100, 3, 1, false, false, 0x13));
        // TEI set => TEI +1 (does not add CC error)
        s.extend_from_slice(&make_ts(0x100, 8, 1, false, true, 0x14));
        // Next valid packet continues from last_cc=3 -> CC=4 (no extra CC error)
        s.extend_from_slice(&make_ts(0x100, 4, 1, false, false, 0x15));

        meter.observe(&s);
        let snap = meter.snapshot();
        assert_eq!(snap.cc_errors_total, 2);
        assert_eq!(snap.duplicate_packets_total, 1);
        assert_eq!(snap.tei_errors_total, 1);

        // Corrupt sync byte after lock
        let mut bad_sync = make_ts(0x100, 5, 1, false, false, 0x16);
        bad_sync[0] = 0x00;
        let mut mixed = Vec::new();
        mixed.extend_from_slice(&bad_sync);
        mixed.extend_from_slice(&make_ts(0x100, 5, 1, false, false, 0x16));
        meter.observe(&mixed);
        let snap2 = meter.snapshot();
        assert_eq!(snap2.sync_errors_total, 1);
        assert_eq!(snap2.cc_errors_total, 2); // recovered cleanly onto CC=5

        // Session switch resets PID expectations without resetting cumulative counters
        meter.reset_session();
        meter.observe(&make_ts(0x100, 12, 1, false, false, 0x99));
        let snap3 = meter.snapshot();
        assert_eq!(snap3.cc_errors_total, 2); // no bogus CC error after session reset
    }

    #[test]
    fn non_ts_and_partial_payloads_do_not_produce_false_cc_errors() {
        let meter = TsCcMeter::new();
        meter.observe(&[0xDEu8; 40]); // 40 bytes < 188
        meter.observe(&[0x12; 500]); // non-TS binary > 188
        let snap = meter.snapshot();
        assert!(!snap.has_ts_lock);
        assert_eq!(snap.ts_packets_total, 0);
        assert_eq!(snap.cc_errors_total, 0);
        assert_eq!(snap.non_ts_payloads_total, 2);
        assert_eq!(snap.partial_ts_bytes_total, 40);
    }

    #[test]
    fn lock_free_writer_reader_and_single_pass_callback() {
        let (mut writer, reader) = TsCcWriter::new();
        let mut stream = Vec::new();
        stream.extend_from_slice(&make_ts(0x100, 0, 1, false, false, 0x11));
        stream.extend_from_slice(&make_ts(0x100, 1, 1, false, true, 0x12)); // TEI=1 skipped by callback
        stream.extend_from_slice(&make_ts(0x100, 1, 1, false, false, 0x13));

        let mut seen = Vec::new();
        writer.observe_with(&stream, |pkt| seen.push(pkt[187]));
        assert_eq!(seen, vec![0x11, 0x13]);

        let snap = reader.snapshot();
        assert!(snap.has_ts_lock);
        assert_eq!(snap.ts_packets_total, 3);
        assert_eq!(snap.tei_errors_total, 1);
        assert_eq!(snap.cc_errors_total, 0);
        assert_eq!(snap.active_pids, 1);

        writer.reset_session();
        let reset = reader.snapshot();
        assert!(!reset.has_ts_lock);
        assert_eq!(reset.active_pids, 0);
        assert_eq!(reset.ts_packets_total, 3);
        assert_eq!(reset.tei_errors_total, 1);
    }

    #[test]
    fn resync_at_last_packet_boundary_never_panics() {
        let mut st = TsCcState::new();
        let mut payload = vec![0x00u8; 7 * TS_PACKET_SIZE];
        let last = payload.len() - TS_PACKET_SIZE;
        payload[last] = TS_SYNC_BYTE;
        payload[last + 1] = 0x01;
        payload[last + 2] = 0x00;
        payload[last + 3] = 0x10;
        st.observe_payload(&payload);
        assert_eq!(st.snap.ts_packets_total, 1);
        assert!(st.snap.has_ts_lock);
    }

    #[test]
    fn pid_table_overflow_is_counted() {
        let mut st = TsCcState::new();
        for pid in 0..(MAX_TRACKED_PIDS as u16 + 5) {
            let pkt = make_ts(pid, 0, 1, false, false, 0xAA);
            st.observe_payload(&pkt);
        }
        assert_eq!(st.snap.active_pids, MAX_TRACKED_PIDS);
        assert_eq!(st.snap.pid_table_overflows_total, 5);
    }
}
