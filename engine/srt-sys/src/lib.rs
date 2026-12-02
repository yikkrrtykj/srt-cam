#![allow(non_camel_case_types, non_snake_case, dead_code)]

use libc::{c_char, c_double, c_int, c_void, size_t, sockaddr, sockaddr_storage};

pub type SRTSOCKET = i32;
pub type SYSSOCKET = c_int;

pub const SRT_INVALID_SOCK: SRTSOCKET = -1;
pub const SRT_ERROR: c_int = -1;
pub const SRTGROUP_MASK: i32 = 1 << 30;

pub const SRT_LIVE_DEF_PLSIZE: c_int = 1316;
pub const SRT_LIVE_MAX_PLSIZE: c_int = 1456;

// SRT_SOCKSTATUS
pub const SRTS_INIT: c_int = 1;
pub const SRTS_OPENED: c_int = 2;
pub const SRTS_LISTENING: c_int = 3;
pub const SRTS_CONNECTING: c_int = 4;
pub const SRTS_CONNECTED: c_int = 5;
pub const SRTS_BROKEN: c_int = 6;
pub const SRTS_CLOSING: c_int = 7;
pub const SRTS_CLOSED: c_int = 8;
pub const SRTS_NONEXIST: c_int = 9;

// SRT_TRANSTYPE
pub const SRTT_LIVE: c_int = 0;
pub const SRTT_FILE: c_int = 1;
pub const SRTT_INVALID: c_int = 2;

// SRT_SOCKOPT (exact enum values from Haivision libsrt 1.5.4 <srt/srt.h>)
pub const SRTO_MSS: c_int = 0;
pub const SRTO_SNDSYN: c_int = 1;
pub const SRTO_RCVSYN: c_int = 2;
pub const SRTO_ISN: c_int = 3;
pub const SRTO_FC: c_int = 4;
pub const SRTO_SNDBUF: c_int = 5;
pub const SRTO_RCVBUF: c_int = 6;
pub const SRTO_LINGER: c_int = 7;
pub const SRTO_UDP_SNDBUF: c_int = 8;
pub const SRTO_UDP_RCVBUF: c_int = 9;
pub const SRTO_RENDEZVOUS: c_int = 12;
pub const SRTO_SNDTIMEO: c_int = 13;
pub const SRTO_RCVTIMEO: c_int = 14;
pub const SRTO_REUSEADDR: c_int = 15;
pub const SRTO_MAXBW: c_int = 16;
pub const SRTO_STATE: c_int = 17;
pub const SRTO_EVENT: c_int = 18;
pub const SRTO_SNDDATA: c_int = 19;
pub const SRTO_RCVDATA: c_int = 20;
pub const SRTO_SENDER: c_int = 21;
pub const SRTO_TSBPDMODE: c_int = 22;
pub const SRTO_LATENCY: c_int = 23;
pub const SRTO_INPUTBW: c_int = 24;
pub const SRTO_OHEADBW: c_int = 25;
pub const SRTO_PASSPHRASE: c_int = 26;
pub const SRTO_PBKEYLEN: c_int = 27;
pub const SRTO_KMSTATE: c_int = 28;
pub const SRTO_IPTTL: c_int = 29;
pub const SRTO_IPTOS: c_int = 30;
pub const SRTO_TLPKTDROP: c_int = 31;
pub const SRTO_SNDDROPDELAY: c_int = 32;
pub const SRTO_NAKREPORT: c_int = 33;
pub const SRTO_VERSION: c_int = 34;
pub const SRTO_PEERVERSION: c_int = 35;
pub const SRTO_CONNTIMEO: c_int = 36;
pub const SRTO_DRIFTTRACER: c_int = 37;
pub const SRTO_MININPUTBW: c_int = 38;
pub const SRTO_SNDKMSTATE: c_int = 40;
pub const SRTO_RCVKMSTATE: c_int = 41;
pub const SRTO_LOSSMAXTTL: c_int = 42;
pub const SRTO_RCVLATENCY: c_int = 43;
pub const SRTO_PEERLATENCY: c_int = 44;
pub const SRTO_MINVERSION: c_int = 45;
pub const SRTO_STREAMID: c_int = 46;
pub const SRTO_CONGESTION: c_int = 47;
pub const SRTO_MESSAGEAPI: c_int = 48;
pub const SRTO_PAYLOADSIZE: c_int = 49;
pub const SRTO_TRANSTYPE: c_int = 50;
pub const SRTO_KMREFRESHRATE: c_int = 51;
pub const SRTO_KMPREANNOUNCE: c_int = 52;
pub const SRTO_ENFORCEDENCRYPTION: c_int = 53;
pub const SRTO_IPV6ONLY: c_int = 54;
pub const SRTO_PEERIDLETIMEO: c_int = 55;
pub const SRTO_BINDTODEVICE: c_int = 56;
pub const SRTO_GROUPCONNECT: c_int = 57;
pub const SRTO_GROUPMINSTABLETIMEO: c_int = 58;
pub const SRTO_GROUPTYPE: c_int = 59;
pub const SRTO_PACKETFILTER: c_int = 60;
pub const SRTO_RETRANSMITALGO: c_int = 61;

// SRT_KM_STATE
pub const SRT_KM_S_UNSECURED: c_int = 0;
pub const SRT_KM_S_SECURING: c_int = 1;
pub const SRT_KM_S_SECURED: c_int = 2;
pub const SRT_KM_S_NOSECRET: c_int = 3;
pub const SRT_KM_S_BADSECRET: c_int = 4;

// SRT_EPOLL_OPT
pub const SRT_EPOLL_IN: c_int = 0x1;
pub const SRT_EPOLL_OUT: c_int = 0x4;
pub const SRT_EPOLL_ERR: c_int = 0x8;
pub const SRT_EPOLL_UPDATE: c_int = 0x10;
pub const SRT_EPOLL_ENABLE_EMPTY: i32 = 1;

// SRT_ERRNO
pub const SRT_SUCCESS: c_int = 0;
pub const SRT_ECONNSETUP: c_int = 1000;
pub const SRT_ENOSERVER: c_int = 1001;
pub const SRT_ECONNREJ: c_int = 1002;
pub const SRT_ESCLOSED: c_int = 1005;
pub const SRT_ECONNFAIL: c_int = 2000;
pub const SRT_ECONNLOST: c_int = 2001;
pub const SRT_ENOCONN: c_int = 2002;
pub const SRT_EINVSOCK: c_int = 5004;
pub const SRT_EASYNCSND: c_int = 6001;
pub const SRT_EASYNCRCV: c_int = 6002;
pub const SRT_ETIMEOUT: c_int = 6003;
pub const SRT_ECONGEST: c_int = 6004;

// SRT_GROUP_TYPE
pub const SRT_GTYPE_UNDEFINED: c_int = 0;
pub const SRT_GTYPE_BROADCAST: c_int = 1;
pub const SRT_GTYPE_BACKUP: c_int = 2;

// SRT_MEMBERSTATUS
pub const SRT_GST_PENDING: c_int = 0;
pub const SRT_GST_IDLE: c_int = 1;
pub const SRT_GST_RUNNING: c_int = 2;
pub const SRT_GST_BROKEN: c_int = 3;

// syslog levels for srt_setloglevel
pub const SRT_LOG_CRIT: c_int = 2;
pub const SRT_LOG_ERR: c_int = 3;
pub const SRT_LOG_WARNING: c_int = 4;
pub const SRT_LOG_NOTICE: c_int = 5;
pub const SRT_LOG_INFO: c_int = 6;

#[repr(C)]
#[derive(Clone, Copy)]
pub struct SRT_TRACEBSTATS {
    // global measurements
    pub msTimeStamp: i64,
    pub pktSentTotal: i64,
    pub pktRecvTotal: i64,
    pub pktSndLossTotal: c_int,
    pub pktRcvLossTotal: c_int,
    pub pktRetransTotal: c_int,
    pub pktSentACKTotal: c_int,
    pub pktRecvACKTotal: c_int,
    pub pktSentNAKTotal: c_int,
    pub pktRecvNAKTotal: c_int,
    pub usSndDurationTotal: i64,
    pub pktSndDropTotal: c_int,
    pub pktRcvDropTotal: c_int,
    pub pktRcvUndecryptTotal: c_int,
    pub byteSentTotal: u64,
    pub byteRecvTotal: u64,
    pub byteRcvLossTotal: u64,
    pub byteRetransTotal: u64,
    pub byteSndDropTotal: u64,
    pub byteRcvDropTotal: u64,
    pub byteRcvUndecryptTotal: u64,

    // local measurements
    pub pktSent: i64,
    pub pktRecv: i64,
    pub pktSndLoss: c_int,
    pub pktRcvLoss: c_int,
    pub pktRetrans: c_int,
    pub pktRcvRetrans: c_int,
    pub pktSentACK: c_int,
    pub pktRecvACK: c_int,
    pub pktSentNAK: c_int,
    pub pktRecvNAK: c_int,
    pub mbpsSendRate: c_double,
    pub mbpsRecvRate: c_double,
    pub usSndDuration: i64,
    pub pktReorderDistance: c_int,
    pub pktRcvAvgBelatedTime: c_double,
    pub pktRcvBelated: i64,
    pub pktSndDrop: c_int,
    pub pktRcvDrop: c_int,
    pub pktRcvUndecrypt: c_int,
    pub byteSent: u64,
    pub byteRecv: u64,
    pub byteRcvLoss: u64,
    pub byteRetrans: u64,
    pub byteSndDrop: u64,
    pub byteRcvDrop: u64,
    pub byteRcvUndecrypt: u64,

    // instant measurements
    pub usPktSndPeriod: c_double,
    pub pktFlowWindow: c_int,
    pub pktCongestionWindow: c_int,
    pub pktFlightSize: c_int,
    pub msRTT: c_double,
    pub mbpsBandwidth: c_double,
    pub byteAvailSndBuf: c_int,
    pub byteAvailRcvBuf: c_int,
    pub mbpsMaxBW: c_double,
    pub byteMSS: c_int,

    pub pktSndBuf: c_int,
    pub byteSndBuf: c_int,
    pub msSndBuf: c_int,
    pub msSndTsbPdDelay: c_int,

    pub pktRcvBuf: c_int,
    pub byteRcvBuf: c_int,
    pub msRcvBuf: c_int,
    pub msRcvTsbPdDelay: c_int,

    pub pktSndFilterExtraTotal: c_int,
    pub pktRcvFilterExtraTotal: c_int,
    pub pktRcvFilterSupplyTotal: c_int,
    pub pktRcvFilterLossTotal: c_int,

    pub pktSndFilterExtra: c_int,
    pub pktRcvFilterExtra: c_int,
    pub pktRcvFilterSupply: c_int,
    pub pktRcvFilterLoss: c_int,
    pub pktReorderTolerance: c_int,

    // New stats in 1.5.0
    pub pktSentUniqueTotal: i64,
    pub pktRecvUniqueTotal: i64,
    pub byteSentUniqueTotal: u64,
    pub byteRecvUniqueTotal: u64,

    pub pktSentUnique: i64,
    pub pktRecvUnique: i64,
    pub byteSentUnique: u64,
    pub byteRecvUnique: u64,
}

impl Default for SRT_TRACEBSTATS {
    fn default() -> Self {
        // SAFETY: SRT_TRACEBSTATS is a pure POD C struct.
        unsafe { std::mem::zeroed() }
    }
}

#[repr(C)]
#[derive(Clone, Copy)]
pub struct SRT_SOCKGROUPDATA {
    pub id: SRTSOCKET,
    pub peeraddr: sockaddr_storage,
    pub sockstate: c_int,
    pub weight: u16,
    pub memberstate: c_int,
    pub result: c_int,
    pub token: c_int,
}

impl Default for SRT_SOCKGROUPDATA {
    fn default() -> Self {
        unsafe { std::mem::zeroed() }
    }
}

#[repr(C)]
pub struct SRT_SOCKOPT_CONFIG {
    _private: [u8; 0],
}

#[repr(C)]
#[derive(Clone, Copy)]
pub struct SRT_SOCKGROUPCONFIG {
    pub id: SRTSOCKET,
    pub srcaddr: sockaddr_storage,
    pub peeraddr: sockaddr_storage,
    pub weight: u16,
    pub config: *mut SRT_SOCKOPT_CONFIG,
    pub errorcode: c_int,
    pub token: c_int,
}

#[repr(C)]
#[derive(Clone, Copy)]
pub struct SRT_MSGCTRL {
    pub flags: c_int,
    pub msgttl: c_int,
    pub inorder: c_int,
    pub boundary: c_int,
    pub srctime: i64,
    pub pktseq: i32,
    pub msgno: i32,
    pub grpdata: *mut SRT_SOCKGROUPDATA,
    pub grpdata_size: size_t,
}

#[repr(C)]
#[derive(Clone, Copy, Default)]
pub struct SRT_EPOLL_EVENT {
    pub fd: SRTSOCKET,
    pub events: c_int,
}

extern "C" {
    pub fn srt_startup() -> c_int;
    pub fn srt_cleanup() -> c_int;
    pub fn srt_getversion() -> u32;
    pub fn srt_setloglevel(ll: c_int);

    pub fn srt_create_socket() -> SRTSOCKET;
    pub fn srt_bind(u: SRTSOCKET, name: *const sockaddr, namelen: c_int) -> c_int;
    pub fn srt_listen(u: SRTSOCKET, backlog: c_int) -> c_int;
    pub fn srt_accept(u: SRTSOCKET, addr: *mut sockaddr, addrlen: *mut c_int) -> SRTSOCKET;
    pub fn srt_connect(u: SRTSOCKET, name: *const sockaddr, namelen: c_int) -> c_int;
    pub fn srt_close(u: SRTSOCKET) -> c_int;

    pub fn srt_getpeername(u: SRTSOCKET, name: *mut sockaddr, namelen: *mut c_int) -> c_int;
    pub fn srt_getsockname(u: SRTSOCKET, name: *mut sockaddr, namelen: *mut c_int) -> c_int;
    pub fn srt_getsockflag(
        u: SRTSOCKET,
        opt: c_int,
        optval: *mut c_void,
        optlen: *mut c_int,
    ) -> c_int;
    pub fn srt_setsockflag(
        u: SRTSOCKET,
        opt: c_int,
        optval: *const c_void,
        optlen: c_int,
    ) -> c_int;
    pub fn srt_getsockstate(u: SRTSOCKET) -> c_int;

    pub fn srt_msgctrl_init(mctrl: *mut SRT_MSGCTRL);
    pub fn srt_sendmsg2(
        u: SRTSOCKET,
        buf: *const c_char,
        len: c_int,
        mctrl: *mut SRT_MSGCTRL,
    ) -> c_int;
    pub fn srt_recvmsg2(
        u: SRTSOCKET,
        buf: *mut c_char,
        len: c_int,
        mctrl: *mut SRT_MSGCTRL,
    ) -> c_int;

    pub fn srt_bistats(
        u: SRTSOCKET,
        perf: *mut SRT_TRACEBSTATS,
        clear: c_int,
        instantaneous: c_int,
    ) -> c_int;

    pub fn srt_getlasterror_str() -> *const c_char;
    pub fn srt_getlasterror(errno_loc: *mut c_int) -> c_int;
    pub fn srt_clearlasterror();

    pub fn srt_epoll_create() -> c_int;
    pub fn srt_epoll_add_usock(eid: c_int, u: SRTSOCKET, events: *const c_int) -> c_int;
    pub fn srt_epoll_remove_usock(eid: c_int, u: SRTSOCKET) -> c_int;
    pub fn srt_epoll_uwait(
        eid: c_int,
        fdsSet: *mut SRT_EPOLL_EVENT,
        fdsSize: c_int,
        msTimeOut: i64,
    ) -> c_int;
    pub fn srt_epoll_set(eid: c_int, flags: i32) -> i32;
    pub fn srt_epoll_release(eid: c_int) -> c_int;

    // Native SRT Bonding (ENABLE_BONDING=ON)
    pub fn srt_create_group(gtype: c_int) -> SRTSOCKET;
    pub fn srt_groupof(socket: SRTSOCKET) -> SRTSOCKET;
    pub fn srt_group_data(
        socketgroup: SRTSOCKET,
        output: *mut SRT_SOCKGROUPDATA,
        inoutlen: *mut size_t,
    ) -> c_int;
    pub fn srt_create_config() -> *mut SRT_SOCKOPT_CONFIG;
    pub fn srt_delete_config(config: *mut SRT_SOCKOPT_CONFIG);
    pub fn srt_config_add(
        config: *mut SRT_SOCKOPT_CONFIG,
        option: c_int,
        contents: *const c_void,
        len: c_int,
    ) -> c_int;
    pub fn srt_prepare_endpoint(
        src: *const sockaddr,
        adr: *const sockaddr,
        namelen: c_int,
    ) -> SRT_SOCKGROUPCONFIG;
    pub fn srt_connect_group(
        group: SRTSOCKET,
        name: *mut SRT_SOCKGROUPCONFIG,
        arraysize: c_int,
    ) -> c_int;
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::mem::{offset_of, size_of};

    extern "C" {
        fn srt_abi_sizeof_tracebstats() -> size_t;
        fn srt_abi_sizeof_msgctrl() -> size_t;
        fn srt_abi_sizeof_sockgroupdata() -> size_t;
        fn srt_abi_sizeof_sockgroupconfig() -> size_t;
        fn srt_abi_offsetof_msRTT() -> size_t;
        fn srt_abi_offsetof_pktRcvRetrans() -> size_t;
        fn srt_abi_offsetof_msRcvTsbPdDelay() -> size_t;
        fn srt_abi_offsetof_byteRecvUniqueTotal() -> size_t;
        fn srt_abi_offsetof_byteRecvUnique() -> size_t;
        fn srt_abi_offsetof_groupdata_memberstate() -> size_t;
        fn srt_abi_offsetof_groupconfig_config() -> size_t;
    }

    #[test]
    fn abi_layout_matches_installed_libsrt_headers() {
        unsafe {
            assert_eq!(size_of::<SRT_TRACEBSTATS>(), srt_abi_sizeof_tracebstats());
            assert_eq!(size_of::<SRT_MSGCTRL>(), srt_abi_sizeof_msgctrl());
            assert_eq!(
                size_of::<SRT_SOCKGROUPDATA>(),
                srt_abi_sizeof_sockgroupdata()
            );
            assert_eq!(
                size_of::<SRT_SOCKGROUPCONFIG>(),
                srt_abi_sizeof_sockgroupconfig()
            );

            assert_eq!(offset_of!(SRT_TRACEBSTATS, msRTT), srt_abi_offsetof_msRTT());
            assert_eq!(
                offset_of!(SRT_TRACEBSTATS, pktRcvRetrans),
                srt_abi_offsetof_pktRcvRetrans()
            );
            assert_eq!(
                offset_of!(SRT_TRACEBSTATS, msRcvTsbPdDelay),
                srt_abi_offsetof_msRcvTsbPdDelay()
            );
            assert_eq!(
                offset_of!(SRT_TRACEBSTATS, byteRecvUniqueTotal),
                srt_abi_offsetof_byteRecvUniqueTotal()
            );
            assert_eq!(
                offset_of!(SRT_TRACEBSTATS, byteRecvUnique),
                srt_abi_offsetof_byteRecvUnique()
            );
            assert_eq!(
                offset_of!(SRT_SOCKGROUPDATA, memberstate),
                srt_abi_offsetof_groupdata_memberstate()
            );
            assert_eq!(
                offset_of!(SRT_SOCKGROUPCONFIG, config),
                srt_abi_offsetof_groupconfig_config()
            );
        }
    }

    #[test]
    fn runtime_startup_version_and_bonding_group() {
        unsafe {
            assert_eq!(srt_startup(), 0);
            let ver = srt_getversion();
            assert!(ver >= 0x010500, "expected libsrt >= 1.5.0, got {ver:#x}");
            let grp = srt_create_group(SRT_GTYPE_BROADCAST);
            assert_ne!(
                grp, SRT_INVALID_SOCK,
                "expected libsrt compiled with -DENABLE_BONDING=ON"
            );
            assert_ne!(grp & SRTGROUP_MASK, 0);
            assert_eq!(srt_close(grp), 0);
        }
    }
}
