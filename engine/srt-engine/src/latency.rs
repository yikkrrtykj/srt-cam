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
    min_bin: u16,
    max_bin: u16,
}

impl TimeBucket {
    fn new(epoch: u64) -> Self {
        Self {
            epoch,
            bins: [0; HISTOGRAM_BINS],
            samples: 0,
            max_us: 0,
            min_bin: HISTOGRAM_BINS as u16,
            max_bin: 0,
        }
    }

    #[inline]
    fn reset(&mut self, epoch: u64) {
        if self.samples > 0 {
            self.bins[self.min_bin as usize..=self.max_bin as usize].fill(0);
        }
        self.epoch = epoch;
        self.samples = 0;
        self.max_us = 0;
        self.min_bin = HISTOGRAM_BINS as u16;
        self.max_bin = 0;
    }
}

struct MergedHistogramWindow {
    bins: [u64; HISTOGRAM_BINS],
    lo_bin: usize,
    hi_bin: usize,
    samples: usize,
    max_us: u32,
    samples_total: u64,
    all_time_max_us: u32,
    last_sample_ms: Option<u64>,
    earliest_epoch: u64,
}

impl MergedHistogramWindow {
    fn empty() -> Self {
        Self {
            bins: [0; HISTOGRAM_BINS],
            lo_bin: HISTOGRAM_BINS,
            hi_bin: 0,
            samples: 0,
            max_us: 0,
            samples_total: 0,
            all_time_max_us: 0,
            last_sample_ms: None,
            earliest_epoch: 0,
        }
    }

    fn into_snapshot(self, now_ms: u64) -> LatencyMetricSnapshot {
        let max_ms = (self.samples_total > 0).then(|| us_to_ms(self.all_time_max_us));
        let (p50_ms, p95_ms, p99_ms) = if self.samples > 0 {
            percentiles_50_95_99(
                &self.bins,
                self.lo_bin,
                self.hi_bin,
                self.samples,
                self.max_us,
            )
        } else {
            (None, None, None)
        };
        LatencyMetricSnapshot {
            samples_total: self.samples_total,
            window_samples: self.samples,
            window_ms: now_ms.saturating_sub(self.earliest_epoch * 1_000),
            last_sample_age_ms: self.last_sample_ms.map(|ms| now_ms.saturating_sub(ms)),
            p50_ms,
            p95_ms,
            p99_ms,
            interval_max_ms: (self.samples > 0).then(|| us_to_ms(self.max_us)),
            lifetime_max_ms: max_ms,
            max_ms,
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
            bucket.reset(epoch);
        }
        let bin = histogram_bin(us);
        bucket.bins[bin] += 1;
        bucket.samples += 1;
        bucket.max_us = bucket.max_us.max(us);
        let bin_u16 = bin as u16;
        if bin_u16 < bucket.min_bin {
            bucket.min_bin = bin_u16;
        }
        if bin_u16 > bucket.max_bin {
            bucket.max_bin = bin_u16;
        }
        self.samples_total += 1;
        self.all_time_max_us = self.all_time_max_us.max(us);
        self.last_sample_ms = Some(now_ms);
    }

    fn copy_window_into(&self, now_ms: u64, out: &mut MergedHistogramWindow) {
        let earliest_epoch = (now_ms / 1_000).saturating_sub((WINDOW_SECONDS - 1) as u64);
        out.earliest_epoch = earliest_epoch;
        out.samples_total = self.samples_total;
        out.all_time_max_us = self.all_time_max_us;
        out.last_sample_ms = self.last_sample_ms;
        if self.samples_total == 0 {
            return;
        }
        for bucket in self
            .buckets
            .iter()
            .filter(|b| b.epoch >= earliest_epoch && b.samples != 0)
        {
            out.samples += bucket.samples;
            out.max_us = out.max_us.max(bucket.max_us);
            let lo = bucket.min_bin as usize;
            let hi = bucket.max_bin as usize;
            if lo < out.lo_bin {
                out.lo_bin = lo;
            }
            if hi > out.hi_bin {
                out.hi_bin = hi;
            }
            for idx in lo..=hi {
                out.bins[idx] += u64::from(bucket.bins[idx]);
            }
        }
    }

    #[cfg(test)]
    fn snapshot(&self, now_ms: u64) -> LatencyMetricSnapshot {
        let mut win = MergedHistogramWindow::empty();
        self.copy_window_into(now_ms, &mut win);
        win.into_snapshot(now_ms)
    }
}

#[inline]
fn histogram_bin(us: u32) -> usize {
    if us == 0 {
        return 0;
    }
    let exponent = us.ilog2() as usize;
    let base = 1u64 << exponent;
    // SUB_BUCKETS is 16 (1 << 4) and base is an exact power of two (1 << exponent).
    let subdivision = ((u64::from(us) - base) << 4) >> exponent;
    1 + exponent * SUB_BUCKETS + subdivision as usize
}

#[inline]
fn bin_midpoint_ms(idx: usize, max_us: u32) -> f64 {
    if idx == 0 {
        return 0.0;
    }
    let exponent = (idx - 1) / SUB_BUCKETS;
    let subdivision = (idx - 1) % SUB_BUCKETS;
    let base = 1u64 << exponent;
    let midpoint = base + (base * (2 * subdivision + 1) as u64) / (2 * SUB_BUCKETS) as u64;
    us_to_ms(midpoint.min(u64::from(max_us)) as u32)
}

fn percentiles_50_95_99(
    bins: &[u64; HISTOGRAM_BINS],
    lo_bin: usize,
    hi_bin: usize,
    samples: usize,
    max_us: u32,
) -> (Option<f64>, Option<f64>, Option<f64>) {
    if samples == 0 || lo_bin > hi_bin {
        return (None, None, None);
    }
    let s = samples as u64;
    let r50 = (s * 50).div_ceil(100);
    let r95 = (s * 95).div_ceil(100);
    let r99 = (s * 99).div_ceil(100);
    let mut p50 = None;
    let mut p95 = None;
    let mut p99 = None;
    let mut cum = 0u64;
    for (idx, &count) in bins[..=hi_bin].iter().enumerate().skip(lo_bin) {
        if count == 0 {
            continue;
        }
        cum += count;
        if p50.is_none() && cum >= r50 {
            p50 = Some(bin_midpoint_ms(idx, max_us));
        }
        if p95.is_none() && cum >= r95 {
            p95 = Some(bin_midpoint_ms(idx, max_us));
        }
        if cum >= r99 {
            p99 = Some(bin_midpoint_ms(idx, max_us));
            break;
        }
    }
    (p50, p95, p99)
}

fn us_to_ms(us: u32) -> f64 {
    f64::from(us) / 1000.0
}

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

    pub fn record_batch(&self, samples: &[(i64, i64, i64, Option<i64>)]) {
        if samples.is_empty() {
            return;
        }
        let mut g = self.inner.lock().unwrap();
        for &(now_ns, queue_wait_ns, srt_send_ns, total_ns_opt) in samples {
            let now_ms = self.elapsed_ms(now_ns);
            g.queue_wait.record_ns(now_ms, queue_wait_ns);
            g.srt_send.record_ns(now_ms, srt_send_ns);
            if let Some(total_ns) = total_ns_opt {
                g.ingest_to_egress.record_ns(now_ms, total_ns);
            }
        }
    }

    #[cfg(test)]
    pub fn record_tx_ok(&self, queue_wait_ns: i64, srt_send_ns: i64, total_ns: i64) {
        self.record_tx_ok_at(monotonic_now_ns(), queue_wait_ns, srt_send_ns, total_ns);
    }

    pub fn snapshot(&self, queue_peak: usize) -> EngineLatencySnapshot {
        // Initialize merge buffers off-lock, merge only populated bin slices under the mutex,
        // then compute percentiles off the media path.
        let now_ms = self.elapsed_ms(monotonic_now_ns());
        let mut qw = MergedHistogramWindow::empty();
        let mut send = MergedHistogramWindow::empty();
        let mut total = MergedHistogramWindow::empty();
        {
            let g = self.inner.lock().unwrap();
            g.queue_wait.copy_window_into(now_ms, &mut qw);
            g.srt_send.copy_window_into(now_ms, &mut send);
            g.ingest_to_egress.copy_window_into(now_ms, &mut total);
        }
        EngineLatencySnapshot {
            queue_wait: qw.into_snapshot(now_ms),
            srt_send: send.into_snapshot(now_ms),
            ingest_to_egress: total.into_snapshot(now_ms),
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
    fn histogram_bin_bitshift_matches_division_formula() {
        let cases = [
            0u32, 1, 2, 3, 4, 15, 16, 17, 31, 32, 63, 64, 1000, 1023, 1024, 65535, 1_000_000,
            (1u32 << 31) - 1,
            1u32 << 31,
            u32::MAX,
        ];
        for us in cases {
            let expected = if us == 0 {
                0
            } else {
                let exp = us.ilog2() as usize;
                let base = 1u64 << exp;
                1 + exp * SUB_BUCKETS + ((u64::from(us) - base) * SUB_BUCKETS as u64 / base) as usize
            };
            assert_eq!(histogram_bin(us), expected, "mismatch for us={us}");
        }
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

    #[test]
    fn record_batch_matches_single_samples() {
        let t = LatencyTracker::new();
        let now = monotonic_now_ns();
        let batch = [
            (now, 100_000, 200_000, Some(300_000)),
            (now, 200_000, 300_000, None),
        ];
        t.record_batch(&batch);
        let snap = t.snapshot(2);
        assert_eq!(snap.queue_wait.samples_total, 2);
        assert_eq!(snap.srt_send.samples_total, 2);
        assert_eq!(snap.ingest_to_egress.samples_total, 1);
    }
}
