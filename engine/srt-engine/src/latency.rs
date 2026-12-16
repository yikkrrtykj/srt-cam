use std::sync::Mutex;

use serde::{Deserialize, Serialize};

use crate::telemetry::monotonic_now_ns;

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
    #[serde(default)]
    pub window_ms: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_sample_age_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub interval_max_ms: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub lifetime_max_ms: Option<f64>,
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

// One-second epochs bound the retained time window to 9–10 seconds at steady state.
const WINDOW_SECONDS: usize = 10;
const SUB_BUCKETS: usize = 16;
const HISTOGRAM_BINS: usize = 1 + 32 * SUB_BUCKETS;

#[derive(Clone)]
struct TimeBucket {
    epoch: u64,
    bins: [u32; HISTOGRAM_BINS],
    samples: usize,
    max_us: u32,
}

impl TimeBucket {
    fn new(epoch: u64) -> Self {
        Self {
            epoch,
            bins: [0; HISTOGRAM_BINS],
            samples: 0,
            max_us: 0,
        }
    }
}

#[derive(Clone)]
struct TimeHistogram {
    buckets: [TimeBucket; WINDOW_SECONDS],
    samples_total: u64,
    all_time_max_us: u32,
    last_sample_ms: Option<u64>,
}

impl TimeHistogram {
    fn new() -> Self {
        Self {
            buckets: std::array::from_fn(|_| TimeBucket::new(0)),
            samples_total: 0,
            all_time_max_us: 0,
            last_sample_ms: None,
        }
    }

    fn record_ns(&mut self, now_ms: u64, dur_ns: i64) {
        let us = (dur_ns.max(0) / 1_000).min(i64::from(u32::MAX)) as u32;
        let epoch = now_ms / 1_000;
        let bucket = &mut self.buckets[(epoch % WINDOW_SECONDS as u64) as usize];
        if bucket.epoch != epoch {
            *bucket = TimeBucket::new(epoch);
        }
        bucket.bins[histogram_bin(us)] += 1;
        bucket.samples += 1;
        bucket.max_us = bucket.max_us.max(us);
        self.samples_total += 1;
        self.all_time_max_us = self.all_time_max_us.max(us);
        self.last_sample_ms = Some(now_ms);
    }

    fn snapshot(&self, now_ms: u64) -> LatencyMetricSnapshot {
        let earliest_epoch = (now_ms / 1_000).saturating_sub((WINDOW_SECONDS - 1) as u64);
        let mut bins = [0u64; HISTOGRAM_BINS];
        let mut samples = 0;
        let mut max_us = 0;
        for bucket in self.buckets.iter().filter(|b| b.epoch >= earliest_epoch && b.samples != 0) {
            samples += bucket.samples;
            max_us = max_us.max(bucket.max_us);
            for (total, count) in bins.iter_mut().zip(bucket.bins.iter()) {
                *total += u64::from(*count);
            }
        }
        let max_ms = (self.samples_total > 0).then(|| us_to_ms(self.all_time_max_us));
        LatencyMetricSnapshot {
            samples_total: self.samples_total,
            window_samples: samples,
            window_ms: now_ms.saturating_sub(earliest_epoch * 1_000),
            last_sample_age_ms: self.last_sample_ms.map(|ms| now_ms.saturating_sub(ms)),
            p50_ms: percentile(&bins, samples, 50, max_us),
            p95_ms: percentile(&bins, samples, 95, max_us),
            p99_ms: percentile(&bins, samples, 99, max_us),
            interval_max_ms: (samples > 0).then(|| us_to_ms(max_us)),
            lifetime_max_ms: max_ms,
            max_ms,
        }
    }
}

fn histogram_bin(us: u32) -> usize {
    if us == 0 {
        return 0;
    }
    let exponent = us.ilog2() as usize;
    let base = 1u64 << exponent;
    let subdivision = (u64::from(us) - base) * SUB_BUCKETS as u64 / base;
    1 + exponent * SUB_BUCKETS + subdivision as usize
}

fn percentile(bins: &[u64], samples: usize, pct: u64, max_us: u32) -> Option<f64> {
    if samples == 0 {
        return None;
    }
    let mut rank = (samples as u64 * pct).div_ceil(100);
    for (idx, &count) in bins.iter().enumerate() {
        if count >= rank {
            if idx == 0 {
                return Some(0.0);
            }
            let exponent = (idx - 1) / SUB_BUCKETS;
            let subdivision = (idx - 1) % SUB_BUCKETS;
            let base = 1u64 << exponent;
            let midpoint = base + (base * (2 * subdivision + 1) as u64) / (2 * SUB_BUCKETS) as u64;
            return Some(us_to_ms(midpoint.min(u64::from(max_us)) as u32));
        }
        rank -= count;
    }
    None
}

fn us_to_ms(us: u32) -> f64 {
    f64::from(us) / 1000.0
}

#[derive(Clone)]
struct LatencyState {
    queue_wait: TimeHistogram,
    srt_send: TimeHistogram,
    ingest_to_egress: TimeHistogram,
}

/// Bounded constant-memory latency tracker for internal engine stages.
pub struct LatencyTracker {
    started_ns: i64,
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
            started_ns: monotonic_now_ns(),
            inner: Mutex::new(LatencyState {
                queue_wait: TimeHistogram::new(),
                srt_send: TimeHistogram::new(),
                ingest_to_egress: TimeHistogram::new(),
            }),
        }
    }

    #[inline]
    fn elapsed_ms(&self, now_ns: i64) -> u64 {
        now_ns.saturating_sub(self.started_ns).max(0) as u64 / 1_000_000
    }

    pub fn record_tx_ok_at(&self, now_ns: i64, queue_wait_ns: i64, srt_send_ns: i64, total_ns: i64) {
        let now_ms = self.elapsed_ms(now_ns);
        let mut g = self.inner.lock().unwrap();
        g.queue_wait.record_ns(now_ms, queue_wait_ns);
        g.srt_send.record_ns(now_ms, srt_send_ns);
        g.ingest_to_egress.record_ns(now_ms, total_ns);
    }

    pub fn record_tx_attempt_at(&self, now_ns: i64, queue_wait_ns: i64, srt_send_ns: i64) {
        let now_ms = self.elapsed_ms(now_ns);
        let mut g = self.inner.lock().unwrap();
        g.queue_wait.record_ns(now_ms, queue_wait_ns);
        g.srt_send.record_ns(now_ms, srt_send_ns);
    }

    pub fn record_tx_ok(&self, queue_wait_ns: i64, srt_send_ns: i64, total_ns: i64) {
        self.record_tx_ok_at(monotonic_now_ns(), queue_wait_ns, srt_send_ns, total_ns);
    }

    pub fn record_tx_attempt_only(&self, queue_wait_ns: i64, srt_send_ns: i64) {
        self.record_tx_attempt_at(monotonic_now_ns(), queue_wait_ns, srt_send_ns);
    }

    pub fn snapshot(&self, queue_peak: usize) -> EngineLatencySnapshot {
        // Copy bounded data under the producer lock, then aggregate it off the media path.
        let now_ms = self.elapsed_ms(monotonic_now_ns());
        let g = {
            let g = self.inner.lock().unwrap();
            g.clone()
        };
        EngineLatencySnapshot {
            queue_wait: g.queue_wait.snapshot(now_ms),
            srt_send: g.srt_send.snapshot(now_ms),
            ingest_to_egress: g.ingest_to_egress.snapshot(now_ms),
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
    fn high_rate_preserves_spike_until_time_window_expires() {
        let mut h = TimeHistogram::new();
        h.record_ns(101, 35_000_000);
        for _ in 0..10_000 {
            h.record_ns(4_500, 25_000);
        }
        let active = h.snapshot(5_000);
        assert_eq!(active.window_samples, 10_001);
        assert_eq!(active.interval_max_ms, Some(35.0));
        assert_eq!(active.last_sample_age_ms, Some(500));

        let expired = h.snapshot(15_000);
        assert_eq!(expired.window_samples, 0);
        assert_eq!(expired.p99_ms, None);
        assert_eq!(expired.interval_max_ms, None);
        assert_eq!(expired.lifetime_max_ms, Some(35.0));
        assert_eq!(expired.last_sample_age_ms, Some(10_500));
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
        assert!((snap.queue_wait.p99_ms.unwrap() - 0.99).abs() < 0.02);
        assert!((snap.ingest_to_egress.max_ms.unwrap() - 3.5).abs() < 0.01);
    }
}
