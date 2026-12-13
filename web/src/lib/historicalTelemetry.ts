import type { ChannelSample, TimelineLegEvidence } from "../types";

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
  const idle = sample.protocol_counters_version === 1 && !group?.enabled && status === "unavailable" &&
    (ingress ? sample.src_connected : sample.dst_connected) === false &&
    [legacyPackets, lost, retrans, dropped, ...(ingress
      ? [sample.src_protocol_packets, sample.src_bytes, sample.src_belated, sample.src_mbps]
      : [sample.dst_protocol_packets, sample.dst_bytes, sample.dst_nak_count, sample.dst_mbps]
    )].every(n => (n ?? 0) === 0);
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

function observedSum(values: (number | null | undefined)[]): number | null {
  return values.reduce<number | null>((acc, value) => value == null ? acc : (acc ?? 0) + value, null);
}

export function hasSingleCoverage(sample: ChannelSample, evidence: TimelineLegEvidence | undefined): boolean {
  const bucket = sample.timeline_bucket;
  return sample.protocol_counters_version === 1 && !!evidence && evidence.group_samples === 0 &&
    (bucket ? bucket.native_samples === bucket.samples : usableNative(sample)) &&
    evidence.comparable_samples === evidence.single_samples &&
    evidence.comparable_samples + (evidence.idle_samples ?? 0) === (bucket?.samples ?? 1);
}

export function summarizeProtocol(points: ChannelSample[], ingress: boolean) {
  const evidence = points.map(p => legEvidence(p, ingress));
  const total = points.reduce((n, p) => n + (p.timeline_bucket?.samples ?? 1), 0);
  const singleSamples = evidence.reduce((n, e) => n + (e?.single_samples ?? 0), 0);
  const groupSamples = evidence.reduce((n, e) => n + (e?.group_samples ?? 0), 0);
  const groupDropSamples = evidence.reduce((n, e) => n + (e?.group_drop_samples ?? 0), 0);
  const lost = observedSum(evidence.map(e => e?.single_lost));
  const retrans = observedSum(evidence.map(e => e?.single_retrans));
  const singleDropped = observedSum(evidence.map(e => e?.single_dropped));
  const groupDropped = observedSum(evidence.map(e => e?.group_drop_pkts));
  const belated = observedSum(evidence.map(e => e?.single_belated));
  const comparable = singleSamples > 0 && !!points[0].instance_id && points.every((p, i) =>
    p.instance_id === points[0].instance_id && !p.timeline_bucket?.instance_changed &&
    hasSingleCoverage(p, evidence[i]));
  const packets = points.reduce((n, p, i) =>
    n + ((evidence[i]?.comparable_samples ?? 0) > 0 ? ((ingress ? p.src_protocol_packets : p.dst_protocol_packets) ?? 0) : 0), 0);
  const attempts = packets + (ingress ? lost ?? 0 : 0);
  const denominator = comparable && attempts > 0 ? attempts : null;
  return {
    lost, retrans, singleDropped, groupDropped, groupSamples, belated, denominator,
    observedSamples: singleSamples + groupDropSamples, totalSamples: total,
    partial: [lost, retrans, singleDropped, groupDropped, belated].some(n => n != null) &&
      singleSamples + groupDropSamples < total,
  };
}

export function srtDropCount(sample: ChannelSample, ingress: boolean): number | null {
  const evidence = legEvidence(sample, ingress);
  return observedSum([evidence?.single_dropped, evidence?.group_drop_pkts]);
}

export function srtSingleDropCount(sample: ChannelSample, ingress: boolean): number | null {
  return legEvidence(sample, ingress)?.single_dropped ?? null;
}

export function srtGroupDropCount(sample: ChannelSample, ingress: boolean): number | null {
  return legEvidence(sample, ingress)?.group_drop_pkts ?? null;
}

export function srtLostCount(sample: ChannelSample, ingress: boolean): number | null {
  return legEvidence(sample, ingress)?.single_lost ?? null;
}

export function srtRetransCount(sample: ChannelSample, ingress: boolean): number | null {
  return legEvidence(sample, ingress)?.single_retrans ?? null;
}

export function tsHistory(points: ChannelSample[], ingress: boolean) {
  const side = ingress ? "ingest_ts" : "egress_ts";
  const samples = points.flatMap(sample => {
    const ts = sample.timeline_bucket ? sample.timeline_bucket[side] : usableNative(sample) ? sample[side] : undefined;
    return ts ? [ts] : [];
  });
  const observations = points.reduce((n, p) => n + (legEvidence(p, ingress)?.ts_observed_samples ?? 0), 0);
  const total = points.reduce((n, p) => n + (p.timeline_bucket?.samples ?? 1), 0);
  return { samples, observations, partial: observations < total };
}
