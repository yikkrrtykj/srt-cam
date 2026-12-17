use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
use std::sync::{mpsc, Arc, Mutex};

/// On-demand non-blocking MPEG-TS preview hub.
/// When zero preview viewers are connected, `broadcast_slice` is a single relaxed atomic load (zero alloc, zero lock).
/// When viewers connect to `GET /v1/ts`, payloads are shared by `Arc` into bounded channels.
pub struct PreviewHub {
    max_viewers: usize,
    viewer_count: AtomicUsize,
    next_id: AtomicU64,
    subs: Mutex<Vec<(u64, mpsc::SyncSender<Arc<[u8]>>)>>,
}

pub struct PreviewSubscription {
    id: u64,
    rx: mpsc::Receiver<Arc<[u8]>>,
    hub: Arc<PreviewHub>,
}

impl PreviewSubscription {
    pub fn receiver(&self) -> &mpsc::Receiver<Arc<[u8]>> {
        &self.rx
    }
}

impl Drop for PreviewSubscription {
    fn drop(&mut self) {
        let mut guard = self.hub.subs.lock().unwrap();
        if let Some(pos) = guard.iter().position(|(id, _)| *id == self.id) {
            guard.swap_remove(pos);
            self.hub.viewer_count.fetch_sub(1, Ordering::Relaxed);
        }
    }
}

impl PreviewHub {
    pub fn new(max_viewers: usize) -> Arc<Self> {
        let max_viewers = max_viewers.max(1);
        Arc::new(Self {
            max_viewers,
            viewer_count: AtomicUsize::new(0),
            next_id: AtomicU64::new(1),
            subs: Mutex::new(Vec::with_capacity(max_viewers)),
        })
    }

    #[inline]
    pub fn viewer_count(&self) -> usize {
        self.viewer_count.load(Ordering::Relaxed)
    }

    #[inline]
    pub fn broadcast_slice(&self, payload: &[u8]) {
        if self.viewer_count.load(Ordering::Relaxed) == 0 {
            return;
        }
        let guard = self.subs.lock().unwrap();
        let Some((last, rest)) = guard.split_last() else {
            return;
        };
        let pkt: Arc<[u8]> = Arc::from(payload);
        for (_, tx) in rest {
            // Non-blocking: drop frame for slow preview viewer; live relay never waits.
            let _ = tx.try_send(Arc::clone(&pkt));
        }
        let _ = last.1.try_send(pkt);
    }

    pub fn subscribe(self: &Arc<Self>) -> Option<PreviewSubscription> {
        let mut guard = self.subs.lock().unwrap();
        if guard.len() >= self.max_viewers {
            return None;
        }
        let id = self.next_id.fetch_add(1, Ordering::Relaxed);
        let (tx, rx) = mpsc::sync_channel(256);
        guard.push((id, tx));
        self.viewer_count.fetch_add(1, Ordering::Relaxed);
        Some(PreviewSubscription {
            id,
            rx,
            hub: Arc::clone(self),
        })
    }
}
