use std::collections::VecDeque;
use std::sync::{Condvar, Mutex};
use std::time::Duration;

use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Copy, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct QueueDropClasses {
    pub waiting_pkts: u64,
    pub waiting_bytes: u64,
    pub connected_pkts: u64,
    pub connected_bytes: u64,
    pub unknown_pkts: u64,
    pub unknown_bytes: u64,
}

pub(crate) enum ReceiverState {
    Waiting,
    Connected,
    Unknown,
}

/// Consistent point-in-time snapshot of application-layer media message accounting.
///
/// Unit: application-layer SRT media messages (distinct from SRT protocol packets and 188-byte TS packets).
/// Semantics: `tx_ok_pkts/bytes` means accepted by local `libsrt` (`srt_sendmsg2`), NOT remote decoder receipt.
///
/// Strict conservation invariant guaranteed under a single mutex for every snapshot:
///   `rx_ok_pkts  == tx_ok_pkts  + tx_failed_pkts  + queue_drop_pkts  + reconnect_flush_pkts  + shutdown_drop_pkts  + queue_pending_pkts  + inflight_pkts`
///   `rx_ok_bytes == tx_ok_bytes + tx_failed_bytes + queue_drop_bytes + reconnect_flush_bytes + shutdown_drop_bytes + queue_pending_bytes + inflight_bytes`
#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct AppAccountingSnapshot {
    pub rx_ok_pkts: u64,
    pub rx_ok_bytes: u64,
    pub tx_ok_pkts: u64,
    pub tx_ok_bytes: u64,
    pub tx_failed_pkts: u64,
    pub tx_failed_bytes: u64,
    pub queue_drop_pkts: u64,
    pub queue_drop_bytes: u64,
    #[serde(default)]
    pub queue_drop_classes: QueueDropClasses,
    pub reconnect_flush_pkts: u64,
    pub reconnect_flush_bytes: u64,
    pub shutdown_drop_pkts: u64,
    pub shutdown_drop_bytes: u64,
    pub queue_pending_pkts: u64,
    pub queue_pending_bytes: u64,
    pub inflight_pkts: u64,
    pub inflight_bytes: u64,
    pub rx_errors_total: u64,
    pub connect_errors_total: u64,
    pub queue_depth: usize,
    pub queue_cap: usize,
    pub queue_peak: usize,
    pub conservation_ok: bool,
    pub pkt_imbalance: i64,
    pub byte_imbalance: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub last_error: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub last_rx_error: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub last_connect_error: String,
}

pub const PACKET_BUF_CAPACITY: usize = 2048;

struct QueuedItem {
    buf: Vec<u8>,
    len: usize,
    rx_ns: i64,
    enqueued_ns: i64,
}

struct QueueState {
    buf: VecDeque<QueuedItem>,
    free_pool: Vec<Vec<u8>>,
    closed: bool,
    waiters: usize,
    receiver_state: ReceiverState,
    queue_drop_classes: QueueDropClasses,

    rx_ok_pkts: u64,
    rx_ok_bytes: u64,
    tx_ok_pkts: u64,
    tx_ok_bytes: u64,
    tx_failed_pkts: u64,
    tx_failed_bytes: u64,
    queue_drop_pkts: u64,
    queue_drop_bytes: u64,
    reconnect_flush_pkts: u64,
    reconnect_flush_bytes: u64,
    shutdown_drop_pkts: u64,
    shutdown_drop_bytes: u64,
    queue_pending_pkts: u64,
    queue_pending_bytes: u64,
    inflight_pkts: u64,
    inflight_bytes: u64,
    queue_peak: usize,

    rx_errors_total: u64,
    connect_errors_total: u64,
    last_send_error: String,
    last_rx_error: String,
    last_connect_error: String,
}

#[inline]
fn is_recyclable_buf(buf: &Vec<u8>) -> bool {
    buf.len() == PACKET_BUF_CAPACITY && buf.capacity() <= PACKET_BUF_CAPACITY * 2
}

#[inline]
fn recycle_buf(pool: &mut Vec<Vec<u8>>, max_pool: usize, buf: Vec<u8>) {
    if is_recyclable_buf(&buf) && pool.len() < max_pool {
        pool.push(buf);
    }
}

impl QueueState {
    fn drain_pending(&mut self, max_pool: usize) -> (u64, u64) {
        let pkts = self.queue_pending_pkts;
        let bytes = self.queue_pending_bytes;
        if pkts > 0 {
            while let Some(item) = self.buf.pop_front() {
                recycle_buf(&mut self.free_pool, max_pool, item.buf);
            }
            self.queue_pending_pkts = 0;
            self.queue_pending_bytes = 0;
        }
        (pkts, bytes)
    }
}

/// Bounded single-producer single-consumer ring queue with single-mutex strict conservation accounting.
///
/// Decouples SRT ingest from SRT egress so slow/disconnected egress NEVER stalls ingest,
/// while atomically accounting for every received message across queue, inflight, send, flush, and drop states.
pub struct RingQueue {
    cap: usize,
    inner: Mutex<QueueState>,
    not_empty: Condvar,
}

/// RAII handle for a message currently popped from the ring queue and in-flight inside egress send.
/// Dropping without explicitly settling accounts it to `shutdown_drop` so conservation never breaks.
pub struct InflightPacket<'a> {
    queue: &'a RingQueue,
    buf: Vec<u8>,
    len: usize,
    rx_ns: i64,
    enqueued_ns: i64,
    settled: bool,
}

impl InflightPacket<'_> {
    #[inline]
    pub fn payload(&self) -> &[u8] {
        &self.buf[..self.len]
    }

    #[inline]
    pub fn rx_ns(&self) -> i64 {
        self.rx_ns
    }

    #[inline]
    pub fn enqueued_ns(&self) -> i64 {
        self.enqueued_ns
    }

    #[inline]
    fn settle(&mut self, account: impl FnOnce(&mut QueueState, u64)) {
        self.settled = true;
        let len = self.len as u64;
        let buf = std::mem::take(&mut self.buf);
        let mut g = self.queue.inner.lock().unwrap();
        g.inflight_pkts -= 1;
        g.inflight_bytes -= len;
        account(&mut g, len);
        recycle_buf(&mut g.free_pool, self.queue.cap + 4, buf);
    }

    pub fn complete_tx_ok(mut self) {
        self.settle(|g, len| {
            g.tx_ok_pkts += 1;
            g.tx_ok_bytes += len;
        });
    }

    pub fn complete_tx_failed(mut self, err_msg: String) {
        self.settle(|g, len| {
            g.tx_failed_pkts += 1;
            g.tx_failed_bytes += len;
            g.last_send_error = err_msg;
        });
    }
}

impl Drop for InflightPacket<'_> {
    fn drop(&mut self) {
        if !self.settled {
            self.settle(|g, len| {
                g.shutdown_drop_pkts += 1;
                g.shutdown_drop_bytes += len;
            });
        }
    }
}

impl RingQueue {
    pub fn new(cap: usize) -> Self {
        let cap = cap.max(1);
        Self {
            cap,
            inner: Mutex::new(QueueState {
                buf: VecDeque::with_capacity(cap),
                free_pool: Vec::with_capacity(cap + 4),
                closed: false,
                waiters: 0,
                receiver_state: ReceiverState::Waiting,
                queue_drop_classes: QueueDropClasses::default(),
                rx_ok_pkts: 0,
                rx_ok_bytes: 0,
                tx_ok_pkts: 0,
                tx_ok_bytes: 0,
                tx_failed_pkts: 0,
                tx_failed_bytes: 0,
                queue_drop_pkts: 0,
                queue_drop_bytes: 0,
                reconnect_flush_pkts: 0,
                reconnect_flush_bytes: 0,
                shutdown_drop_pkts: 0,
                shutdown_drop_bytes: 0,
                queue_pending_pkts: 0,
                queue_pending_bytes: 0,
                inflight_pkts: 0,
                inflight_bytes: 0,
                queue_peak: 0,
                rx_errors_total: 0,
                connect_errors_total: 0,
                last_send_error: String::new(),
                last_rx_error: String::new(),
                last_connect_error: String::new(),
            }),
            not_empty: Condvar::new(),
        }
    }

    pub fn take_buf(&self) -> Vec<u8> {
        let pooled = self.inner.lock().unwrap().free_pool.pop();
        pooled.unwrap_or_else(|| vec![0u8; PACKET_BUF_CAPACITY])
    }

    /// Record a successfully received media message and swap in a fresh buffer from the pool.
    /// Zero steady-state heap allocations once buffers circulate between ingest and egress.
    pub fn enqueue_rx_buf(
        &self,
        buf: Vec<u8>,
        len: usize,
        rx_ns: i64,
        enqueued_ns: i64,
    ) -> (bool, Vec<u8>) {
        let len_u64 = len as u64;
        let (evicted, should_notify, pooled) = {
            let mut reused_evicted: Option<Vec<u8>> = None;
            let mut g = self.inner.lock().unwrap();
            g.rx_ok_pkts += 1;
            g.rx_ok_bytes += len_u64;
            if g.closed {
                g.shutdown_drop_pkts += 1;
                g.shutdown_drop_bytes += len_u64;
                return (false, buf);
            }
            let mut evicted = false;
            if g.buf.len() >= self.cap {
                if let Some(old) = g.buf.pop_front() {
                    let old_len = old.len as u64;
                    g.queue_pending_pkts -= 1;
                    g.queue_pending_bytes -= old_len;
                    g.queue_drop_pkts += 1;
                    g.queue_drop_bytes += old_len;
                    match g.receiver_state {
                        ReceiverState::Waiting => {
                            g.queue_drop_classes.waiting_pkts += 1;
                            g.queue_drop_classes.waiting_bytes += old_len;
                        }
                        ReceiverState::Connected => {
                            g.queue_drop_classes.connected_pkts += 1;
                            g.queue_drop_classes.connected_bytes += old_len;
                        }
                        ReceiverState::Unknown => {
                            g.queue_drop_classes.unknown_pkts += 1;
                            g.queue_drop_classes.unknown_bytes += old_len;
                        }
                    }
                    if is_recyclable_buf(&old.buf) {
                        reused_evicted = Some(old.buf);
                    }
                    evicted = true;
                }
            }
            g.buf.push_back(QueuedItem {
                buf,
                len,
                rx_ns,
                enqueued_ns,
            });
            g.queue_pending_pkts += 1;
            g.queue_pending_bytes += len_u64;
            if g.buf.len() > g.queue_peak {
                g.queue_peak = g.buf.len();
            }
            let should_notify = g.waiters > 0;
            let pooled = reused_evicted.or_else(|| g.free_pool.pop());
            (evicted, should_notify, pooled)
        };
        if should_notify {
            self.not_empty.notify_one();
        }
        let next_buf = pooled.unwrap_or_else(|| vec![0u8; PACKET_BUF_CAPACITY]);
        (evicted, next_buf)
    }

    /// Record a successfully received media message and enqueue it without blocking.
    /// Returns true if an older queued packet was evicted due to capacity overflow.
    #[cfg(test)]
    pub fn enqueue_rx(&self, payload: std::sync::Arc<[u8]>, rx_ns: i64, enqueued_ns: i64) -> bool {
        let len = payload.len();
        let (evicted, _) = self.enqueue_rx_buf(payload.to_vec(), len, rx_ns, enqueued_ns);
        evicted
    }

    /// Record the relay's observed session state under the same mutex as eviction.
    pub(crate) fn set_receiver_state(&self, state: ReceiverState) {
        self.inner.lock().unwrap().receiver_state = state;
    }

    /// Pop the oldest queued packet into inflight state, waiting up to `timeout`.
    pub fn pop_for_send(&self, timeout: Duration) -> Option<InflightPacket<'_>> {
        let mut g = self.inner.lock().unwrap();
        if g.buf.is_empty() && !g.closed {
            g.waiters += 1;
            let (guard, _) = self.not_empty.wait_timeout(g, timeout).unwrap();
            g = guard;
            g.waiters = g.waiters.saturating_sub(1);
        }
        let item = g.buf.pop_front()?;
        let len_u64 = item.len as u64;
        g.queue_pending_pkts -= 1;
        g.queue_pending_bytes -= len_u64;
        g.inflight_pkts += 1;
        g.inflight_bytes += len_u64;
        Some(InflightPacket {
            queue: self,
            buf: item.buf,
            len: item.len,
            rx_ns: item.rx_ns,
            enqueued_ns: item.enqueued_ns,
            settled: false,
        })
    }

    /// Atomically settle a successfully sent packet, recycle its buffer, and pop the next
    /// queued packet (waiting up to `timeout` if empty) under a single mutex acquisition.
    pub fn settle_ok_and_pop_next<'a>(
        &'a self,
        mut inflight: InflightPacket<'a>,
        timeout: Duration,
    ) -> Option<InflightPacket<'a>> {
        inflight.settled = true;
        let done_len = inflight.len as u64;
        let done_buf = std::mem::take(&mut inflight.buf);
        let mut g = self.inner.lock().unwrap();
        g.inflight_pkts -= 1;
        g.inflight_bytes -= done_len;
        g.tx_ok_pkts += 1;
        g.tx_ok_bytes += done_len;
        recycle_buf(&mut g.free_pool, self.cap + 4, done_buf);
        drop(inflight);

        if g.buf.is_empty() && !g.closed {
            g.waiters += 1;
            let (guard, _) = self.not_empty.wait_timeout(g, timeout).unwrap();
            g = guard;
            g.waiters = g.waiters.saturating_sub(1);
        }
        let item = g.buf.pop_front()?;
        let len_u64 = item.len as u64;
        g.queue_pending_pkts -= 1;
        g.queue_pending_bytes -= len_u64;
        g.inflight_pkts += 1;
        g.inflight_bytes += len_u64;
        Some(InflightPacket {
            queue: self,
            buf: item.buf,
            len: item.len,
            rx_ns: item.rx_ns,
            enqueued_ns: item.enqueued_ns,
            settled: false,
        })
    }

    /// Flush stale buffered packets when a fresh egress session connects so the decoder starts
    /// cleanly at the live edge, recording exact flushed packet and byte counts separately from queue overflow.
    pub fn flush_for_reconnect(&self) -> (u64, u64) {
        let mut g = self.inner.lock().unwrap();
        let (pkts, bytes) = g.drain_pending(self.cap + 4);
        if pkts > 0 {
            g.reconnect_flush_pkts += pkts;
            g.reconnect_flush_bytes += bytes;
        }
        (pkts, bytes)
    }

    /// Close queue on engine shutdown, moving remaining buffered packets into `shutdown_drop`.
    pub fn close(&self) {
        {
            let mut g = self.inner.lock().unwrap();
            g.closed = true;
            let (pkts, bytes) = g.drain_pending(self.cap + 4);
            if pkts > 0 {
                g.shutdown_drop_pkts += pkts;
                g.shutdown_drop_bytes += bytes;
            }
        }
        self.not_empty.notify_all();
    }

    pub fn record_rx_error(&self, err_msg: String) {
        let mut g = self.inner.lock().unwrap();
        g.rx_errors_total += 1;
        g.last_rx_error = err_msg;
    }

    pub fn record_connect_error(&self, err_msg: String) {
        let mut g = self.inner.lock().unwrap();
        g.connect_errors_total += 1;
        g.last_connect_error = err_msg;
    }

    pub fn clear_egress_errors(&self) {
        let mut g = self.inner.lock().unwrap();
        g.last_send_error.clear();
        g.last_connect_error.clear();
    }

    #[inline]
    pub fn rx_totals(&self) -> (u64, u64) {
        let g = self.inner.lock().unwrap();
        (g.rx_ok_pkts, g.rx_ok_bytes)
    }

    #[inline]
    pub fn rx_tx_bytes(&self) -> (u64, u64) {
        let g = self.inner.lock().unwrap();
        (g.rx_ok_bytes, g.tx_ok_bytes)
    }

    /// Return a single-mutex-consistent conservation snapshot across all packet and byte counters.
    pub fn accounting_snapshot(&self) -> AppAccountingSnapshot {
        let g = self.inner.lock().unwrap();
        let accounted_pkts = g
            .tx_ok_pkts
            .saturating_add(g.tx_failed_pkts)
            .saturating_add(g.queue_drop_pkts)
            .saturating_add(g.reconnect_flush_pkts)
            .saturating_add(g.shutdown_drop_pkts)
            .saturating_add(g.queue_pending_pkts)
            .saturating_add(g.inflight_pkts);
        let accounted_bytes = g
            .tx_ok_bytes
            .saturating_add(g.tx_failed_bytes)
            .saturating_add(g.queue_drop_bytes)
            .saturating_add(g.reconnect_flush_bytes)
            .saturating_add(g.shutdown_drop_bytes)
            .saturating_add(g.queue_pending_bytes)
            .saturating_add(g.inflight_bytes);

        let pkt_imbalance = (g.rx_ok_pkts as i128 - accounted_pkts as i128) as i64;
        let byte_imbalance = (g.rx_ok_bytes as i128 - accounted_bytes as i128) as i64;

        AppAccountingSnapshot {
            rx_ok_pkts: g.rx_ok_pkts,
            rx_ok_bytes: g.rx_ok_bytes,
            tx_ok_pkts: g.tx_ok_pkts,
            tx_ok_bytes: g.tx_ok_bytes,
            tx_failed_pkts: g.tx_failed_pkts,
            tx_failed_bytes: g.tx_failed_bytes,
            queue_drop_pkts: g.queue_drop_pkts,
            queue_drop_bytes: g.queue_drop_bytes,
            queue_drop_classes: g.queue_drop_classes,
            reconnect_flush_pkts: g.reconnect_flush_pkts,
            reconnect_flush_bytes: g.reconnect_flush_bytes,
            shutdown_drop_pkts: g.shutdown_drop_pkts,
            shutdown_drop_bytes: g.shutdown_drop_bytes,
            queue_pending_pkts: g.queue_pending_pkts,
            queue_pending_bytes: g.queue_pending_bytes,
            inflight_pkts: g.inflight_pkts,
            inflight_bytes: g.inflight_bytes,
            rx_errors_total: g.rx_errors_total,
            connect_errors_total: g.connect_errors_total,
            queue_depth: g.buf.len(),
            queue_cap: self.cap,
            queue_peak: g.queue_peak,
            conservation_ok: pkt_imbalance == 0 && byte_imbalance == 0,
            pkt_imbalance,
            byte_imbalance,
            last_error: g.last_send_error.clone(),
            last_rx_error: g.last_rx_error.clone(),
            last_connect_error: g.last_connect_error.clone(),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::sync::Arc;
    use std::thread;

    #[test]
    fn overflow_uses_receiver_state_at_eviction() {
        let queue = RingQueue::new(1);
        queue.enqueue_rx(Arc::from([0; 10]), 0, 0);
        queue.enqueue_rx(Arc::from([0; 20]), 0, 0);
        queue.set_receiver_state(ReceiverState::Unknown);
        queue.enqueue_rx(Arc::from([0; 30]), 0, 0);
        queue.set_receiver_state(ReceiverState::Connected);
        queue.enqueue_rx(Arc::from([0; 40]), 0, 0);
        queue.set_receiver_state(ReceiverState::Waiting);
        queue.enqueue_rx(Arc::from([0; 50]), 0, 0);
        let snapshot = queue.accounting_snapshot();
        assert_eq!(snapshot.queue_drop_pkts, 4);
        assert_eq!(snapshot.queue_drop_bytes, 100);
        assert_eq!(snapshot.queue_drop_classes, QueueDropClasses {
            waiting_pkts: 2, waiting_bytes: 50,
            connected_pkts: 1, connected_bytes: 30,
            unknown_pkts: 1, unknown_bytes: 20,
        });
        assert!(snapshot.conservation_ok);
    }

    #[test]
    fn ring_conservation_holds_across_overflow_flush_send_fail_and_shutdown() {
        let q = Arc::new(RingQueue::new(3));
        assert!(!q.enqueue_rx(Arc::from([1u8; 100]), 1, 1));
        assert!(!q.enqueue_rx(Arc::from([2u8; 200]), 2, 2));
        assert!(!q.enqueue_rx(Arc::from([3u8; 300]), 3, 3));
        // Evicts 100B, then 200B
        assert!(q.enqueue_rx(Arc::from([4u8; 400]), 4, 4));
        assert!(q.enqueue_rx(Arc::from([5u8; 500]), 5, 5));

        let s1 = q.accounting_snapshot();
        assert!(s1.conservation_ok);
        assert_eq!(s1.rx_ok_pkts, 5);
        assert_eq!(s1.rx_ok_bytes, 1500);
        assert_eq!(s1.queue_drop_pkts, 2);
        assert_eq!(s1.queue_drop_bytes, 300);
        assert_eq!(s1.queue_pending_pkts, 3);
        assert_eq!(s1.queue_pending_bytes, 1200);
        assert_eq!(s1.queue_peak, 3);

        // Pop 300B into inflight -> verify inflight is counted in conservation
        let inf = q.pop_for_send(Duration::from_millis(10)).unwrap();
        let s2 = q.accounting_snapshot();
        assert!(s2.conservation_ok);
        assert_eq!(s2.inflight_pkts, 1);
        assert_eq!(s2.inflight_bytes, 300);
        assert_eq!(s2.queue_pending_pkts, 2);
        assert_eq!(s2.queue_pending_bytes, 900);
        inf.complete_tx_ok();

        // Pop 400B -> simulate send failure
        let inf2 = q.pop_for_send(Duration::from_millis(10)).unwrap();
        inf2.complete_tx_failed("SRT send timeout".to_string());

        // Reconnect flush remaining 500B
        let (fp, fb) = q.flush_for_reconnect();
        assert_eq!((fp, fb), (1, 500));

        // Enqueue 600B and close -> shutdown_drop
        q.enqueue_rx(Arc::from([6u8; 600]), 6, 6);
        q.close();

        // Separate error counters
        q.record_rx_error("recv broke".to_string());
        q.record_connect_error("dial timeout".to_string());

        let sf = q.accounting_snapshot();
        assert!(sf.conservation_ok, "snapshot={sf:?}");
        assert_eq!(sf.pkt_imbalance, 0);
        assert_eq!(sf.byte_imbalance, 0);
        assert_eq!(sf.rx_ok_pkts, 6);
        assert_eq!(sf.rx_ok_bytes, 2100);
        assert_eq!(sf.tx_ok_pkts, 1);
        assert_eq!(sf.tx_ok_bytes, 300);
        assert_eq!(sf.tx_failed_pkts, 1);
        assert_eq!(sf.tx_failed_bytes, 400);
        assert_eq!(sf.queue_drop_pkts, 2);
        assert_eq!(sf.queue_drop_bytes, 300);
        assert_eq!(sf.reconnect_flush_pkts, 1);
        assert_eq!(sf.reconnect_flush_bytes, 500);
        assert_eq!(sf.shutdown_drop_pkts, 1);
        assert_eq!(sf.shutdown_drop_bytes, 600);
        assert_eq!(sf.rx_errors_total, 1);
        assert_eq!(sf.connect_errors_total, 1);
    }

    #[test]
    fn concurrent_sampling_never_violates_packet_or_byte_conservation() {
        let q = Arc::new(RingQueue::new(32));
        let done = Arc::new(AtomicBool::new(false));
        let start = Arc::new(std::sync::Barrier::new(3));

        let q_prod = Arc::clone(&q);
        let start_p = Arc::clone(&start);
        let prod = thread::spawn(move || {
            start_p.wait();
            for i in 0..4000u32 {
                let sz = 188 * ((i as usize % 7) + 1);
                q_prod.enqueue_rx(Arc::from(vec![0x47u8; sz]), i as i64, i as i64);
                if i % 500 == 250 {
                    let _ = q_prod.flush_for_reconnect();
                }
                if i % 64 == 0 {
                    thread::yield_now();
                }
            }
        });

        let q_cons = Arc::clone(&q);
        let done_c = Arc::clone(&done);
        let start_c = Arc::clone(&start);
        let cons = thread::spawn(move || {
            start_c.wait();
            let mut n = 0u64;
            while !done_c.load(Ordering::Relaxed) || q_cons.accounting_snapshot().queue_pending_pkts > 0 {
                if let Some(pkt) = q_cons.pop_for_send(Duration::from_millis(5)) {
                    n += 1;
                    if n % 17 == 0 {
                        pkt.complete_tx_failed("injected".to_string());
                    } else {
                        pkt.complete_tx_ok();
                    }
                }
            }
        });

        let q_obs = Arc::clone(&q);
        let done_o = Arc::clone(&done);
        let start_o = Arc::clone(&start);
        let obs = thread::spawn(move || {
            start_o.wait();
            let mut checks = 0u64;
            while !done_o.load(Ordering::Relaxed) {
                let s = q_obs.accounting_snapshot();
                assert!(s.conservation_ok, "torn/imbalanced snapshot: {s:?}");
                assert_eq!(s.pkt_imbalance, 0);
                assert_eq!(s.byte_imbalance, 0);
                checks += 1;
            }
            checks
        });

        prod.join().unwrap();
        done.store(true, Ordering::Relaxed);
        cons.join().unwrap();
        let checks = obs.join().unwrap();
        q.close();

        let final_snap = q.accounting_snapshot();
        assert!(checks > 10);
        assert!(final_snap.conservation_ok, "final={final_snap:?}");
        assert_eq!(final_snap.rx_ok_pkts, 4000);
        assert_eq!(final_snap.queue_pending_pkts, 0);
        assert_eq!(final_snap.inflight_pkts, 0);
    }

    #[test]
    fn enqueue_rx_buf_recycles_steady_state_buffers_and_preserves_conservation() {
        let q = RingQueue::new(4);
        let mut buf = q.take_buf();
        assert_eq!(buf.len(), PACKET_BUF_CAPACITY);

        let initial_ptr = buf.as_ptr();
        let mut ptrs = std::collections::HashSet::new();
        ptrs.insert(initial_ptr);

        for i in 0..200u64 {
            let len = 1316;
            buf[..len].fill((i & 0xFF) as u8);
            let (_, next) = q.enqueue_rx_buf(buf, len, i as i64, i as i64);
            ptrs.insert(next.as_ptr());
            let inf = q.pop_for_send(Duration::from_millis(5)).unwrap();
            assert_eq!(inf.payload().len(), len);
            inf.complete_tx_ok();
            buf = next;
        }
        // Only initial + at most 1 queued buffer needed in steady-state ping-pong.
        assert!(ptrs.len() <= 3, "expected buffer reuse, saw {} allocations", ptrs.len());

        // Overflow eviction returns an already allocated buffer cleanly.
        for i in 0..10u64 {
            let (_, next) = q.enqueue_rx_buf(buf, 1316, i as i64, i as i64);
            buf = next;
        }
        assert_eq!(q.flush_for_reconnect(), (4, 4 * 1316));
        q.close();

        let snap = q.accounting_snapshot();
        assert!(snap.conservation_ok, "snap={snap:?}");
        assert_eq!(snap.rx_ok_pkts, 210);
        assert_eq!(snap.tx_ok_pkts, 200);
        assert_eq!(snap.queue_drop_pkts, 6);
        assert_eq!(snap.reconnect_flush_pkts, 4);
    }

    #[test]
    fn settle_ok_and_pop_next_preserves_conservation() {
        let q = RingQueue::new(8);
        let mut buf = q.take_buf();
        for i in 0..5u64 {
            buf[..188].fill(i as u8);
            let (_, next) = q.enqueue_rx_buf(buf, 188, i as i64, i as i64);
            buf = next;
        }
        let mut cur = q.pop_for_send(Duration::from_millis(5));
        let mut sent = 0u64;
        while let Some(inf) = cur {
            assert_eq!(inf.payload()[0], sent as u8);
            sent += 1;
            cur = q.settle_ok_and_pop_next(inf, Duration::from_millis(2));
        }
        let snap = q.accounting_snapshot();
        assert_eq!(sent, 5);
        assert!(snap.conservation_ok, "snap={snap:?}");
        assert_eq!(snap.rx_ok_pkts, 5);
        assert_eq!(snap.tx_ok_pkts, 5);
        assert_eq!(snap.inflight_pkts, 0);
        assert_eq!(snap.queue_pending_pkts, 0);
    }
}
