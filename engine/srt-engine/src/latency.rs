use std::sync::Mutex;

use serde::{Deserialize, Serialize};

/// Fixed circular sample window per metric (~2 KB per ring, bounded constant memory).
const LATENCY_WINDOW_CAP: usize = 512;

/// Statistical summary of an engine-internal processing latency metric (milliseconds).
///
/// NOTE: Represents internal relay engine processing time ONLY — NOT end-to-end network RTT
/// and NOT glass-to-glass video latency. When `samples == 0`, percentiles are `None` (`N/A`).
#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct LatencyMetricSnapshot {
    /// Total samples recorded since engine startup.
    pub samples_total: u64,
    /// Number of recent samples in the bounded percentile window.
    pub window_samples: usize,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub p50_ms: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub p95_ms: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub p99_ms: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub max_ms: Option<f64>,
}

/// Complete engine-internal latency snapshot (queue wait, SRT send call, ingest-to-egress submit).
#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct EngineLatencySnapshot {
    /// Time spent waiting in the bounded application-layer ring queue (dequeue - enqueue).
    pub queue_wait: LatencyMetricSnapshot,
    /// Duration of `srt_sendmsg2()` call on egress socket.
    pub srt_send: LatencyMetricSnapshot,
    /// Total internal relay time from `srt_recvmsg2()` completion to successful `srt_sendmsg2()` return.
    pub ingest_to_egress: LatencyMetricSnapshot,
    /// Lifetime peak queue occupancy observed in packets.
    pub queue_peak: usize,
}

struct BoundedRing {
    buf: [u32; LATENCY_WINDOW_CAP],
    head: usize,
    len: usize,
    samples_total: u64,
    all_time_max_us: u32,
}

impl BoundedRing {
    fn new() -> Self {
        Self {
            buf: [0; LATENCY_WINDOW_CAP],
            head: 0,
            len: 0,
            samples_total: 0,
            all_time_max_us: 0,
        }
    }

    #[inline]
    fn record_ns(&mut self, dur_ns: i64) {
        let us = (dur_ns.max(0) / 1_000).min(u32::MAX as i64) as u32;
        self.buf[self.head] = us;
        self.head = (self.head + 1) % LATENCY_WINDOW_CAP;
        if self.len < LATENCY_WINDOW_CAP {
            self.len += 1;
        }
        self.samples_total += 1;
        if us > self.all_time_max_us {
            self.all_time_max_us = us;
        }
    }

    fn snapshot(&self) -> LatencyMetricSnapshot {
        if self.len == 0 {
            return LatencyMetricSnapshot {
                samples_total: self.samples_total,
                window_samples: 0,
                p50_ms: None,
                p95_ms: None,
                p99_ms: None,
                max_ms: None,
            };
        }
        let mut scratch = [0u32; LATENCY_WINDOW_CAP];
        let slice = &mut scratch[..self.len];
        slice.copy_from_slice(&self.buf[..self.len]);
        slice.sort_unstable();

        let p50 = percentile(slice, 50.0);
        let p95 = percentile(slice, 95.0);
        let p99 = percentile(slice, 99.0);
        let max_us = self.all_time_max_us.max(slice[self.len - 1]);

        LatencyMetricSnapshot {
            samples_total: self.samples_total,
            window_samples: self.len,
            p50_ms: Some(us_to_ms(p50)),
            p95_ms: Some(us_to_ms(p95)),
            p99_ms: Some(us_to_ms(p99)),
            max_ms: Some(us_to_ms(max_us)),
        }
    }
}

#[inline]
fn percentile(sorted: &[u32], pct: f64) -> u32 {
    if sorted.is_empty() {
        return 0;
    }
    let idx = ((pct / 100.0) * (sorted.len() - 1) as f64).ceil() as usize;
    sorted[idx.min(sorted.len() - 1)]
}

#[inline]
fn us_to_ms(us: u32) -> f64 {
    ((us as f64) / 1000.0 * 1000.0).round() / 1000.0
}

struct LatencyState {
    queue_wait: BoundedRing,
    srt_send: BoundedRing,
    ingest_to_egress: BoundedRing,
}

/// Bounded constant-memory latency tracker for internal engine stages.
pub struct LatencyTracker {
    inner: Mutex<LatencyState>,
}

impl Default for LatencyTracker {
    fn default() -> Self {
        Self::new()
    }
}

impl LatencyTracker {
    pub fn new() -> Self {
        Self {
            inner: Mutex::new(LatencyState {
                queue_wait: BoundedRing::new(),
                srt_send: BoundedRing::new(),
                ingest_to_egress: BoundedRing::new(),
            }),
        }
    }

    pub fn record_tx_ok(&self, queue_wait_ns: i64, srt_send_ns: i64, total_ns: i64) {
        let mut g = self.inner.lock().unwrap();
        g.queue_wait.record_ns(queue_wait_ns);
        g.srt_send.record_ns(srt_send_ns);
        g.ingest_to_egress.record_ns(total_ns);
    }

    pub fn record_tx_attempt_only(&self, queue_wait_ns: i64, srt_send_ns: i64) {
        let mut g = self.inner.lock().unwrap();
        g.queue_wait.record_ns(queue_wait_ns);
        g.srt_send.record_ns(srt_send_ns);
    }

    pub fn snapshot(&self, queue_peak: usize) -> EngineLatencySnapshot {
        let g = self.inner.lock().unwrap();
        EngineLatencySnapshot {
            queue_wait: g.queue_wait.snapshot(),
            srt_send: g.srt_send.snapshot(),
            ingest_to_egress: g.ingest_to_egress.snapshot(),
            queue_peak,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn empty_latency_reports_none_for_na_display() {
        let t = LatencyTracker::new();
        let snap = t.snapshot(0);
        assert_eq!(snap.queue_wait.samples_total, 0);
        assert!(snap.queue_wait.p50_ms.is_none());
        assert!(snap.srt_send.p99_ms.is_none());
        assert!(snap.ingest_to_egress.max_ms.is_none());
    }

    #[test]
    fn bounded_percentiles_and_peak_are_accurate() {
        let t = LatencyTracker::new();
        for i in 1..=100i64 {
            t.record_tx_ok(i * 10_000, i * 20_000, i * 35_000);
        }
        let snap = t.snapshot(42);
        assert_eq!(snap.queue_peak, 42);
        assert_eq!(snap.queue_wait.samples_total, 100);
        assert_eq!(snap.queue_wait.window_samples, 100);
        assert!((snap.queue_wait.p50_ms.unwrap() - 0.51).abs() < 0.02);
        assert!((snap.queue_wait.p95_ms.unwrap() - 0.96).abs() < 0.02);
        assert!((snap.queue_wait.p99_ms.unwrap() - 1.0).abs() < 0.02);
        assert!((snap.ingest_to_egress.max_ms.unwrap() - 3.5).abs() < 0.01);
    }
}
