use std::ffi::CStr;
use std::fmt;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr, SocketAddrV4, SocketAddrV6};
use std::sync::Once;

use libc::{c_char, c_int, c_void, sockaddr_in, sockaddr_in6, sockaddr_storage};
use srt_sys::*;

use crate::config::BondingMode;

static SRT_INIT: Once = Once::new();

/// Initialize Haivision libsrt once per process.
pub fn ensure_srt_started() {
    SRT_INIT.call_once(|| unsafe {
        let rc = srt_startup();
        assert_eq!(rc, 0, "srt_startup failed");
        srt_setloglevel(SRT_LOG_CRIT);
    });
}

/// Format runtime libsrt version (e.g. `1.5.4`).
pub fn srt_version_string() -> String {
    ensure_srt_started();
    let v = unsafe { srt_getversion() };
    let major = (v >> 16) & 0xFF;
    let minor = (v >> 8) & 0xFF;
    let patch = v & 0xFF;
    format!("{major}.{minor}.{patch}")
}

#[derive(Debug, Clone)]
pub struct SrtError {
    pub code: i32,
    pub sys_errno: i32,
    pub message: String,
}

impl SrtError {
    pub fn last() -> Self {
        let mut sys_errno: c_int = 0;
        let code = unsafe { srt_getlasterror(&mut sys_errno) };
        let msg_ptr = unsafe { srt_getlasterror_str() };
        let message = if msg_ptr.is_null() {
            format!("srt error {code}")
        } else {
            unsafe { CStr::from_ptr(msg_ptr) }
                .to_string_lossy()
                .into_owned()
        };
        Self {
            code,
            sys_errno,
            message,
        }
    }

    pub fn is_timeout_or_wouldblock(&self) -> bool {
        matches!(self.code, SRT_EASYNCRCV | SRT_EASYNCSND | SRT_ETIMEOUT)
    }

    pub fn is_fatal_disconnect(&self) -> bool {
        matches!(
            self.code,
            SRT_ECONNLOST | SRT_ENOCONN | SRT_ESCLOSED | SRT_EINVSOCK | SRT_ECONNFAIL
        )
    }
}

impl fmt::Display for SrtError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            f,
            "SRT error {} (sys={}): {}",
            self.code, self.sys_errno, self.message
        )
    }
}

impl std::error::Error for SrtError {}

#[derive(Debug, Clone, Default)]
pub struct SocketOpts {
    pub rcvbuf_bytes: i32,
    pub sndbuf_bytes: i32,
    pub latency_ms: i32,
    pub passphrase: Option<String>,
    pub pbkeylen: i32,
    pub streamid: Option<String>,
    pub allow_group_connect: bool,
    pub rcv_timeout_ms: i32,
    pub snd_timeout_ms: i32,
}

#[derive(Debug, Clone, Copy, Default)]
pub struct SocketBufInspect {
    pub udp_rcv_req: i64,
    pub udp_rcv_eff: i64,
    pub udp_snd_req: i64,
    pub udp_snd_eff: i64,
    pub srt_rcv_eff: i64,
    pub srt_snd_eff: i64,
    pub rcv_capped: bool,
    pub snd_capped: bool,
}

#[derive(Debug, Clone)]
pub struct GroupMemberInfo {
    pub socket_id: SRTSOCKET,
    pub token: i32,
    pub peer_ip: String,
    pub sock_state: i32,
    pub member_state: i32,
    pub weight: u16,
}

impl GroupMemberInfo {
    pub fn status_str(&self) -> &'static str {
        match self.member_state {
            SRT_GST_RUNNING => "running",
            SRT_GST_IDLE => "idle",
            SRT_GST_PENDING => "pending",
            SRT_GST_BROKEN => "broken",
            _ => "unknown",
        }
    }
}

/// RAII wrapper over a native `SRTSOCKET` (single socket or `SRT_GROUP` descriptor).
pub struct SrtSocket {
    raw: SRTSOCKET,
    group_type: Option<i32>,
}

impl SrtSocket {
    pub fn new_single() -> Result<Self, SrtError> {
        ensure_srt_started();
        let raw = unsafe { srt_create_socket() };
        if raw == SRT_INVALID_SOCK {
            return Err(SrtError::last());
        }
        Ok(Self {
            raw,
            group_type: None,
        })
    }

    pub fn new_group(gtype: i32) -> Result<Self, SrtError> {
        ensure_srt_started();
        let raw = unsafe { srt_create_group(gtype) };
        if raw == SRT_INVALID_SOCK {
            return Err(SrtError::last());
        }
        Ok(Self {
            raw,
            group_type: Some(gtype),
        })
    }

    pub fn from_raw(raw: SRTSOCKET) -> Self {
        Self {
            raw,
            group_type: None,
        }
    }

    #[inline]
    pub fn raw(&self) -> SRTSOCKET {
        self.raw
    }

    #[inline]
    pub fn is_group(&self) -> bool {
        (self.raw & SRTGROUP_MASK) != 0
    }

    pub fn state(&self) -> i32 {
        unsafe { srt_getsockstate(self.raw) }
    }

    pub fn set_i32(&self, opt: c_int, val: i32) -> Result<(), SrtError> {
        let rc = unsafe {
            srt_setsockflag(
                self.raw,
                opt,
                (&val as *const i32).cast::<c_void>(),
                std::mem::size_of::<i32>() as c_int,
            )
        };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(())
        }
    }

    pub fn set_bool(&self, opt: c_int, val: bool) -> Result<(), SrtError> {
        let b: c_int = if val { 1 } else { 0 };
        self.set_i32(opt, b)
    }

    pub fn set_str(&self, opt: c_int, val: &str) -> Result<(), SrtError> {
        let rc = unsafe {
            srt_setsockflag(
                self.raw,
                opt,
                val.as_ptr().cast::<c_void>(),
                val.len() as c_int,
            )
        };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(())
        }
    }

    pub fn get_i32(&self, opt: c_int) -> Result<i32, SrtError> {
        let mut val: i32 = 0;
        let mut len = std::mem::size_of::<i32>() as c_int;
        let rc = unsafe {
            srt_getsockflag(
                self.raw,
                opt,
                (&mut val as *mut i32).cast::<c_void>(),
                &mut len,
            )
        };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(val)
        }
    }

    pub fn apply_common_live_opts(&self, opts: &SocketOpts, is_listener: bool) -> Result<(), SrtError> {
        self.set_i32(SRTO_TRANSTYPE, SRTT_LIVE)?;
        self.set_bool(SRTO_MESSAGEAPI, true)?;
        self.set_bool(SRTO_TSBPDMODE, true)?;
        self.set_bool(SRTO_TLPKTDROP, true)?;
        self.set_bool(SRTO_NAKREPORT, true)?;
        self.set_i32(SRTO_PAYLOADSIZE, SRT_LIVE_DEF_PLSIZE)?;
        self.set_i32(SRTO_RCVLATENCY, opts.latency_ms)?;
        self.set_i32(SRTO_PEERLATENCY, opts.latency_ms)?;
        self.set_i32(SRTO_PEERIDLETIMEO, 5000)?;
        self.set_i32(SRTO_RCVBUF, opts.rcvbuf_bytes)?;
        self.set_i32(SRTO_SNDBUF, opts.sndbuf_bytes)?;
        self.set_i32(SRTO_UDP_RCVBUF, opts.rcvbuf_bytes)?;
        self.set_i32(SRTO_UDP_SNDBUF, opts.sndbuf_bytes)?;
        if is_listener {
            self.set_bool(SRTO_REUSEADDR, true)?;
            if opts.allow_group_connect {
                self.set_i32(SRTO_GROUPCONNECT, 1)?;
            }
        }
        if let Some(ref pass) = opts.passphrase {
            self.set_str(SRTO_PASSPHRASE, pass)?;
            self.set_i32(SRTO_PBKEYLEN, opts.pbkeylen)?;
        }
        if !is_listener {
            if let Some(ref sid) = opts.streamid {
                self.set_str(SRTO_STREAMID, sid)?;
            }
        }
        Ok(())
    }

    pub fn set_io_timeouts(&self, rcv_ms: i32, snd_ms: i32) {
        if rcv_ms > 0 {
            let _ = self.set_i32(SRTO_RCVTIMEO, rcv_ms);
        }
        if snd_ms > 0 {
            let _ = self.set_i32(SRTO_SNDTIMEO, snd_ms);
        }
    }

    pub fn bind(&self, addr: SocketAddr) -> Result<(), SrtError> {
        let (storage, len) = to_sockaddr(addr);
        let rc = unsafe { srt_bind(self.raw, (&storage as *const sockaddr_storage).cast(), len) };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(())
        }
    }

    pub fn listen(&self, backlog: i32) -> Result<(), SrtError> {
        let rc = unsafe { srt_listen(self.raw, backlog) };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(())
        }
    }

    pub fn accept(&self) -> Result<(SrtSocket, Option<SocketAddr>), SrtError> {
        let mut storage: sockaddr_storage = unsafe { std::mem::zeroed() };
        let mut len = std::mem::size_of::<sockaddr_storage>() as c_int;
        let accepted = unsafe {
            srt_accept(
                self.raw,
                (&mut storage as *mut sockaddr_storage).cast(),
                &mut len,
            )
        };
        if accepted == SRT_INVALID_SOCK {
            return Err(SrtError::last());
        }
        Ok((SrtSocket::from_raw(accepted), from_sockaddr(&storage)))
    }

    pub fn connect(&self, addr: SocketAddr) -> Result<(), SrtError> {
        let (storage, len) = to_sockaddr(addr);
        let rc =
            unsafe { srt_connect(self.raw, (&storage as *const sockaddr_storage).cast(), len) };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(())
        }
    }

    pub fn local_addr(&self) -> Option<SocketAddr> {
        let mut storage: sockaddr_storage = unsafe { std::mem::zeroed() };
        let mut len = std::mem::size_of::<sockaddr_storage>() as c_int;
        let rc = unsafe {
            srt_getsockname(
                self.raw,
                (&mut storage as *mut sockaddr_storage).cast(),
                &mut len,
            )
        };
        if rc == SRT_ERROR {
            None
        } else {
            from_sockaddr(&storage)
        }
    }

    pub fn peer_addr(&self) -> Option<SocketAddr> {
        let mut storage: sockaddr_storage = unsafe { std::mem::zeroed() };
        let mut len = std::mem::size_of::<sockaddr_storage>() as c_int;
        let rc = unsafe {
            srt_getpeername(
                self.raw,
                (&mut storage as *mut sockaddr_storage).cast(),
                &mut len,
            )
        };
        if rc == SRT_ERROR {
            None
        } else {
            from_sockaddr(&storage)
        }
    }

    pub fn peer_ip_string(&self) -> String {
        if self.is_group() {
            if let Ok(members) = self.group_data() {
                if let Some(m) = members
                    .iter()
                    .find(|m| m.member_state == SRT_GST_RUNNING && !m.peer_ip.is_empty())
                    .or_else(|| members.iter().find(|m| !m.peer_ip.is_empty()))
                {
                    return m.peer_ip.clone();
                }
            }
            return String::new();
        }
        self.peer_addr()
            .map(|a| a.ip().to_string())
            .unwrap_or_default()
    }

    pub fn is_encrypted(&self, is_ingest: bool) -> bool {
        let opt = if is_ingest {
            SRTO_RCVKMSTATE
        } else {
            SRTO_SNDKMSTATE
        };
        if self.is_group() {
            if let Ok(members) = self.group_data() {
                return members.iter().any(|m| {
                    get_raw_i32(m.socket_id, opt)
                        .map(|st| st == SRT_KM_S_SECURED)
                        .unwrap_or(false)
                });
            }
            return false;
        }
        self.get_i32(opt)
            .map(|st| st == SRT_KM_S_SECURED)
            .unwrap_or(false)
    }

    pub fn group_type_str(&self) -> &'static str {
        if !self.is_group() {
            return "";
        }
        let gtype = self
            .group_type
            .unwrap_or_else(|| self.get_i32(SRTO_GROUPTYPE).unwrap_or(SRT_GTYPE_UNDEFINED));
        match gtype {
            SRT_GTYPE_BROADCAST => "broadcast",
            SRT_GTYPE_BACKUP => "backup",
            _ => "group",
        }
    }

    pub fn group_data(&self) -> Result<Vec<GroupMemberInfo>, SrtError> {
        if !self.is_group() {
            return Ok(Vec::new());
        }
        let mut buf = [SRT_SOCKGROUPDATA::default(); 16];
        let mut len = buf.len();
        let rc = unsafe { srt_group_data(self.raw, buf.as_mut_ptr(), &mut len) };
        if rc == SRT_ERROR {
            return Err(SrtError::last());
        }
        let mut out = Vec::with_capacity(len.min(buf.len()));
        for item in &buf[..len.min(buf.len())] {
            let peer_ip = from_sockaddr(&item.peeraddr)
                .map(|a| a.ip().to_string())
                .unwrap_or_default();
            out.push(GroupMemberInfo {
                socket_id: item.id,
                token: item.token,
                peer_ip,
                sock_state: item.sockstate,
                member_state: item.memberstate,
                weight: item.weight,
            });
        }
        Ok(out)
    }

    /// Read back actual kernel-effective UDP socket buffers and SRT internal buffers via `srt_getsockflag`.
    /// On Linux, kernel `getsockopt(SO_RCVBUF/SO_SNDBUF)` returns `2 * min(req, sysctl_max)`;
    /// we compare against the Linux sysctl ceiling and normalize to effective single-side bytes so
    /// operators immediately see if host `net.core.rmem_max`/`wmem_max` truncated their 32 MiB setting.
    pub fn inspect_buffers(&self, req_rcv: i32, req_snd: i32) -> SocketBufInspect {
        let target_fd = if self.is_group() {
            self.group_data()
                .ok()
                .and_then(|v| v.first().map(|m| m.socket_id))
                .unwrap_or(self.raw)
        } else {
            self.raw
        };
        inspect_raw_buffers(target_fd, req_rcv, req_snd)
    }

    pub fn bistats(&self, clear: bool, instantaneous: bool) -> Result<SRT_TRACEBSTATS, SrtError> {
        bistats_raw(self.raw, clear, instantaneous)
    }

    pub fn recv_msg(&self, buf: &mut [u8]) -> Result<usize, SrtError> {
        let mut mctrl: SRT_MSGCTRL = unsafe { std::mem::zeroed() };
        unsafe { srt_msgctrl_init(&mut mctrl) };
        let rc = unsafe {
            srt_recvmsg2(
                self.raw,
                buf.as_mut_ptr().cast::<c_char>(),
                buf.len() as c_int,
                &mut mctrl,
            )
        };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(rc as usize)
        }
    }

    pub fn send_msg(&self, payload: &[u8]) -> Result<usize, SrtError> {
        let mut mctrl: SRT_MSGCTRL = unsafe { std::mem::zeroed() };
        unsafe { srt_msgctrl_init(&mut mctrl) };
        let rc = unsafe {
            srt_sendmsg2(
                self.raw,
                payload.as_ptr().cast::<c_char>(),
                payload.len() as c_int,
                &mut mctrl,
            )
        };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(rc as usize)
        }
    }
}

impl Drop for SrtSocket {
    fn drop(&mut self) {
        if self.raw != SRT_INVALID_SOCK {
            unsafe {
                let _ = srt_close(self.raw);
            }
            self.raw = SRT_INVALID_SOCK;
        }
    }
}

pub fn state_raw(raw: SRTSOCKET) -> i32 {
    unsafe { srt_getsockstate(raw) }
}

pub fn recv_msg_raw(raw: SRTSOCKET, buf: &mut [u8]) -> Result<usize, SrtError> {
    let mut mctrl: SRT_MSGCTRL = unsafe { std::mem::zeroed() };
    unsafe { srt_msgctrl_init(&mut mctrl) };
    let rc = unsafe {
        srt_recvmsg2(
            raw,
            buf.as_mut_ptr().cast::<c_char>(),
            buf.len() as c_int,
            &mut mctrl,
        )
    };
    if rc == SRT_ERROR {
        Err(SrtError::last())
    } else {
        Ok(rc as usize)
    }
}

pub fn send_msg_raw(raw: SRTSOCKET, payload: &[u8]) -> Result<usize, SrtError> {
    let mut mctrl: SRT_MSGCTRL = unsafe { std::mem::zeroed() };
    unsafe { srt_msgctrl_init(&mut mctrl) };
    let rc = unsafe {
        srt_sendmsg2(
            raw,
            payload.as_ptr().cast::<c_char>(),
            payload.len() as c_int,
            &mut mctrl,
        )
    };
    if rc == SRT_ERROR {
        Err(SrtError::last())
    } else {
        Ok(rc as usize)
    }
}

pub fn get_raw_i32(raw: SRTSOCKET, opt: c_int) -> Result<i32, SrtError> {
    let mut val: i32 = 0;
    let mut len = std::mem::size_of::<i32>() as c_int;
    let rc = unsafe {
        srt_getsockflag(
            raw,
            opt,
            (&mut val as *mut i32).cast::<c_void>(),
            &mut len,
        )
    };
    if rc == SRT_ERROR {
        Err(SrtError::last())
    } else {
        Ok(val)
    }
}

pub fn bistats_raw(
    raw: SRTSOCKET,
    clear: bool,
    instantaneous: bool,
) -> Result<SRT_TRACEBSTATS, SrtError> {
    let mut perf = SRT_TRACEBSTATS::default();
    let rc = unsafe {
        srt_bistats(
            raw,
            &mut perf,
            if clear { 1 } else { 0 },
            if instantaneous { 1 } else { 0 },
        )
    };
    if rc == SRT_ERROR {
        Err(SrtError::last())
    } else {
        Ok(perf)
    }
}

pub fn inspect_raw_buffers(raw: SRTSOCKET, req_rcv: i32, req_snd: i32) -> SocketBufInspect {
    let raw_udp_rcv = i64::from(get_raw_i32(raw, SRTO_UDP_RCVBUF).unwrap_or(0));
    let raw_udp_snd = i64::from(get_raw_i32(raw, SRTO_UDP_SNDBUF).unwrap_or(0));
    let srt_rcv = i64::from(get_raw_i32(raw, SRTO_RCVBUF).unwrap_or(0));
    let srt_snd = i64::from(get_raw_i32(raw, SRTO_SNDBUF).unwrap_or(0));

    let req_r = i64::from(req_rcv);
    let req_s = i64::from(req_snd);

    let eff_rcv = effective_linux_udp_buf(raw_udp_rcv, req_r, "/proc/sys/net/core/rmem_max");
    let eff_snd = effective_linux_udp_buf(raw_udp_snd, req_s, "/proc/sys/net/core/wmem_max");

    SocketBufInspect {
        udp_rcv_req: req_r,
        udp_rcv_eff: eff_rcv,
        udp_snd_req: req_s,
        udp_snd_eff: eff_snd,
        srt_rcv_eff: srt_rcv,
        srt_snd_eff: srt_snd,
        rcv_capped: eff_rcv > 0 && eff_rcv < req_r,
        snd_capped: eff_snd > 0 && eff_snd < req_s,
    }
}

fn effective_linux_udp_buf(raw_getsockopt: i64, requested: i64, sysctl_path: &str) -> i64 {
    let kernel_cap = std::fs::read_to_string(sysctl_path)
        .ok()
        .and_then(|s| s.trim().parse::<i64>().ok());

    // On Linux, getsockopt(SO_RCVBUF/SO_SNDBUF) reports 2 * min(requested, sysctl_max).
    // libsrt also caches the configured value before bind or reads getsockopt after bind.
    let mut eff = if raw_getsockopt <= 0 {
        0
    } else if let Some(cap) = kernel_cap {
        let clamped_req = requested.min(cap);
        if raw_getsockopt >= clamped_req * 2 - 4096 {
            // Linux doubled value -> divide by 2 for single-side effective allowance.
            (raw_getsockopt / 2).min(cap)
        } else {
            raw_getsockopt.min(cap)
        }
    } else {
        raw_getsockopt
    };

    if eff > requested && requested > 0 {
        eff = requested;
    }
    eff
}

/// Create a live SRT listener bound to `addr`.
pub fn create_live_listener(addr: SocketAddr, opts: &SocketOpts) -> Result<SrtSocket, SrtError> {
    let sock = SrtSocket::new_single()?;
    sock.apply_common_live_opts(opts, true)?;
    sock.bind(addr)?;
    sock.listen(4)?;
    Ok(sock)
}

/// Connect an SRT Caller (single or native `SRT_GROUP` Bonding Caller).
pub fn connect_live_caller(
    targets: &[SocketAddr],
    bonding_mode: BondingMode,
    opts: &SocketOpts,
) -> Result<SrtSocket, SrtError> {
    assert!(!targets.is_empty());

    let use_group = match bonding_mode {
        BondingMode::None => false,
        BondingMode::Broadcast | BondingMode::Backup => true,
        BondingMode::Auto => targets.len() > 1,
    };

    if !use_group {
        let sock = SrtSocket::new_single()?;
        sock.apply_common_live_opts(opts, false)?;
        sock.set_i32(SRTO_CONNTIMEO, 3000)?;
        sock.connect(targets[0])?;
        sock.set_io_timeouts(opts.rcv_timeout_ms, opts.snd_timeout_ms);
        return Ok(sock);
    }

    let gtype = match bonding_mode {
        BondingMode::Backup => SRT_GTYPE_BACKUP,
        _ => SRT_GTYPE_BROADCAST,
    };
    let group = SrtSocket::new_group(gtype)?;
    // Apply group-level options before connect_group.
    group.set_i32(SRTO_TRANSTYPE, SRTT_LIVE)?;
    group.set_bool(SRTO_MESSAGEAPI, true)?;
    group.set_bool(SRTO_TSBPDMODE, true)?;
    group.set_bool(SRTO_TLPKTDROP, true)?;
    group.set_i32(SRTO_RCVLATENCY, opts.latency_ms)?;
    group.set_i32(SRTO_PEERLATENCY, opts.latency_ms)?;
    group.set_i32(SRTO_CONNTIMEO, 3000)?;
    group.set_i32(SRTO_RCVBUF, opts.rcvbuf_bytes)?;
    group.set_i32(SRTO_SNDBUF, opts.sndbuf_bytes)?;
    group.set_i32(SRTO_UDP_RCVBUF, opts.rcvbuf_bytes)?;
    group.set_i32(SRTO_UDP_SNDBUF, opts.sndbuf_bytes)?;
    if let Some(ref pass) = opts.passphrase {
        group.set_str(SRTO_PASSPHRASE, pass)?;
        group.set_i32(SRTO_PBKEYLEN, opts.pbkeylen)?;
    }
    if let Some(ref sid) = opts.streamid {
        group.set_str(SRTO_STREAMID, sid)?;
    }

    // Build per-member endpoint configs with optional weight (for Backup mode, descending priority).
    let mut cfgs: Vec<SRT_SOCKGROUPCONFIG> = Vec::with_capacity(targets.len());
    let mut opt_handles: Vec<*mut SRT_SOCKOPT_CONFIG> = Vec::with_capacity(targets.len());

    for (idx, addr) in targets.iter().enumerate() {
        let (storage, len) = to_sockaddr(*addr);
        let mut ep = unsafe {
            srt_prepare_endpoint(
                std::ptr::null(),
                (&storage as *const sockaddr_storage).cast(),
                len,
            )
        };
        ep.weight = (targets.len() - idx) as u16;
        let mcfg = unsafe { srt_create_config() };
        if !mcfg.is_null() {
            unsafe {
                let lat = opts.latency_ms;
                let _ = srt_config_add(
                    mcfg,
                    SRTO_PEERLATENCY,
                    (&lat as *const i32).cast::<c_void>(),
                    std::mem::size_of::<i32>() as c_int,
                );
            }
            ep.config = mcfg;
            opt_handles.push(mcfg);
        }
        cfgs.push(ep);
    }

    let rc = unsafe { srt_connect_group(group.raw(), cfgs.as_mut_ptr(), cfgs.len() as c_int) };

    for handle in opt_handles {
        unsafe { srt_delete_config(handle) };
    }

    if rc == SRT_ERROR {
        return Err(SrtError::last());
    }
    group.set_io_timeouts(opts.rcv_timeout_ms, opts.snd_timeout_ms);
    Ok(group)
}

/// RAII wrapper around `srt_epoll`.
pub struct SrtEpoll {
    eid: c_int,
}

impl SrtEpoll {
    pub fn new() -> Result<Self, SrtError> {
        ensure_srt_started();
        let eid = unsafe { srt_epoll_create() };
        if eid < 0 {
            return Err(SrtError::last());
        }
        unsafe {
            srt_epoll_set(eid, SRT_EPOLL_ENABLE_EMPTY);
        }
        Ok(Self { eid })
    }

    pub fn add(&self, sock: &SrtSocket, events: c_int) -> Result<(), SrtError> {
        let rc = unsafe { srt_epoll_add_usock(self.eid, sock.raw(), &events) };
        if rc == SRT_ERROR {
            Err(SrtError::last())
        } else {
            Ok(())
        }
    }

    pub fn wait(&self, timeout_ms: i64) -> Result<Vec<SRT_EPOLL_EVENT>, SrtError> {
        let mut out = [SRT_EPOLL_EVENT::default(); 8];
        let rc = unsafe { srt_epoll_uwait(self.eid, out.as_mut_ptr(), out.len() as c_int, timeout_ms) };
        if rc < 0 {
            return Err(SrtError::last());
        }
        Ok(out[..(rc as usize)].to_vec())
    }
}

impl Drop for SrtEpoll {
    fn drop(&mut self) {
        if self.eid >= 0 {
            unsafe {
                let _ = srt_epoll_release(self.eid);
            }
            self.eid = -1;
        }
    }
}

pub fn to_sockaddr(addr: SocketAddr) -> (sockaddr_storage, c_int) {
    let mut storage: sockaddr_storage = unsafe { std::mem::zeroed() };
    match addr {
        SocketAddr::V4(v4) => {
            let sin = sockaddr_in {
                sin_family: libc::AF_INET as libc::sa_family_t,
                sin_port: v4.port().to_be(),
                sin_addr: libc::in_addr {
                    s_addr: u32::from(*v4.ip()).to_be(),
                },
                sin_zero: [0; 8],
            };
            unsafe {
                std::ptr::write((&mut storage as *mut sockaddr_storage).cast(), sin);
            }
            (storage, std::mem::size_of::<sockaddr_in>() as c_int)
        }
        SocketAddr::V6(v6) => {
            let sin6 = sockaddr_in6 {
                sin6_family: libc::AF_INET6 as libc::sa_family_t,
                sin6_port: v6.port().to_be(),
                sin6_flowinfo: v6.flowinfo(),
                sin6_addr: libc::in6_addr {
                    s6_addr: v6.ip().octets(),
                },
                sin6_scope_id: v6.scope_id(),
            };
            unsafe {
                std::ptr::write((&mut storage as *mut sockaddr_storage).cast(), sin6);
            }
            (storage, std::mem::size_of::<sockaddr_in6>() as c_int)
        }
    }
}

pub fn from_sockaddr(storage: &sockaddr_storage) -> Option<SocketAddr> {
    match i32::from(storage.ss_family) {
        libc::AF_INET => {
            let sin: sockaddr_in =
                unsafe { std::ptr::read((storage as *const sockaddr_storage).cast()) };
            let ip = Ipv4Addr::from(u32::from_be(sin.sin_addr.s_addr));
            let port = u16::from_be(sin.sin_port);
            Some(SocketAddr::V4(SocketAddrV4::new(ip, port)))
        }
        libc::AF_INET6 => {
            let sin6: sockaddr_in6 =
                unsafe { std::ptr::read((storage as *const sockaddr_storage).cast()) };
            let ip = Ipv6Addr::from(sin6.sin6_addr.s6_addr);
            let port = u16::from_be(sin6.sin6_port);
            Some(SocketAddr::V6(SocketAddrV6::new(
                ip,
                port,
                sin6.sin6_flowinfo,
                sin6.sin6_scope_id,
            )))
        }
        _ => None,
    }
}

#[allow(dead_code)]
pub fn is_loopback_ip(ip_str: &str) -> bool {
    ip_str
        .parse::<IpAddr>()
        .map(|ip| ip.is_loopback())
        .unwrap_or(false)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn socket_buffer_inspection_reads_real_kernel_ceiling() {
        let opts = SocketOpts {
            rcvbuf_bytes: 33_554_432,
            sndbuf_bytes: 33_554_432,
            latency_ms: 120,
            pbkeylen: 16,
            allow_group_connect: true,
            ..Default::default()
        };
        let ln = create_live_listener("127.0.0.1:0".parse().unwrap(), &opts)
            .expect("create listener");
        let insp = ln.inspect_buffers(opts.rcvbuf_bytes, opts.sndbuf_bytes);
        assert!(insp.udp_rcv_eff > 0, "expected positive udp_rcv_eff");
        assert!(insp.udp_snd_eff > 0, "expected positive udp_snd_eff");

        if let Ok(rmem_max_str) = std::fs::read_to_string("/proc/sys/net/core/rmem_max") {
            if let Ok(rmem_max) = rmem_max_str.trim().parse::<i64>() {
                if rmem_max < i64::from(opts.rcvbuf_bytes) {
                    assert!(
                        insp.rcv_capped,
                        "expected rcv_capped=true when rmem_max={rmem_max} < req={} (eff={})",
                        opts.rcvbuf_bytes, insp.udp_rcv_eff
                    );
                } else {
                    assert!(!insp.rcv_capped);
                }
            }
        }
    }
}
