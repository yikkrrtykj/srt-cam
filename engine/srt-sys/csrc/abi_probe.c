#include <stddef.h>
#include <stdint.h>
#include <srt/srt.h>

size_t srt_abi_sizeof_tracebstats(void) {
    return sizeof(SRT_TRACEBSTATS);
}

size_t srt_abi_sizeof_msgctrl(void) {
    return sizeof(SRT_MSGCTRL);
}

size_t srt_abi_sizeof_sockgroupdata(void) {
    return sizeof(SRT_SOCKGROUPDATA);
}

size_t srt_abi_sizeof_sockgroupconfig(void) {
    return sizeof(SRT_SOCKGROUPCONFIG);
}

size_t srt_abi_offsetof_msRTT(void) {
    return offsetof(SRT_TRACEBSTATS, msRTT);
}

size_t srt_abi_offsetof_pktRcvRetrans(void) {
    return offsetof(SRT_TRACEBSTATS, pktRcvRetrans);
}

size_t srt_abi_offsetof_msRcvTsbPdDelay(void) {
    return offsetof(SRT_TRACEBSTATS, msRcvTsbPdDelay);
}

size_t srt_abi_offsetof_byteRecvUniqueTotal(void) {
    return offsetof(SRT_TRACEBSTATS, byteRecvUniqueTotal);
}

size_t srt_abi_offsetof_byteRecvUnique(void) {
    return offsetof(SRT_TRACEBSTATS, byteRecvUnique);
}

size_t srt_abi_offsetof_groupdata_memberstate(void) {
    return offsetof(SRT_SOCKGROUPDATA, memberstate);
}

size_t srt_abi_offsetof_groupconfig_config(void) {
    return offsetof(SRT_SOCKGROUPCONFIG, config);
}
