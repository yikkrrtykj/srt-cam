//! Egress caller addresses that the media-send thread can read without ever touching DNS.

use std::net::SocketAddr;
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

use crate::config::resolve_socket_addr;
use crate::pipeline::ShutdownWait;

pub(crate) const DNS_REFRESH_INTERVAL: Duration = Duration::from_secs(3);

/// Blocking `host:port` lookup. Only ever invoked on `srt-dns-*` threads.
pub type ResolveFn = Arc<dyn Fn(&str) -> Option<SocketAddr> + Send + Sync>;

pub(crate) fn system_resolver() -> ResolveFn {
    Arc::new(|spec| resolve_socket_addr(spec, "egress caller address", spec).ok())
}

/// Last known address per caller target. Each hostname target has its own refresh thread, so one
/// hanging lookup cannot delay the others; a failed lookup keeps the last good address.
pub(crate) struct CallerAddrCache {
    addrs: Arc<Mutex<Vec<SocketAddr>>>,
}

impl CallerAddrCache {
    /// `initial` holds the addresses resolved while parsing the configuration.
    pub(crate) fn start(
        initial: &[SocketAddr],
        specs: &[String],
        resolve: ResolveFn,
        shutdown_wait: &Arc<ShutdownWait>,
    ) -> Self {
        let addrs = Arc::new(Mutex::new(initial.to_vec()));
        if specs.len() == initial.len() {
            for (idx, spec) in specs.iter().enumerate() {
                if spec.parse::<SocketAddr>().is_ok() {
                    continue;
                }
                let spec = spec.clone();
                let addrs = Arc::clone(&addrs);
                let resolve = Arc::clone(&resolve);
                let shutdown_wait = Arc::clone(shutdown_wait);
                // Detached on purpose: getaddrinfo cannot be cancelled, and joining a hung lookup
                // would stall engine shutdown. The thread owns no libsrt state.
                let spawned = thread::Builder::new()
                    .name(format!("srt-dns-{idx}"))
                    .spawn(move || {
                        while !shutdown_wait.wait_timeout(DNS_REFRESH_INTERVAL) {
                            if let Some(addr) = resolve(&spec) {
                                addrs.lock().unwrap()[idx] = addr;
                            }
                        }
                    });
                if let Err(err) = spawned {
                    eprintln!("[srt-engine] egress DNS refresh unavailable, keeping startup address: {err}");
                }
            }
        }
        Self { addrs }
    }

    /// Never waits for DNS: the lock only ever covers copying or replacing stored addresses.
    pub(crate) fn current(&self) -> Vec<SocketAddr> {
        self.addrs.lock().unwrap().clone()
    }
}
