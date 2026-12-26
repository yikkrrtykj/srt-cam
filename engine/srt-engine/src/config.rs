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
    /// Optional raw `host:port` specs matching `EgressMode::Caller` for periodic DNS re-resolution.
    pub egress_caller_specs: Vec<String>,
    pub bonding_mode: BondingMode,
    pub rcvbuf_bytes: i32,
    pub sndbuf_bytes: i32,
    pub latency_ms: i32,
    pub ingest_latency_ms: Option<i32>,
    pub egress_latency_ms: Option<i32>,
    pub group_min_stable_ms: Option<i32>,
    pub passphrase: Option<String>,
    pub ingest_passphrase: Option<String>,
    pub egress_passphrase: Option<String>,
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
            egress_caller_specs: Vec::new(),
            bonding_mode: BondingMode::Auto,
            rcvbuf_bytes: 33_554_432, // 32 MiB
            sndbuf_bytes: 33_554_432, // 32 MiB
            latency_ms: 250,
            ingest_latency_ms: None,
            egress_latency_ms: None,
            group_min_stable_ms: None,
            passphrase: None,
            ingest_passphrase: None,
            egress_passphrase: None,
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
    pub fn effective_ingest_latency_ms(&self) -> i32 {
        self.ingest_latency_ms.unwrap_or(self.latency_ms)
    }

    pub fn effective_egress_latency_ms(&self) -> i32 {
        self.egress_latency_ms.unwrap_or(self.latency_ms)
    }

    pub fn effective_group_min_stable_ms(&self) -> i32 {
        self.group_min_stable_ms
            .unwrap_or_else(|| (self.effective_egress_latency_ms() / 2).clamp(60, 2000))
    }

    pub fn effective_ingest_passphrase(&self) -> Option<&str> {
        self.ingest_passphrase
            .as_deref()
            .or(self.passphrase.as_deref())
    }

    pub fn effective_egress_passphrase(&self) -> Option<&str> {
        self.egress_passphrase
            .as_deref()
            .or(self.passphrase.as_deref())
    }

    pub fn from_env_and_args<I, S>(args: I) -> Result<Self, String>
    where
        I: IntoIterator<Item = S>,
        S: Into<String>,
    {
        let mut cfg = Self::default();

        if let Some(v) = non_empty_env("SRT_CHANNEL_ID") {
            cfg.channel_id = v;
        }
        if let Some(v) = non_empty_env("SRT_INGEST_LISTEN") {
            cfg.ingest_listen = parse_listen_addr(&v)?;
        }
        if let Some(v) = non_empty_env("SRT_EGRESS_LISTEN") {
            cfg.egress = EgressMode::Listener(parse_listen_addr(&v)?);
            cfg.egress_caller_specs.clear();
        }
        if let Some(v) = non_empty_env("SRT_EGRESS_CALLER") {
            let (addrs, specs) = parse_caller_targets(&v)?;
            cfg.egress = EgressMode::Caller(addrs);
            cfg.egress_caller_specs = specs;
        }
        if let Some(v) = non_empty_env("SRT_BONDING_MODE") {
            cfg.bonding_mode = BondingMode::parse(&v)?;
        }
        parse_env_into("SRT_RCVBUF", &mut cfg.rcvbuf_bytes)?;
        parse_env_into("SRT_SNDBUF", &mut cfg.sndbuf_bytes)?;
        parse_env_into("SRT_LATENCY_MS", &mut cfg.latency_ms)?;
        parse_opt_env_into("SRT_INGEST_LATENCY_MS", &mut cfg.ingest_latency_ms)?;
        parse_opt_env_into("SRT_EGRESS_LATENCY_MS", &mut cfg.egress_latency_ms)?;
        parse_opt_env_into("SRT_GROUP_MIN_STABLE_MS", &mut cfg.group_min_stable_ms)?;
        if let Ok(v) = env::var("SRT_PASSPHRASE") {
            if !v.is_empty() {
                cfg.passphrase = Some(v);
            }
        }
        if let Ok(v) = env::var("SRT_INGEST_PASSPHRASE") {
            if !v.is_empty() {
                cfg.ingest_passphrase = Some(v);
            }
        }
        if let Ok(v) = env::var("SRT_EGRESS_PASSPHRASE") {
            if !v.is_empty() {
                cfg.egress_passphrase = Some(v);
            }
        }
        parse_env_into("SRT_PBKEYLEN", &mut cfg.pbkeylen)?;
        if let Ok(v) = env::var("SRT_STREAMID") {
            if !v.is_empty() {
                cfg.streamid = Some(v);
            }
        }
        parse_env_into("SRT_QUEUE_CAP", &mut cfg.queue_cap)?;
        parse_env_into("SRT_STATS_INTERVAL_MS", &mut cfg.stats_interval_ms)?;
        if let Some(v) = non_empty_env("SRT_API_LISTEN") {
            cfg.api_listen = parse_listen_addr(&v)?;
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
                "--egress-listen" => {
                    cfg.egress = EgressMode::Listener(parse_listen_addr(&val)?);
                    cfg.egress_caller_specs.clear();
                }
                "--egress-caller" => {
                    let (addrs, specs) = parse_caller_targets(&val)?;
                    cfg.egress = EgressMode::Caller(addrs);
                    cfg.egress_caller_specs = specs;
                }
                "--bonding-mode" => cfg.bonding_mode = BondingMode::parse(&val)?,
                "--rcvbuf" => cfg.rcvbuf_bytes = parse_flag(&flag, &val)?,
                "--sndbuf" => cfg.sndbuf_bytes = parse_flag(&flag, &val)?,
                "--latency-ms" => cfg.latency_ms = parse_flag(&flag, &val)?,
                "--ingest-latency-ms" => {
                    cfg.ingest_latency_ms = Some(parse_flag(&flag, &val)?);
                }
                "--egress-latency-ms" => {
                    cfg.egress_latency_ms = Some(parse_flag(&flag, &val)?);
                }
                "--group-min-stable-ms" => {
                    cfg.group_min_stable_ms = Some(parse_flag(&flag, &val)?);
                }
                "--passphrase" => {
                    cfg.passphrase = if val.is_empty() { None } else { Some(val) };
                }
                "--ingest-passphrase" => {
                    cfg.ingest_passphrase = if val.is_empty() { None } else { Some(val) };
                }
                "--egress-passphrase" => {
                    cfg.egress_passphrase = if val.is_empty() { None } else { Some(val) };
                }
                "--pbkeylen" => cfg.pbkeylen = parse_flag(&flag, &val)?,
                "--streamid" => {
                    cfg.streamid = if val.is_empty() { None } else { Some(val) };
                }
                "--queue-cap" => cfg.queue_cap = parse_flag(&flag, &val)?,
                "--api-listen" => cfg.api_listen = parse_listen_addr(&val)?,
                "--max-preview-viewers" => cfg.max_preview_viewers = parse_flag(&flag, &val)?,
                "--preview-timeout-sec" => cfg.preview_timeout_sec = parse_flag(&flag, &val)?,
                "--stats-interval-ms" => cfg.stats_interval_ms = parse_flag(&flag, &val)?,
                other => return Err(format!("unknown flag {other}\n\n{}", usage_text())),
            }
            i += 1;
        }

        cfg.validate()?;
        Ok(cfg)
    }

    pub fn validate(&self) -> Result<(), String> {
        const MAX_BUF_BYTES: i32 = 512 * 1024 * 1024;
        if self.channel_id.trim().is_empty() {
            return Err("channel-id must not be empty".to_string());
        }
        if self.rcvbuf_bytes < 65_536 || self.rcvbuf_bytes > MAX_BUF_BYTES {
            return Err("rcvbuf must be within 65536..=536870912 bytes".to_string());
        }
        if self.sndbuf_bytes < 65_536 || self.sndbuf_bytes > MAX_BUF_BYTES {
            return Err("sndbuf must be within 65536..=536870912 bytes".to_string());
        }
        for (name, lat) in [
            ("latency-ms", self.latency_ms),
            ("ingest-latency-ms", self.effective_ingest_latency_ms()),
            ("egress-latency-ms", self.effective_egress_latency_ms()),
        ] {
            if !(20..=8000).contains(&lat) {
                return Err(format!("{name} must be within 20..=8000"));
            }
        }
        let min_stable = self.effective_group_min_stable_ms();
        if !(60..=2000).contains(&min_stable) {
            return Err("group-min-stable-ms must be within 60..=2000".to_string());
        }
        for (name, pass) in [
            ("passphrase", self.passphrase.as_deref()),
            ("ingest-passphrase", self.ingest_passphrase.as_deref()),
            ("egress-passphrase", self.egress_passphrase.as_deref()),
        ] {
            if let Some(p) = pass {
                if p.len() < 10 || p.len() > 79 {
                    return Err(format!(
                        "SRT {name} length must be 10..=79 characters"
                    ));
                }
            }
        }
        if !matches!(self.pbkeylen, 16 | 24 | 32) {
            return Err("pbkeylen must be 16, 24, or 32".to_string());
        }
        if let Some(ref sid) = self.streamid {
            if sid.len() > 512 {
                return Err("streamid must be <= 512 bytes".to_string());
            }
        }
        if self.queue_cap < 8 || self.queue_cap > 16384 {
            return Err("queue-cap must be within 8..=16384".to_string());
        }
        if self.preview_timeout_sec < 1 {
            return Err("preview-timeout-sec must be >= 1".to_string());
        }
        if self.stats_interval_ms < 100 || self.stats_interval_ms > 10_000 {
            return Err("stats-interval-ms must be within 100..=10000".to_string());
        }
        if let EgressMode::Caller(ref targets) = self.egress {
            if targets.is_empty() {
                return Err("egress-caller requires at least one host:port target".to_string());
            }
        }
        Ok(())
    }
}

fn non_empty_env(key: &str) -> Option<String> {
    env::var(key)
        .ok()
        .map(|v| v.trim().to_string())
        .filter(|v| !v.is_empty())
}

fn parse_env_into<T: std::str::FromStr>(key: &str, out: &mut T) -> Result<(), String> {
    if let Ok(v) = env::var(key) {
        let trimmed = v.trim();
        if !trimmed.is_empty() {
            *out = trimmed
                .parse()
                .map_err(|_| format!("invalid {key}={v:?}"))?;
        }
    }
    Ok(())
}

fn parse_opt_env_into<T: std::str::FromStr>(key: &str, out: &mut Option<T>) -> Result<(), String> {
    if let Ok(v) = env::var(key) {
        let trimmed = v.trim();
        if !trimmed.is_empty() {
            *out = Some(
                trimmed
                    .parse()
                    .map_err(|_| format!("invalid {key}={v:?}"))?,
            );
        }
    }
    Ok(())
}

fn parse_flag<T: std::str::FromStr>(flag: &str, val: &str) -> Result<T, String> {
    val.parse().map_err(|_| format!("invalid {flag}={val:?}"))
}

/// Resolve a `host:port` specification, preferring IPv4 over IPv6 when DNS returns both.
pub fn resolve_socket_addr(addr: &str, label: &str, raw_for_err: &str) -> Result<SocketAddr, String> {
    if let Ok(sa) = addr.parse::<SocketAddr>() {
        return Ok(sa);
    }
    let resolved: Vec<SocketAddr> = addr
        .to_socket_addrs()
        .map_err(|_| format!("invalid {label} {raw_for_err:?}"))?
        .collect();
    resolved
        .iter()
        .copied()
        .find(SocketAddr::is_ipv4)
        .or_else(|| resolved.first().copied())
        .ok_or_else(|| format!("invalid {label} {raw_for_err:?}"))
}

pub fn parse_listen_addr(raw: &str) -> Result<SocketAddr, String> {
    let trimmed = raw.trim();
    if let Some(port) = trimmed.strip_prefix(':') {
        let normalized = format!("0.0.0.0:{port}");
        resolve_socket_addr(&normalized, "listen address", raw)
    } else {
        resolve_socket_addr(trimmed, "listen address", raw)
    }
}

fn parse_caller_targets(raw: &str) -> Result<(Vec<SocketAddr>, Vec<String>), String> {
    let mut out = Vec::new();
    let mut specs = Vec::new();
    for part in raw.split(',') {
        let s = part.trim();
        if s.is_empty() {
            continue;
        }
        out.push(resolve_socket_addr(s, "egress caller address", s)?);
        specs.push(s.to_string());
    }
    if out.is_empty() {
        return Err(format!("no valid caller targets in {raw:?}"));
    }
    Ok((out, specs))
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
       --latency-ms <MS>             Default SRT TSBPD latency ms (default: 250)\n\
       --ingest-latency-ms <MS>      Override SRT ingest TSBPD latency ms\n\
       --egress-latency-ms <MS>      Override SRT egress TSBPD latency ms\n\
       --group-min-stable-ms <MS>    Bonding minimum link stability ms (60..2000)\n\
       --passphrase <SECRET>         Optional default SRT AES passphrase (10..79 chars)\n\
       --ingest-passphrase <SECRET>  Override SRT ingest AES passphrase\n\
       --egress-passphrase <SECRET>  Override SRT egress AES passphrase\n\
       --pbkeylen <16|24|32>         AES key length bytes (default: 16)\n\
       --streamid <STR>              Optional SRT streamid for egress caller (<= 512 bytes)\n\
       --queue-cap <PKTS>            Bounded ingest->egress ring capacity (default: 512)\n\
       --api-listen <IP:PORT>        Loopback telemetry & preview HTTP address (default: 127.0.0.1:28001)\n\
       --max-preview-viewers <N>     Max concurrent HTTP /v1/ts preview viewers (default: 4)\n\
       --preview-timeout-sec <SEC>   HTTP /v1/ts preview stream timeout seconds (default: 8)\n\
       --stats-interval-ms <MS>      Native libsrt stats polling interval ms (default: 500)"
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

    #[test]
    fn validate_per_leg_options_and_bounds() {
        let cfg = EngineConfig::from_env_and_args([
            "srt-engine",
            "--ingest-latency-ms=400",
            "--egress-latency-ms=120",
            "--group-min-stable-ms=200",
            "--ingest-passphrase=0123456789abcdef",
            "--stats-interval-ms=250",
        ])
        .expect("valid per-leg config");
        assert_eq!(cfg.effective_ingest_latency_ms(), 400);
        assert_eq!(cfg.effective_egress_latency_ms(), 120);
        assert_eq!(cfg.effective_group_min_stable_ms(), 200);
        assert_eq!(cfg.effective_ingest_passphrase(), Some("0123456789abcdef"));
        assert_eq!(cfg.effective_egress_passphrase(), None);
        assert_eq!(cfg.stats_interval_ms, 250);

        let long_sid = "a".repeat(513);
        assert!(EngineConfig::from_env_and_args(["srt-engine", "--streamid", &long_sid]).is_err());
        assert!(EngineConfig::from_env_and_args(["srt-engine", "--preview-timeout-sec=0"]).is_err());
        assert!(EngineConfig::from_env_and_args(["srt-engine", "--stats-interval-ms=50"]).is_err());
    }
}
