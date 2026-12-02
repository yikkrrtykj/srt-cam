use std::env;
use std::net::{SocketAddr, ToSocketAddrs};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum BondingMode {
    /// Listener accepts both single callers and SRT_GROUP bonded callers (SRTO_GROUPCONNECT=1).
    /// Egress caller uses Broadcast if multiple targets are given, otherwise single connection.
    Auto,
    /// Disable SRT_GROUP on listener & caller.
    None,
    /// Native SRT Broadcast bonding (active-active packet duplication across links).
    Broadcast,
    /// Native SRT Main/Backup bonding (automatic fast failover).
    Backup,
}

impl BondingMode {
    pub fn parse(s: &str) -> Result<Self, String> {
        match s.trim().to_ascii_lowercase().as_str() {
            "" | "auto" => Ok(Self::Auto),
            "none" | "off" | "disabled" => Ok(Self::None),
            "broadcast" => Ok(Self::Broadcast),
            "backup" | "main-backup" => Ok(Self::Backup),
            other => Err(format!(
                "invalid bonding mode {other:?}: expected auto|none|broadcast|backup"
            )),
        }
    }

    pub fn allow_group_connect(self) -> bool {
        !matches!(self, Self::None)
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum EgressMode {
    Listener(SocketAddr),
    Caller(Vec<SocketAddr>),
}

#[derive(Debug, Clone)]
pub struct EngineConfig {
    pub channel_id: String,
    pub ingest_listen: SocketAddr,
    pub egress: EgressMode,
    pub bonding_mode: BondingMode,
    pub rcvbuf_bytes: i32,
    pub sndbuf_bytes: i32,
    pub latency_ms: i32,
    pub passphrase: Option<String>,
    pub pbkeylen: i32,
    pub streamid: Option<String>,
    pub queue_cap: usize,
    pub api_listen: SocketAddr,
    pub max_preview_viewers: usize,
    pub preview_timeout_sec: u64,
    pub stats_interval_ms: u64,
}

impl Default for EngineConfig {
    fn default() -> Self {
        Self {
            channel_id: "srt-cam1".to_string(),
            ingest_listen: "0.0.0.0:20001".parse().unwrap(),
            egress: EgressMode::Listener("0.0.0.0:21001".parse().unwrap()),
            bonding_mode: BondingMode::Auto,
            rcvbuf_bytes: 33_554_432, // 32 MiB
            sndbuf_bytes: 33_554_432, // 32 MiB
            latency_ms: 250,
            passphrase: None,
            pbkeylen: 16,
            streamid: None,
            queue_cap: 512,
            api_listen: "127.0.0.1:28001".parse().unwrap(),
            max_preview_viewers: 4,
            preview_timeout_sec: 8,
            stats_interval_ms: 500,
        }
    }
}

impl EngineConfig {
    pub fn from_env_and_args<I, S>(args: I) -> Result<Self, String>
    where
        I: IntoIterator<Item = S>,
        S: Into<String>,
    {
        let mut cfg = Self::default();

        if let Ok(v) = env::var("SRT_CHANNEL_ID") {
            if !v.trim().is_empty() {
                cfg.channel_id = v.trim().to_string();
            }
        }
        if let Ok(v) = env::var("SRT_INGEST_LISTEN") {
            if !v.trim().is_empty() {
                cfg.ingest_listen = parse_listen_addr(&v)?;
            }
        }
        if let Ok(v) = env::var("SRT_EGRESS_LISTEN") {
            if !v.trim().is_empty() {
                cfg.egress = EgressMode::Listener(parse_listen_addr(&v)?);
            }
        }
        if let Ok(v) = env::var("SRT_EGRESS_CALLER") {
            if !v.trim().is_empty() {
                cfg.egress = EgressMode::Caller(parse_caller_targets(&v)?);
            }
        }
        if let Ok(v) = env::var("SRT_BONDING_MODE") {
            if !v.trim().is_empty() {
                cfg.bonding_mode = BondingMode::parse(&v)?;
            }
        }
        if let Ok(v) = env::var("SRT_RCVBUF") {
            if !v.trim().is_empty() {
                cfg.rcvbuf_bytes = v
                    .trim()
                    .parse()
                    .map_err(|_| format!("invalid SRT_RCVBUF={v:?}"))?;
            }
        }
        if let Ok(v) = env::var("SRT_SNDBUF") {
            if !v.trim().is_empty() {
                cfg.sndbuf_bytes = v
                    .trim()
                    .parse()
                    .map_err(|_| format!("invalid SRT_SNDBUF={v:?}"))?;
            }
        }
        if let Ok(v) = env::var("SRT_LATENCY_MS") {
            if !v.trim().is_empty() {
                cfg.latency_ms = v
                    .trim()
                    .parse()
                    .map_err(|_| format!("invalid SRT_LATENCY_MS={v:?}"))?;
            }
        }
        if let Ok(v) = env::var("SRT_PASSPHRASE") {
            if !v.is_empty() {
                cfg.passphrase = Some(v);
            }
        }
        if let Ok(v) = env::var("SRT_PBKEYLEN") {
            if !v.trim().is_empty() {
                cfg.pbkeylen = v
                    .trim()
                    .parse()
                    .map_err(|_| format!("invalid SRT_PBKEYLEN={v:?}"))?;
            }
        }
        if let Ok(v) = env::var("SRT_STREAMID") {
            if !v.is_empty() {
                cfg.streamid = Some(v);
            }
        }
        if let Ok(v) = env::var("SRT_QUEUE_CAP") {
            if !v.trim().is_empty() {
                cfg.queue_cap = v
                    .trim()
                    .parse()
                    .map_err(|_| format!("invalid SRT_QUEUE_CAP={v:?}"))?;
            }
        }
        if let Ok(v) = env::var("SRT_API_LISTEN") {
            if !v.trim().is_empty() {
                cfg.api_listen = parse_listen_addr(&v)?;
            }
        }

        let argv: Vec<String> = args.into_iter().map(Into::into).collect();
        let mut i = 1; // skip binary name
        while i < argv.len() {
            let arg = &argv[i];
            if arg == "-h" || arg == "--help" {
                return Err(usage_text());
            }
            let (flag, val) = if let Some((k, v)) = arg.split_once('=') {
                (k.to_string(), v.to_string())
            } else {
                i += 1;
                if i >= argv.len() {
                    return Err(format!("missing value for flag {arg}"));
                }
                (arg.clone(), argv[i].clone())
            };
            match flag.as_str() {
                "--channel-id" => cfg.channel_id = val,
                "--ingest-listen" => cfg.ingest_listen = parse_listen_addr(&val)?,
                "--egress-listen" => cfg.egress = EgressMode::Listener(parse_listen_addr(&val)?),
                "--egress-caller" => cfg.egress = EgressMode::Caller(parse_caller_targets(&val)?),
                "--bonding-mode" => cfg.bonding_mode = BondingMode::parse(&val)?,
                "--rcvbuf" => {
                    cfg.rcvbuf_bytes = val
                        .parse()
                        .map_err(|_| format!("invalid --rcvbuf={val:?}"))?;
                }
                "--sndbuf" => {
                    cfg.sndbuf_bytes = val
                        .parse()
                        .map_err(|_| format!("invalid --sndbuf={val:?}"))?;
                }
                "--latency-ms" => {
                    cfg.latency_ms = val
                        .parse()
                        .map_err(|_| format!("invalid --latency-ms={val:?}"))?;
                }
                "--passphrase" => {
                    cfg.passphrase = if val.is_empty() { None } else { Some(val) };
                }
                "--pbkeylen" => {
                    cfg.pbkeylen = val
                        .parse()
                        .map_err(|_| format!("invalid --pbkeylen={val:?}"))?;
                }
                "--streamid" => {
                    cfg.streamid = if val.is_empty() { None } else { Some(val) };
                }
                "--queue-cap" => {
                    cfg.queue_cap = val
                        .parse()
                        .map_err(|_| format!("invalid --queue-cap={val:?}"))?;
                }
                "--api-listen" => cfg.api_listen = parse_listen_addr(&val)?,
                "--max-preview-viewers" => {
                    cfg.max_preview_viewers = val
                        .parse()
                        .map_err(|_| format!("invalid --max-preview-viewers={val:?}"))?;
                }
                "--preview-timeout-sec" => {
                    cfg.preview_timeout_sec = val
                        .parse()
                        .map_err(|_| format!("invalid --preview-timeout-sec={val:?}"))?;
                }
                other => return Err(format!("unknown flag {other}\n\n{}", usage_text())),
            }
            i += 1;
        }

        cfg.validate()?;
        Ok(cfg)
    }

    pub fn validate(&self) -> Result<(), String> {
        if self.channel_id.trim().is_empty() {
            return Err("channel-id must not be empty".to_string());
        }
        if self.rcvbuf_bytes < 65_536 {
            return Err("rcvbuf must be >= 65536 bytes".to_string());
        }
        if self.sndbuf_bytes < 65_536 {
            return Err("sndbuf must be >= 65536 bytes".to_string());
        }
        if self.latency_ms < 20 || self.latency_ms > 8000 {
            return Err("latency-ms must be within 20..=8000".to_string());
        }
        if let Some(ref p) = self.passphrase {
            if p.len() < 10 || p.len() > 79 {
                return Err("SRT passphrase length must be 10..=79 characters".to_string());
            }
        }
        if !matches!(self.pbkeylen, 16 | 24 | 32) {
            return Err("pbkeylen must be 16, 24, or 32".to_string());
        }
        if self.queue_cap < 8 || self.queue_cap > 16384 {
            return Err("queue-cap must be within 8..=16384".to_string());
        }
        if let EgressMode::Caller(ref targets) = self.egress {
            if targets.is_empty() {
                return Err("egress-caller requires at least one host:port target".to_string());
            }
        }
        Ok(())
    }
}

pub fn parse_listen_addr(raw: &str) -> Result<SocketAddr, String> {
    let trimmed = raw.trim();
    let normalized = if let Some(port) = trimmed.strip_prefix(':') {
        format!("0.0.0.0:{port}")
    } else {
        trimmed.to_string()
    };
    normalized
        .parse::<SocketAddr>()
        .or_else(|_| {
            normalized
                .to_socket_addrs()
                .ok()
                .and_then(|mut it| it.next())
                .ok_or_else(|| format!("invalid listen address {raw:?}"))
        })
}

fn parse_caller_targets(raw: &str) -> Result<Vec<SocketAddr>, String> {
    let mut out = Vec::new();
    for part in raw.split(',') {
        let s = part.trim();
        if s.is_empty() {
            continue;
        }
        let addr = s
            .parse::<SocketAddr>()
            .or_else(|_| {
                s.to_socket_addrs()
                    .ok()
                    .and_then(|mut it| it.next())
                    .ok_or_else(|| format!("invalid egress caller address {s:?}"))
            })?;
        out.push(addr);
    }
    if out.is_empty() {
        return Err(format!("no valid caller targets in {raw:?}"));
    }
    Ok(out)
}

fn usage_text() -> String {
    "Usage: srt-engine [OPTIONS]\n\
     Options:\n\
       --channel-id <ID>             Channel identifier (default: srt-cam1)\n\
       --ingest-listen <[IP]:PORT>   SRT ingest listener address (default: 0.0.0.0:20001)\n\
       --egress-listen <[IP]:PORT>   SRT egress listener address (default: 0.0.0.0:21001)\n\
       --egress-caller <H:P[,H:P]>   SRT egress caller target(s) (overrides --egress-listen)\n\
       --bonding-mode <MODE>         auto | none | broadcast | backup (default: auto)\n\
       --rcvbuf <BYTES>              SRT/UDP receive buffer bytes (default: 33554432)\n\
       --sndbuf <BYTES>              SRT/UDP send buffer bytes (default: 33554432)\n\
       --latency-ms <MS>             SRT TSBPD latency ms (default: 250)\n\
       --passphrase <SECRET>         Optional SRT AES passphrase (10..79 chars)\n\
       --pbkeylen <16|24|32>         AES key length bytes (default: 16)\n\
       --streamid <STR>              Optional SRT streamid for egress caller\n\
       --queue-cap <PKTS>            Bounded ingest->egress ring capacity (default: 512)\n\
       --api-listen <IP:PORT>        Loopback telemetry & preview HTTP address (default: 127.0.0.1:28001)"
        .to_string()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_cli_flags_and_shorthand_ports() {
        let cfg = EngineConfig::from_env_and_args([
            "srt-engine",
            "--channel-id=srt-cam5",
            "--ingest-listen",
            ":20005",
            "--egress-listen=:21005",
            "--bonding-mode",
            "broadcast",
            "--queue-cap",
            "256",
            "--api-listen",
            "127.0.0.1:28005",
        ])
        .expect("valid config");

        assert_eq!(cfg.channel_id, "srt-cam5");
        assert_eq!(cfg.ingest_listen, "0.0.0.0:20005".parse().unwrap());
        assert_eq!(
            cfg.egress,
            EgressMode::Listener("0.0.0.0:21005".parse().unwrap())
        );
        assert_eq!(cfg.bonding_mode, BondingMode::Broadcast);
        assert_eq!(cfg.queue_cap, 256);
        assert_eq!(cfg.api_listen, "127.0.0.1:28005".parse().unwrap());
    }

    #[test]
    fn reject_short_srt_passphrase() {
        let err = EngineConfig::from_env_and_args(["srt-engine", "--passphrase", "short"])
            .unwrap_err();
        assert!(err.contains("10..=79"));
    }
}
