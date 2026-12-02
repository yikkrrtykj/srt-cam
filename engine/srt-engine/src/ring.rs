use std::collections::VecDeque;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, Condvar, Mutex};
use std::time::Duration;

/// Bounded single-producer single-consumer ring queue decoupling SRT ingest from SRT egress.
/// On overflow (disconnected or congested egress), the oldest packet is dropped so ingest
/// NEVER stalls and `dropped_total` records every single application-layer queue drop.
pub struct RingQueue {
    cap: usize,
    inner: Mutex<QueueState>,
    not_empty: Condvar,
    depth: AtomicUsize,
    dropped_total: AtomicU64,
}

struct QueueState {
    buf: VecDeque<Arc<[u8]>>,
    closed: bool,
}

impl RingQueue {
    pub fn new(cap: usize) -> Self {
        let cap = cap.max(1);
        Self {
            cap,
            inner: Mutex::new(QueueState {
                buf: VecDeque::with_capacity(cap),
                closed: false,
            }),
            not_empty: Condvar::new(),
            depth: AtomicUsize::new(0),
            dropped_total: AtomicU64::new(0),
        }
    }

    /// Push a packet without blocking. Returns true if an older packet was evicted.
    pub fn push(&self, pkt: Arc<[u8]>) -> bool {
        let mut guard = self.inner.lock().unwrap();
        if guard.closed {
            return false;
        }
        let mut evicted = false;
        if guard.buf.len() >= self.cap {
            guard.buf.pop_front();
            self.dropped_total.fetch_add(1, Ordering::Relaxed);
            evicted = true;
        }
        guard.buf.push_back(pkt);
        self.depth.store(guard.buf.len(), Ordering::Relaxed);
        self.not_empty.notify_one();
        evicted
    }

    /// Pop the oldest queued packet, waiting up to `timeout`.
    pub fn pop_timeout(&self, timeout: Duration) -> Option<Arc<[u8]>> {
        let mut guard = self.inner.lock().unwrap();
        if guard.buf.is_empty() && !guard.closed {
            let (g, _) = self.not_empty.wait_timeout(guard, timeout).unwrap();
            guard = g;
        }
        let item = guard.buf.pop_front();
        self.depth.store(guard.buf.len(), Ordering::Relaxed);
        item
    }

    /// Flush stale buffered packets right before a freshly connected egress session starts
    /// so the decoder resumes immediately at the live edge instead of replaying old frames.
    pub fn flush(&self) -> usize {
        let mut guard = self.inner.lock().unwrap();
        let n = guard.buf.len();
        guard.buf.clear();
        self.depth.store(0, Ordering::Relaxed);
        n
    }

    pub fn close(&self) {
        let mut guard = self.inner.lock().unwrap();
        guard.closed = true;
        self.not_empty.notify_all();
    }

    pub fn depth(&self) -> usize {
        self.depth.load(Ordering::Relaxed)
    }

    pub fn cap(&self) -> usize {
        self.cap
    }

    pub fn dropped_total(&self) -> u64 {
        self.dropped_total.load(Ordering::Relaxed)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn ring_drops_oldest_on_overflow_without_blocking() {
        let q = RingQueue::new(3);
        assert!(!q.push(Arc::from([1u8; 4])));
        assert!(!q.push(Arc::from([2u8; 4])));
        assert!(!q.push(Arc::from([3u8; 4])));
        assert!(q.push(Arc::from([4u8; 4])));
        assert!(q.push(Arc::from([5u8; 4])));

        assert_eq!(q.depth(), 3);
        assert_eq!(q.dropped_total(), 2);
        assert_eq!(q.pop_timeout(Duration::from_millis(10)).unwrap()[0], 3);
        assert_eq!(q.pop_timeout(Duration::from_millis(10)).unwrap()[0], 4);
        assert_eq!(q.pop_timeout(Duration::from_millis(10)).unwrap()[0], 5);
        assert_eq!(q.depth(), 0);
    }
}
