use std::ffi::CStr;
use std::fmt;
use std::net::{Ipv4Addr, Ipv6Addr, SocketAddr, SocketAddrV4, SocketAddrV6};
use std::sync::Once;

use libc::{c_char, c_int, c_void, sockaddr_in, sockaddr_in6, sockaddr_storage};
use srt_sys::*;

use crate::config::BondingMode;

static SRT_INIT: Once = Once::new();

/// Initialize Haivision libsrt once per process.
pub fn ensure_srt_started() {
    SRT_INIT.call_once(|| unsafe {
        let rc = srt_startup();
        assert!(rc >= 0, "srt_startup failed with rc={rc}");
        srt_setloglevel(SRT_LOG_CRIT);
    });
}

/// Tear down libsrt cleanly right before process exit (after all engine handles stopped).
pub fn cleanup_srt() {
    unsafe {
        let _ = srt_cleanup();
    }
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

#[inline]
fn check_rc(rc: c_int) -> Result<(), SrtError> {
    if rc == SRT_ERROR {
        Err(SrtError::last())
    } else {
        Ok(())
    }
}

#[derive(Debug, Clone, Copy, Default)]
pub struct SocketBufInspect {
    pub udp_rcv_req: i64,
    pub udp_rcv_eff: i64,
    pub udp_snd_req: i64,
    pub udp_snd_eff: i64,
    pub rcv_capped: bool,
    pub snd_capped: bool,
}

#[derive(Debug, Clone)]
pub struct SessionMeta {
    pub raw_fd: SRTSOCKET,
    pub is_group: bool,
    pub bonding_mode: String,
    pub peer_ip: String,
    pub encrypted: bool,
    pub buf_inspect: SocketBufInspect,
}

#[derive(Debug, Clone)]
pub struct GroupMemberInfo {
    pub socket_id: SRTSOCKET,
    pub token: i32,
    pub peer_ip: String,
    pub peer_addr: Option<SocketAddr>,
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
        let group_type = if (raw & SRTGROUP_MASK) != 0 {
            get_raw_i32(raw, SRTO_GROUPTYPE).ok()
        } else {
            None
        };
        Self { raw, group_type }
    }

    #[inline]
    pub fn raw(&self) -> SRTSOCKET {
        self.raw
    }

    #[inline]
    pub fn is_group(&self) -> bool {
        (self.raw & SRTGROUP_MASK) != 0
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
        check_rc(rc)
    }

    pub fn set_bool(&self, opt: c_int, val: bool) -> Result<(), SrtError> {
        self.set_i32(opt, if val { 1 } else { 0 })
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
        check_rc(rc)
    }

    pub fn get_i32(&self, opt: c_int) -> Result<i32, SrtError> {
        get_raw_i32(self.raw, opt)
    }

    fn apply_base_live_opts(&self, opts: &SocketOpts, is_listener: bool) -> Result<(), SrtError> {
        self.set_i32(SRTO_TRANSTYPE, SRTT_LIVE)?;
        self.set_bool(SRTO_MESSAGEAPI, true)?;
        self.set_bool(SRTO_TSBPDMODE, true)?;
        self.set_bool(SRTO_TLPKTDROP, true)?;
        self.set_i32(SRTO_RCVLATENCY, opts.latency_ms)?;
        self.set_i32(SRTO_PEERLATENCY, opts.latency_ms)?;
        self.set_i32(SRTO_RCVBUF, opts.rcvbuf_bytes)?;
        self.set_i32(SRTO_SNDBUF, opts.sndbuf_bytes)?;
        self.set_i32(SRTO_UDP_RCVBUF, opts.rcvbuf_bytes)?;
        self.set_i32(SRTO_UDP_SNDBUF, opts.sndbuf_bytes)?;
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

    pub fn apply_common_live_opts(&self, opts: &SocketOpts, is_listener: bool) -> Result<(), SrtError> {
        self.apply_base_live_opts(opts, is_listener)?;
        self.set_bool(SRTO_NAKREPORT, true)?;
        // Accept/relay up to SRT_LIVE_MAX_PLSIZE (1456B) so >1316B live senders never trigger SRT_ELARGEMSG;
        // 7x188 MPEG-TS frames are still transmitted at exact 1316B.
        self.set_i32(SRTO_PAYLOADSIZE, SRT_LIVE_MAX_PLSIZE)?;
        self.set_i32(SRTO_PEERIDLETIMEO, 5000)?;
        if is_listener {
            self.set_bool(SRTO_REUSEADDR, true)?;
            if opts.allow_group_connect {
                self.set_i32(SRTO_GROUPCONNECT, 1)?;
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
        check_rc(rc)
    }

    pub fn listen(&self, backlog: i32) -> Result<(), SrtError> {
        check_rc(unsafe { srt_listen(self.raw, backlog) })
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
        check_rc(rc)
    }

    fn sockaddr_via(
        &self,
        getter: unsafe extern "C" fn(SRTSOCKET, *mut libc::sockaddr, *mut c_int) -> c_int,
    ) -> Option<SocketAddr> {
        let mut storage: sockaddr_storage = unsafe { std::mem::zeroed() };
        let mut len = std::mem::size_of::<sockaddr_storage>() as c_int;
        let rc = unsafe {
            getter(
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

    pub fn local_addr(&self) -> Option<SocketAddr> {
        self.sockaddr_via(srt_getsockname)
    }

    pub fn peer_addr(&self) -> Option<SocketAddr> {
        self.sockaddr_via(srt_getpeername)
    }

    /// Inspect connected session metadata with at most one `srt_group_data()` FFI call.
    pub fn inspect_session_meta(
        &self,
        is_ingest: bool,
        peer_hint: Option<String>,
        req_rcv: i32,
        req_snd: i32,
    ) -> SessionMeta {
        let raw_fd = self.raw;
        let is_group = self.is_group();
        let bonding_mode = self.group_type_str().to_string();
        let group_members = if is_group {
            self.group_data().ok()
        } else {
            None
        };

        let peer_ip = peer_hint
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| {
                if is_group {
                    group_members
                        .as_deref()
                        .and_then(|members| {
                            members
                                .iter()
                                .find(|m| m.member_state == SRT_GST_RUNNING && !m.peer_ip.is_empty())
                                .or_else(|| members.iter().find(|m| !m.peer_ip.is_empty()))
                                .map(|m| m.peer_ip.clone())
                        })
                        .unwrap_or_default()
                } else {
                    self.peer_addr()
                        .map(|a| a.ip().to_string())
                        .unwrap_or_default()
                }
            });

        let km_opt = if is_ingest {
            SRTO_RCVKMSTATE
        } else {
            SRTO_SNDKMSTATE
        };
        let encrypted = if is_group {
            group_members
                .as_deref()
                .map(|members| {
                    members.iter().any(|m| {
                        get_raw_i32(m.socket_id, km_opt)
                            .map(|st| st == SRT_KM_S_SECURED)
                            .unwrap_or(false)
                    })
                })
                .unwrap_or(false)
        } else {
            self.get_i32(km_opt)
                .map(|st| st == SRT_KM_S_SECURED)
                .unwrap_or(false)
        };

        let target_fd = if is_group {
            group_members
                .as_deref()
                .and_then(|v| v.first().map(|m| m.socket_id))
                .unwrap_or(raw_fd)
        } else {
            raw_fd
        };
        let buf_inspect = inspect_raw_buffers(target_fd, req_rcv, req_snd);

        SessionMeta {
            raw_fd,
            is_group,
            bonding_mode,
            peer_ip,
            encrypted,
            buf_inspect,
        }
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
            let peer_addr = from_sockaddr(&item.peeraddr);
            let peer_ip = peer_addr.map(|a| a.ip().to_string()).unwrap_or_default();
            out.push(GroupMemberInfo {
                socket_id: item.id,
                token: item.token,
                peer_ip,
                peer_addr,
                sock_state: item.sockstate,
                member_state: item.memberstate,
                weight: item.weight,
            });
        }
        Ok(out)
    }

    /// Read back actual kernel-effective UDP socket buffers via `srt_getsockflag`.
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

    pub fn recv_msg(&self, buf: &mut [u8]) -> Result<usize, SrtError> {
        recv_msg_raw(self.raw, buf)
    }

    pub fn send_msg(&self, payload: &[u8]) -> Result<usize, SrtError> {
        send_msg_raw(self.raw, payload)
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

#[inline]
pub fn state_raw(raw: SRTSOCKET) -> i32 {
    unsafe { srt_getsockstate(raw) }
}

#[inline]
pub fn recv_msg_raw(raw: SRTSOCKET, buf: &mut [u8]) -> Result<usize, SrtError> {
    // libsrt accepts NULL mctrl to use default message control, avoiding per-packet init FFI.
    let rc = unsafe {
        srt_recvmsg2(
            raw,
            buf.as_mut_ptr().cast::<c_char>(),
            buf.len() as c_int,
            std::ptr::null_mut(),
        )
    };
    if rc == SRT_ERROR {
        Err(SrtError::last())
    } else {
        Ok(rc as usize)
    }
}

#[inline]
pub fn send_msg_raw(raw: SRTSOCKET, payload: &[u8]) -> Result<usize, SrtError> {
    // libsrt accepts NULL mctrl to use default message control, avoiding per-packet init FFI.
    let rc = unsafe {
        srt_sendmsg2(
            raw,
            payload.as_ptr().cast::<c_char>(),
            payload.len() as c_int,
            std::ptr::null_mut(),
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
    check_rc(rc).map(|()| val)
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
    check_rc(rc).map(|()| perf)
}

pub fn inspect_raw_buffers(raw: SRTSOCKET, req_rcv: i32, req_snd: i32) -> SocketBufInspect {
    let raw_udp_rcv = i64::from(get_raw_i32(raw, SRTO_UDP_RCVBUF).unwrap_or(0));
    let raw_udp_snd = i64::from(get_raw_i32(raw, SRTO_UDP_SNDBUF).unwrap_or(0));

    let req_r = i64::from(req_rcv);
    let req_s = i64::from(req_snd);

    let eff_rcv = effective_linux_udp_buf(raw_udp_rcv, req_r, "/proc/sys/net/core/rmem_max");
    let eff_snd = effective_linux_udp_buf(raw_udp_snd, req_s, "/proc/sys/net/core/wmem_max");

    SocketBufInspect {
        udp_rcv_req: req_r,
        udp_rcv_eff: eff_rcv,
        udp_snd_req: req_s,
        udp_snd_eff: eff_snd,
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

/// Connect an SRT Caller (single or native `SRT_GROUP` Bonding Caller) with default stability timeout.
pub fn connect_live_caller(
    targets: &[SocketAddr],
    bonding_mode: BondingMode,
    opts: &SocketOpts,
) -> Result<SrtSocket, SrtError> {
    let min_stable = (opts.latency_ms / 2).clamp(60, 2000);
    connect_live_caller_with_stable(targets, bonding_mode, opts, min_stable)
}

/// Connect an SRT Caller (single or native `SRT_GROUP` Bonding Caller) with explicit `SRTO_GROUPMINSTABLETIMEO`.
pub fn connect_live_caller_with_stable(
    targets: &[SocketAddr],
    bonding_mode: BondingMode,
    opts: &SocketOpts,
    group_min_stable_ms: i32,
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
    group.apply_base_live_opts(opts, false)?;
    group.set_i32(SRTO_PAYLOADSIZE, SRT_LIVE_MAX_PLSIZE)?;
    group.set_i32(SRTO_GROUPMINSTABLETIMEO, group_min_stable_ms.clamp(60, 2000))?;
    group.set_i32(SRTO_CONNTIMEO, 3000)?;

    connect_targets_into_group(group.raw(), targets, opts, None)?;
    group.set_io_timeouts(opts.rcv_timeout_ms, opts.snd_timeout_ms);
    Ok(group)
}

/// Re-dial missing `(addr, weight)` targets into an already-connected `SRT_GROUP` caller socket.
pub fn connect_missing_group_members(
    group_fd: SRTSOCKET,
    targets: &[(SocketAddr, u16)],
    opts: &SocketOpts,
) -> Result<(), SrtError> {
    if targets.is_empty() {
        return Ok(());
    }
    let addrs: Vec<SocketAddr> = targets.iter().map(|(a, _)| *a).collect();
    let weights: Vec<u16> = targets.iter().map(|(_, w)| *w).collect();
    connect_targets_into_group(group_fd, &addrs, opts, Some(&weights))
}

fn connect_targets_into_group(
    group_fd: SRTSOCKET,
    targets: &[SocketAddr],
    opts: &SocketOpts,
    explicit_weights: Option<&[u16]>,
) -> Result<(), SrtError> {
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
        ep.weight = explicit_weights
            .and_then(|ws| ws.get(idx).copied())
            .unwrap_or((targets.len() - idx) as u16);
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

    let rc = unsafe { srt_connect_group(group_fd, cfgs.as_mut_ptr(), cfgs.len() as c_int) };

    for handle in opt_handles {
        unsafe { srt_delete_config(handle) };
    }

    check_rc(rc)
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
        check_rc(unsafe { srt_epoll_add_usock(self.eid, sock.raw(), &events) })
    }

    pub fn wait_ready(&self, timeout_ms: i64) -> Result<bool, SrtError> {
        let mut out = [SRT_EPOLL_EVENT::default(); 8];
        let rc = unsafe { srt_epoll_uwait(self.eid, out.as_mut_ptr(), out.len() as c_int, timeout_ms) };
        if rc < 0 {
            return Err(SrtError::last());
        }
        Ok(rc > 0)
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
