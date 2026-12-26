use std::env;
use std::process::ExitCode;
use std::sync::atomic::{AtomicBool, Ordering};
use std::thread;
use std::time::Duration;

use srt_engine::config::{EgressMode, EngineConfig};
use srt_engine::pipeline::EngineHandle;
use srt_engine::srt::{cleanup_srt, srt_version_string};
use srt_engine::telemetry::ENGINE_VERSION;

static STOP_REQUESTED: AtomicBool = AtomicBool::new(false);

extern "C" fn handle_signal(_sig: libc::c_int) {
    STOP_REQUESTED.store(true, Ordering::Relaxed);
}

fn main() -> ExitCode {
    let cfg = match EngineConfig::from_env_and_args(env::args()) {
        Ok(c) => c,
        Err(msg) => {
            eprintln!("{msg}");
            return if msg.starts_with("Usage:") {
                ExitCode::SUCCESS
            } else {
                ExitCode::from(2)
            };
        }
    };

    unsafe {
        libc::signal(
            libc::SIGINT,
            handle_signal as *const () as libc::sighandler_t,
        );
        libc::signal(
            libc::SIGTERM,
            handle_signal as *const () as libc::sighandler_t,
        );
        libc::signal(libc::SIGPIPE, libc::SIG_IGN);
    }

    let egress_desc = match &cfg.egress {
        EgressMode::Listener(a) => format!("listener://{a}"),
        EgressMode::Caller(v) => {
            let list: Vec<String> = v.iter().map(ToString::to_string).collect();
            format!("caller://{}", list.join(","))
        }
    };

    let mut engine = match EngineHandle::start(cfg.clone()) {
        Ok(e) => e,
        Err(err) => {
            eprintln!("[srt-engine] fatal startup error: {err}");
            return ExitCode::from(1);
        }
    };

    eprintln!(
        "[srt-engine] started {} (libsrt {}) channel={} ingest={} egress={} bonding={:?} api=http://{} queue_cap={} enc={}",
        ENGINE_VERSION,
        srt_version_string(),
        cfg.channel_id,
        engine.ingest_addr(),
        egress_desc,
        cfg.bonding_mode,
        engine.api_addr(),
        cfg.queue_cap,
        cfg.effective_ingest_passphrase().is_some() || cfg.effective_egress_passphrase().is_some()
    );

    let mut failed = false;
    while !STOP_REQUESTED.load(Ordering::Relaxed) {
        if !engine.workers_alive() {
            eprintln!("[srt-engine] fatal: worker thread exited unexpectedly");
            failed = true;
            break;
        }
        thread::sleep(Duration::from_millis(100));
    }

    eprintln!("[srt-engine] shutting down cleanly...");
    engine.stop();
    cleanup_srt();
    if failed {
        ExitCode::from(1)
    } else {
        ExitCode::SUCCESS
    }
}
