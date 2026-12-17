import type { ChannelSample, TimelineLegEvidence, TSContinuitySample } from "../types";

export type TSNumericKey = keyof Omit<TSContinuitySample, "active_pids" | "has_ts_lock">;

export function usableNative(sample: ChannelSample): boolean {
  return sample.has_native_stats === true && !sample.stats_stale &&
    (!sample.stats_status || sample.stats_status === "ok");
}

function legEvidence(sample: ChannelSample, ingress: boolean): TimelineLegEvidence | undefined {
  if (sample.timeline_bucket) {
    return ingress ? sample.timeline_bucket.ingest_evidence : sample.timeline_bucket.egress_evidence;
  }
  if (!usableNative(sample)) return undefined;

  const group = ingress ? sample.ingest_bonding : sample.egress_bonding;
  const status = (ingress ? sample.ingest_stats : sample.egress_stats)?.status;
  const legacyPackets = (ingress ? sample.src_packets : sample.dst_packets) ?? 0;
  const ts = ingress ? sample.ingest_ts : sample.egress_ts;
  const lost = ingress ? sample.src_lost : sample.dst_lost;
  const retrans = ingress ? sample.src_retrans : sample.dst_retrans;
  const dropped = ingress ? sample.src_dropped : sample.dst_dropped;
  const legacy = !sample.protocol_counters_version && (!status || status === "unsupported");
  const single = !group?.enabled && (status === "ok" || (legacy && legacyPackets > 0));
  // Match the per-direction SQL evidence. Only a disconnected, zero-traffic
  // interval can bridge a reconnect without contaminating the denominator.
  const zeroDirection = ingress
    ? (sample.src_protocol_packets ?? 0) === 0 && (sample.src_bytes ?? 0) === 0 &&
      (sample.src_belated ?? 0) === 0 && (sample.src_mbps ?? 0) === 0
    : (sample.dst_protocol_packets ?? 0) === 0 && (sample.dst_bytes ?? 0) === 0 &&
      (sample.dst_nak_count ?? 0) === 0 && (sample.dst_mbps ?? 0) === 0;
  const idle = sample.protocol_counters_version === 1 && !group?.enabled && status === "unavailable" &&
    (ingress ? sample.src_connected : sample.dst_connected) === false &&
    legacyPackets === 0 && (lost ?? 0) === 0 && (retrans ?? 0) === 0 && (dropped ?? 0) === 0 && zeroDirection;
  const knownSingle = (n: number) => !group?.enabled && (single || n > 0) ? n : null;
  const native = group?.native_group;
  const groupDrop = sample.protocol_counters_version === 1 && group?.enabled && group.valid && native?.supported && native.valid
    ? native.group_drop_pkts : undefined;
  return {
    single_samples: Number(single),
    comparable_samples: Number(single && status === "ok" && sample.protocol_counters_version === 1),
    idle_samples: Number(idle),
    group_samples: Number(group?.enabled === true),
    group_drop_samples: Number(groupDrop != null),
    group_drop_pkts: groupDrop,
    single_lost: knownSingle(lost),
    single_retrans: knownSingle(retrans),
    single_dropped: knownSingle(dropped),
    single_belated: ingress ? knownSingle(sample.src_belated ?? 0) : null,
    ts_observed_samples: Number(ts?.has_ts_lock === true && ts.ts_packets > 0),
  };
}

export function hasSingleCoverage(sample: ChannelSample, evidence: TimelineLegEvidence | undefined): boolean {
  const bucket = sample.timeline_bucket;
  return sample.protocol_counters_version === 1 && !!evidence && evidence.group_samples === 0 &&
    (bucket ? bucket.native_samples === bucket.samples : usableNative(sample)) &&
    evidence.comparable_samples === evidence.single_samples &&
    evidence.comparable_samples + (evidence.idle_samples ?? 0) === (bucket?.samples ?? 1);
}

export function summarizeProtocol(points: ChannelSample[], ingress: boolean) {
  const firstInstance = points[0]?.instance_id;
  let total = 0;
  let singleSamples = 0;
  let groupSamples = 0;
  let groupDropSamples = 0;
  let lost: number | null = null;
  let retrans: number | null = null;
  let singleDropped: number | null = null;
  let groupDropped: number | null = null;
  let belated: number | null = null;
  let allComparable = Boolean(firstInstance);
  let packets = 0;

  for (let i = 0; i < points.length; i++) {
    const p = points[i];
    const e = legEvidence(p, ingress);
    total += p.timeline_bucket?.samples ?? 1;
    if (e) {
      singleSamples += e.single_samples ?? 0;
      groupSamples += e.group_samples ?? 0;
      groupDropSamples += e.group_drop_samples ?? 0;
      if (e.single_lost != null) lost = (lost ?? 0) + e.single_lost;
      if (e.single_retrans != null) retrans = (retrans ?? 0) + e.single_retrans;
      if (e.single_dropped != null) singleDropped = (singleDropped ?? 0) + e.single_dropped;
      if (e.group_drop_pkts != null) groupDropped = (groupDropped ?? 0) + e.group_drop_pkts;
      if (e.single_belated != null) belated = (belated ?? 0) + e.single_belated;
      if ((e.comparable_samples ?? 0) > 0) {
        packets += (ingress ? p.src_protocol_packets : p.dst_protocol_packets) ?? 0;
      }
    }
    if (
      allComparable &&
      (p.instance_id !== firstInstance || p.timeline_bucket?.instance_changed || !hasSingleCoverage(p, e))
    ) {
      allComparable = false;
    }
  }

  const comparable = singleSamples > 0 && allComparable;
  const attempts = packets + (ingress ? lost ?? 0 : 0);
  const denominator = comparable && attempts > 0 ? attempts : null;
  const observedSamples = singleSamples + groupDropSamples;
  const hasAny = lost != null || retrans != null || singleDropped != null || groupDropped != null || belated != null;
  return {
    lost, retrans, singleDropped, groupDropped, groupSamples, belated, denominator,
    observedSamples, totalSamples: total,
    partial: hasAny && observedSamples < total,
  };
}

export function srtDropCount(sample: ChannelSample, ingress: boolean): number | null {
  const evidence = legEvidence(sample, ingress);
  const single = evidence?.single_dropped;
  const group = evidence?.group_drop_pkts;
  if (single == null && group == null) return null;
  return (single ?? 0) + (group ?? 0);
}

export function srtSingleDropCount(sample: ChannelSample, ingress: boolean): number | null {
  return legEvidence(sample, ingress)?.single_dropped ?? null;
}

export function srtGroupDropCount(sample: ChannelSample, ingress: boolean): number | null {
  return legEvidence(sample, ingress)?.group_drop_pkts ?? null;
}

export function srtRetransCount(sample: ChannelSample, ingress: boolean): number | null {
  return legEvidence(sample, ingress)?.single_retrans ?? null;
}

export function tsHistory(points: ChannelSample[], ingress: boolean) {
  const side = ingress ? "ingest_ts" : "egress_ts";
  const totals: Record<TSNumericKey, number> = {
    ts_packets: 0,
    cc_errors: 0,
    sync_errors: 0,
    tei_errors: 0,
    duplicate_packets: 0,
    discontinuity_events: 0,
    adaptation_only_pkts: 0,
    null_packets: 0,
    non_ts_payloads: 0,
    partial_ts_bytes: 0,
  };
  let observations = 0;
  let total = 0;

  for (let i = 0; i < points.length; i++) {
    const sample = points[i];
    const bucket = sample.timeline_bucket;
    total += bucket?.samples ?? 1;
    const rawTs = !bucket && usableNative(sample) ? sample[side] : undefined;
    const ts = bucket ? bucket[side] : rawTs;
    if (bucket) {
      const evidence = ingress ? bucket.ingest_evidence : bucket.egress_evidence;
      observations += evidence?.ts_observed_samples ?? 0;
    } else if (rawTs?.has_ts_lock === true && rawTs.ts_packets > 0) {
      observations += 1;
    }
    if (ts) {
      totals.ts_packets += ts.ts_packets ?? 0;
      totals.cc_errors += ts.cc_errors ?? 0;
      totals.sync_errors += ts.sync_errors ?? 0;
      totals.tei_errors += ts.tei_errors ?? 0;
      totals.duplicate_packets += ts.duplicate_packets ?? 0;
      totals.discontinuity_events += ts.discontinuity_events ?? 0;
      totals.adaptation_only_pkts += ts.adaptation_only_pkts ?? 0;
      totals.null_packets += ts.null_packets ?? 0;
      totals.non_ts_payloads += ts.non_ts_payloads ?? 0;
      totals.partial_ts_bytes += ts.partial_ts_bytes ?? 0;
    }
  }
  return { totals, observations, partial: observations < total };
}
