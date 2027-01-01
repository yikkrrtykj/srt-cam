import type { FaultEvent, ChannelSample, LegLiveView, SignalGroupLiveView } from "../types";
import { hasSingleCoverage, summarizeProtocol, tsHistory, usableNative, type TSNumericKey } from "./historicalTelemetry.ts";
import { historicalFindings, observationFinding } from "./workbenchHistory.ts";
import { summarizeRelay } from "./relayDisposition.ts";

export type Tone = "ok" | "warn" | "bad" | "unknown";
export type Range = { from: number; to: number };

export const CLOCK_SKEW_LIMIT_MS = 2000;
const NUMBER_FMT = new Intl.NumberFormat("en-US");

export function sameRoute(
  a: { node_id: string; channel_id: string },
  b: { node_id: string; channel_id: string },
): boolean {
  return a.node_id === b.node_id && a.channel_id === b.channel_id;
}

export function withLiveAvailability(leg: LegLiveView, liveUnavailable: boolean): LegLiveView {
  return liveUnavailable
    ? { ...leg, sample: { ...leg.sample, stats_status: "stale", stats_stale: true } }
    : leg;
}

export function abnormalQueueDrops(sample: ChannelSample): { waiting: number; abnormal: number } {
  const waiting = sample.queue_drop_classes?.waiting_pkts ?? 0;
  return { waiting, abnormal: Math.max(0, (sample.app_queue_drops ?? 0) - waiting) };
}

export function isLiveSample(leg: LegLiveView): boolean {
  const s = leg.sample;
  return leg.node_online && !s.timeline_bucket && !s.stats_stale && s.stats_status !== "stale" &&
    s.fault_code !== "STATS_STALE" && s.fault_code !== "NODE_UNREACHABLE" &&
    (!s.node_id || s.node_id === leg.node_id) && (!s.channel_id || s.channel_id === leg.channel_id);
}

export function currentAvailable(leg: LegLiveView): boolean {
  const s = leg.sample;
  return isLiveSample(leg) && usableNative(s) && s.fault_code !== "STREAM_STOPPED" && s.fault_code !== "CLOUD_PROCESS_DOWN" &&
    (s.process_state === "running" || (!s.process_state && s.fault_code !== "NO_NATIVE_STATS"));
}

export function directionAvailable(leg: LegLiveView, input: boolean): boolean {
  return currentAvailable(leg) && observedDirection(leg.sample, input);
}

// DiagnoseSample stamps both bounds with the raw sample's own clock. A range
// rollup, even one ending at that instant, cannot establish a live fault.
export function currentObservations(leg: LegLiveView) {
  const s = leg.sample;
  if (!isLiveSample(leg) || !s.diagnostic_observations || !(s.ts > 0)) return;
  const findings = new Map<string, Finding>();
  const available = currentAvailable(leg);
  for (const [code, span] of Object.entries(s.diagnostic_observations)) {
    if (span?.first_ts !== s.ts || span.last_ts !== s.ts) continue;
    const finding = observationFinding(code, s);
    if (!finding) continue;
    // Process and telemetry state can be known without native media counters.
    if (!available && !["planned_stop", "relay_inactive", "relay_interruption", "telemetry_unavailable"].includes(code)) continue;
    if (finding.segment === "SRT Input" && code !== "input_unavailable" && !directionAvailable(leg, true)) continue;
    if (finding.segment === "SRT Output" && code !== "output_unavailable" && !directionAvailable(leg, false)) continue;
    findings.set(code, finding);
  }
  return findings.size ? findings : undefined;
}

function observedDirection(s: ChannelSample, input: boolean): boolean {
  if (!usableNative(s)) return false;
  const known = input ? s.ingest_stats : s.egress_stats;
  const connected = input ? s.src_connected : s.dst_connected;
  return !known || known.status === "ok" || (!connected && known.status === "unavailable");
}

export function observedSRTLink(s: ChannelSample, input: boolean): boolean {
  return observedDirection(s, input) && (input ? s.src_connected : s.dst_connected);
}

export function currentBitrate(leg: LegLiveView, input: boolean): number | null {
  return currentAvailable(leg) ? observedBitrate(leg.sample, input) : null;
}

export function observedBitrate(s: ChannelSample, input: boolean): number | null {
  if (!observedDirection(s, input)) return null;
  const group = input ? s.ingest_bonding : s.egress_bonding;
  if (!group?.enabled) return input ? s.src_mbps : s.dst_mbps;
  const logical = input ? s.ingest_logical_mbps : s.egress_logical_mbps;
  if (logical != null && logical > 0) return logical;
  const native = group.native_group;
  return group.valid && native?.supported && native.valid ? native.unique_mbps : null;
}

export function observedRTT(s: ChannelSample, input: boolean): number | null {
  const rtt = input ? s.src_rtt_ms : s.dst_rtt_ms;
  return observedSRTLink(s, input) && rtt > 0 ? rtt : null;
}

export function currentRTT(leg: LegLiveView, input: boolean) {
  const s = leg.sample;
  // Bonding exposes member RTTs, not an RTT for the logical media group.
  const bonding = input ? s.ingest_bonding : s.egress_bonding;
  return currentAvailable(leg) && !bonding?.enabled ? observedRTT(s, input) : null;
}

/** A threshold of 0 means the operator disabled RTT diagnosis. */
export function isHighRTT(rtt: number | null | undefined, thresholdMs: number): boolean {
  return rtt != null && thresholdMs > 0 && rtt >= thresholdMs;
}

export function successfulConnections(s: ChannelSample, input: boolean) {
  return input ? s.connection_totals?.source_success : s.connection_totals?.destination_success;
}

export function streamState(group: SignalGroupLiveView, leg: LegLiveView, input: boolean): { label: string; tone: Tone } {
  const s = leg.sample;
  if (!group.enabled) return { label: "Stopped", tone: "unknown" };
  if (!isLiveSample(leg)) return { label: "Unavailable", tone: "unknown" };
  if (!group.expected_active && s.fault_code === "IDLE_EXPECTED_OFF") return { label: "Standby", tone: "unknown" };
  if (s.fault_code === "CLOUD_PROCESS_DOWN" || s.fault_code === "STREAM_STOPPED") return { label: "Stopped", tone: group.expected_active ? "bad" : "unknown" };
  if (!directionAvailable(leg, input)) return { label: "Unavailable", tone: "unknown" };

  const connected = input ? s.src_connected : s.dst_connected;
  const mbps = currentBitrate(leg, input);
  if (connected && mbps != null && mbps > 0) return { label: "Streaming", tone: "ok" };
  if (connected) return { label: "Connected", tone: "unknown" };
  if ((successfulConnections(s, input) ?? 0) > 0) return { label: "Disconnected", tone: group.expected_active ? "bad" : "unknown" };
  return { label: !input && leg.target_addr ? "Disconnected" : "Listening", tone: "unknown" };
}

export function directionalRange(points: ChannelSample[], input: boolean) {
  const protocol = summarizeProtocol(points, input);
  let packets = 0;
  let bytes = 0;
  let valuesCount = 0;
  let reconnects = 0;
  let reconnectCount = 0;
  let instanceChanged = false;

  for (let i = 0; i < points.length; i++) {
    const p = points[i];
    if (p.timeline_bucket?.instance_changed) instanceChanged = true;
    if (p.connection_changes) {
      reconnects += input ? p.connection_changes.source_reconnect : p.connection_changes.destination_reconnect;
      reconnectCount++;
    }
    const group = input ? p.ingest_bonding : p.egress_bonding;
    const dir = input ? p.ingest_stats : p.egress_stats;
    const evidence = input ? p.timeline_bucket?.ingest_evidence : p.timeline_bucket?.egress_evidence;
    const legPackets = input ? p.src_packets : p.dst_packets;
    const legBytes = input ? p.src_bytes : p.dst_bytes;
    if (p.timeline_bucket) {
      // The aggregate's byte total cannot be split further without inventing a
      // value for the single-socket part of a mixed or partially observed bucket.
      if (!evidence || evidence.group_samples || evidence.single_samples === 0 ||
          (evidence.single_samples !== p.timeline_bucket.samples && !hasSingleCoverage(p, evidence))) continue;
    } else if (!usableNative(p) || group?.enabled ||
        (dir?.status !== "ok" && ((p.protocol_counters_version ?? 0) !== 0 || !(legPackets && legPackets > 0)))) {
      continue;
    }
    packets += p.protocol_counters_version === 1
      ? (input ? p.src_protocol_packets : p.dst_protocol_packets) ?? 0 : legPackets ?? 0;
    bytes += legBytes ?? 0;
    valuesCount++;
  }

  return {
    ...protocol,
    packets: valuesCount > 0 ? packets : null,
    bytes: valuesCount > 0 ? bytes : null,
    reconnects: reconnectCount > 0 ? reconnects : null,
    partial: protocol.partial || (valuesCount > 0 && valuesCount < points.length) ||
      (reconnectCount > 0 && (reconnectCount < points.length || instanceChanged)),
  };
}

export function transportRange(points: ChannelSample[], input: boolean) {
  const { totals, observations, partial } = tsHistory(points, input);
  const sum = (key: TSNumericKey) => {
    const total = totals[key];
    return observations > 0 || total > 0 ? total : null;
  };
  return {
    sum,
    observations,
    partial,
    errors: (sum("cc_errors") ?? 0) + (sum("sync_errors") ?? 0) + (sum("tei_errors") ?? 0),
  };
}

export function relayCoverage(accounting: ReturnType<typeof summarizeRelay>, selected?: Range) {
  if (!selected || accounting.from == null || accounting.to == null) return false;
  // API range endpoints are in whole seconds. Retain the real millisecond
  // boundaries for display and show a gap when an endpoint's second is absent.
  return Math.floor(accounting.from / 1000) > selected.from ||
    Math.floor(accounting.to / 1000) < selected.to;
}

export function selectedRangeCoverage(selected: Range | undefined, relay: ReturnType<typeof summarizeRelay>,
  input: ReturnType<typeof directionalRange>, output: ReturnType<typeof directionalRange>, cadence: number | undefined,
  readFailed: boolean) {
  const hasData = input.totalSamples > 0;
  const edges = Boolean(selected && relay.from != null && relay.to != null &&
    (relay.from > selected.from * 1000 || relay.to < selected.to * 1000));
  // Compare the observed milliseconds to the requested second endpoints.
  // An edge within one configured local sample step is a capture offset.
  // It still does not qualify the entire selected range as covered.
  const offset = Boolean(edges && cadence && selected && relay.from != null && relay.to != null &&
    relay.state === "verified" && Math.max(relay.from - selected.from * 1000, selected.to * 1000 - relay.to) <= cadence * 1000);
  const directionalGap = input.observedSamples < input.totalSamples || output.observedSamples < output.totalSamples;
  const partial = hasData && (directionalGap || relay.state !== "verified" || (edges && !offset));
  return { hasData, edges, offset, partial, full: Boolean(selected && hasData && !edges && !partial && !readFailed) };
}

export interface Finding {
  segment: "SRT Input" | "Relay" | "SRT Output" | "Telemetry";
  name: string;
  tone: Tone;
  evidence: string;
  scope?: "Current";
  incidentId?: number;
  first?: number;
  last?: number;
  timeSource?: "sample" | "legacy" | "incident";
  check: string;
}

function historyFinding(results: Finding[], input: boolean, d: ReturnType<typeof directionalRange>, ts: ReturnType<typeof transportRange>) {
  const segment = input ? "SRT Input" : "SRT Output";
  if ((d.singleDropped ?? 0) > 0 || (d.groupDropped ?? 0) > 0) {
    results.push({ segment, name: input ? "Input Network Degradation" : "Output Network Degradation", tone: "bad",
      evidence: [d.singleDropped ? `${input ? "Skipped Packets" : "Dropped Packets"} ${NUMBER_FMT.format(d.singleDropped)}` : "",
        d.groupDropped ? `Group Drops ${NUMBER_FMT.format(d.groupDropped)}` : ""].filter(Boolean).join(" · "),
      check: input ? "对齐发送端统计，检查入口、出口链路和恢复窗口。" : "对齐接收端 Decoder 的收流、弃包和画面。" });
  } else if ((d.lost ?? 0) > 0 || (d.retrans ?? 0) > 0) {
    results.push({ segment, name: "Loss / Retransmission Observed", tone: "warn",
      evidence: `Lost Packets ${d.lost != null ? NUMBER_FMT.format(d.lost) : "N/A"} · ${input ? "Retransmitted (RX)" : "Resent Packets"} ${d.retrans != null ? NUMBER_FMT.format(d.retrans) : "N/A"}`,
      check: "对照 RTT、缓冲变化和最终弃包，确认实际画面。" });
  }
  if (ts.errors > 0) results.push({ segment, name: "Media Integrity Error", tone: "bad",
    evidence: `Continuity Errors ${ts.sum("cc_errors") ?? "N/A"} · Sync Errors ${ts.sum("sync_errors") ?? "N/A"} · Transport Errors ${ts.sum("tei_errors") ?? "N/A"}`,
    check: input ? "对照 Encoder 输出和入口网络。CC 错误单独不能区分两者。" : "对齐同一时段 Input TS、队列和本机发送错误，再检查 Decoder。" });
}

export function fieldFindings(group: SignalGroupLiveView, leg: LegLiveView, points: ChannelSample[],
  input: ReturnType<typeof directionalRange>, output: ReturnType<typeof directionalRange>,
  inputTS: ReturnType<typeof transportRange>, outputTS: ReturnType<typeof transportRange>,
  relay: ReturnType<typeof summarizeRelay>, relayBytes: ReturnType<typeof summarizeRelay>, historical: boolean,
  events: FaultEvent[] = [], range?: Range) {
  const results: Finding[] = [];
  const current = (finding: Finding) => results.push({ ...finding, scope: "Current" });
  const s = leg.sample;
  const observations = historical ? undefined : currentObservations(leg);
  observations?.forEach((finding, code) => {
    if (group.enabled || code === "planned_stop") current(finding);
  });
  if (!historical && !observations) {
    if (!isLiveSample(leg) || (!currentAvailable(leg) && !["IDLE_EXPECTED_OFF", "CLOUD_PROCESS_DOWN", "STREAM_STOPPED"].includes(s.fault_code))) {
      if (group.enabled) current({ segment: "Telemetry", name: "Insufficient Telemetry", tone: "unknown",
        evidence: leg.node_online ? "本机媒体统计不可用或已过期。" : "VPS 管理遥测不可达。", check: "先确认管理链路和采集时刻，再以解码器画面确认媒体。" });
    }
    if (isLiveSample(leg) && group.enabled && group.expected_active && s.fault_code === "CLOUD_PROCESS_DOWN") {
      current({ segment: "Relay", name: "Relay Stopped", tone: "bad", evidence: "在播预期下引擎未运行。", check: "检查容器、引擎日志和实例 ID。" });
    }
    if (currentAvailable(leg) && group.enabled && group.expected_active) {
      for (const input of [true, false]) {
        const { label } = streamState(group, leg, input);
        const offline = s.fault_code === (input ? "UPSTREAM_OFFLINE" : "DOWNSTREAM_OFFLINE");
        if (label === "Unavailable" || label === "Streaming" || (label === "Listening" && !offline)) continue;
        const firstWait = label === "Listening" || (!input && label === "Disconnected" && !(s.connection_totals?.destination_success ?? 0));
        const noMedia = label === "Connected";
        if (noMedia && currentBitrate(leg, input) == null && !offline) continue;
        current({ segment: input ? "SRT Input" : "SRT Output",
          name: noMedia ? input ? "Source Connected · No Media" : "Destination Connected · No Media"
            : firstWait ? input ? "Waiting for Source" : "Waiting for Receiver" : input ? "Source Stream Interruption" : "Destination Disconnected",
          tone: firstWait || noMedia ? "warn" : "bad",
          evidence: noMedia ? currentBitrate(leg, input) == null ? "会话已连接，逻辑媒体码率未知。" : "会话已连接，当前观测码率为 0。" : label,
          check: input ? "确认编码器是否输出、会话状态及计划停播。" : "核对 Decoder 会话、实际重连与接收统计。" });
      }
    }
  }

  historyFinding(results, true, input, inputTS);
  historyFinding(results, false, output, outputTS);
  const t = relay.totals;
  if ((t.connected ?? 0) > 0) results.push({ segment: "Relay", name: "Relay Queue Pressure", tone: "bad",
    evidence: `Connected Drops ${NUMBER_FMT.format(t.connected!)}`,
    check: "先对照 Send Buffer、Output RTT、队列趋势，再检查 VPS CPU 和 UDP 错误。" });
  if ((t.failed ?? 0) > 0) results.push({ segment: "Relay", name: "Relay Send Failure", tone: "bad",
    evidence: `Send Errors ${NUMBER_FMT.format(t.failed!)}`, check: "检查发送 socket、会话状态和成功提交数量。" });
  if ((t.waiting ?? 0) > 0) results.push({ segment: "Relay", name: "Waiting for Receiver", tone: "warn",
    evidence: `Waiting Drops ${NUMBER_FMT.format(t.waiting!)}`, check: "核对接收端开始拉流的时刻。" });
  if ((t.unknown ?? 0) + (t.unclassified ?? 0) > 0) results.push({ segment: "Relay", name: "Queue Drops · State Unknown", tone: "warn",
    evidence: `Unknown-state / Unclassified Drops ${NUMBER_FMT.format((t.unknown ?? 0) + (t.unclassified ?? 0))}`,
    check: "保留已知弃包，查接收端会话时间与引擎版本。" });
  if (relay.state === "mismatch" || relayBytes.state === "mismatch") results.push({ segment: "Relay", name: "Accounting Mismatch", tone: "bad",
    evidence: "应用媒体消息或字节守恒校验存在差异。", check: "打开 Diagnostics，比较期初、期末、在途和实例记录。" });

  if (!historical && group.enabled && currentAvailable(leg)) {
    for (const g of observations ? [] : [s.ingest_bonding, s.egress_bonding]) {
      if (!g?.enabled || !g.valid || g.group_state !== "degraded") continue;
      current({ segment: g.direction === "ingest" ? "SRT Input" : "SRT Output", name: "Bonding Path Degradation", tone: "warn",
        evidence: "成员路径状态异常，组级媒体以独立观测为准。", check: "核对成员 RTT、丢包和组级唯一媒体、组弃包。" });
    }
    if (!(t.connected ?? 0) && s.dst_connected && s.queue_cap && (s.queue_depth ?? 0) >= s.queue_cap) {
      current({ segment: "Relay", name: "Relay Queue Pressure", tone: "warn",
        evidence: "当前应用队列满。", check: "同时检查下游 Send Buffer、Output RTT、VPS CPU 和 UDP 错误。" });
    }
    if (s.last_send_error && (s.app_send_errs ?? 0) > 0 && !results.some(r => r.name === "Relay Send Failure")) {
      current({ segment: "Relay", name: "Relay Send Failure", tone: "bad", evidence: s.last_send_error,
        check: "检查发送 socket 与解码器会话。" });
    }
  }
  results.push(...historicalFindings(points, events, leg, range));
  return results;
}

const TONE_RANK: Record<Tone, number> = {
  bad: 3,
  warn: 2,
  unknown: 1,
  ok: 0,
};

function isTSFinding(f: Finding): boolean {
  return /\b(MPEG-TS|TS)\b|Continuity|Media Integrity|Sync Errors|\bTEI\b/i.test(`${f.name} ${f.check}`);
}

export function sampleSpanSec(s: ChannelSample, dtSec: number, cadenceSec = 2): number {
  const safeCadence = Math.max(cadenceSec, 1);
  if (s.timeline_bucket != null) {
    const bucketSpan = (s.timeline_bucket.samples ?? 0) * safeCadence;
    return Math.max(Number.isFinite(dtSec) && dtSec > 0 ? dtSec : 0, bucketSpan, safeCadence);
  }
  if (!Number.isFinite(dtSec) || dtSec <= 0) return safeCadence;
  return Math.min(Math.max(dtSec, safeCadence), safeCadence * 7.5);
}

export function srtPacketsToMbps(
  s: ChannelSample,
  ingress: boolean,
  pkts: number | null,
  dtSec: number,
  cadenceSec = 2,
): number | null {
  if (pkts == null || !Number.isFinite(pkts)) return null;
  if (pkts <= 0) return 0;
  const span = sampleSpanSec(s, dtSec, cadenceSec);
  const legBytes = (ingress ? s.src_bytes : s.dst_bytes) ?? 0;
  const legPkts =
    (ingress
      ? (s.src_protocol_packets ?? s.src_packets)
      : (s.dst_protocol_packets ?? s.dst_packets)) ?? 0;
  let pktBytes = 1360;
  if (legBytes > 0 && legPkts > 0) {
    const measured = legBytes / legPkts;
    if (measured >= 188 && measured <= 1500) {
      pktBytes = measured;
    }
  } else {
    const mbps = observedBitrate(s, ingress) ?? (ingress ? s.src_mbps : s.dst_mbps);
    if (mbps > 0 && legPkts > 0) {
      const implied = (mbps * span * 1e6) / (8 * legPkts);
      if (implied >= 188 && implied <= 1500) {
        pktBytes = implied;
      }
    }
  }
  return Number(((pkts * pktBytes * 8) / (span * 1e6)).toFixed(4));
}

export function dedupeFindings(findings: Finding[], opts?: { includeTS?: boolean }): Finding[] {
  const includeTS = opts?.includeTS ?? true;
  const byKey = new Map<string, Finding & { order: number }>();
  findings.forEach((f, idx) => {
    if (!includeTS && isTSFinding(f)) return;
    const key = `${f.segment}::${f.name}`;
    const existing = byKey.get(key);
    if (!existing) {
      byKey.set(key, { ...f, order: idx });
      return;
    }
    const incomingRank = TONE_RANK[f.tone];
    const existingRank = TONE_RANK[existing.tone];
    const takeIncomingPrimary =
      incomingRank > existingRank ||
      (incomingRank === existingRank && f.scope === "Current" && existing.scope !== "Current");
    const primary = takeIncomingPrimary ? f : existing;
    const first =
      existing.first != null && f.first != null
        ? Math.min(existing.first, f.first)
        : existing.first ?? f.first;
    const last =
      existing.last != null && f.last != null
        ? Math.max(existing.last, f.last)
        : existing.last ?? f.last;
    byKey.set(key, {
      ...primary,
      scope: existing.scope === "Current" || f.scope === "Current" ? "Current" : primary.scope,
      first,
      last,
      order: existing.order,
    });
  });
  return [...byKey.values()]
    .sort((a, b) => TONE_RANK[b.tone] - TONE_RANK[a.tone] || a.order - b.order)
    .map(({ order: _order, ...rest }) => rest);
}
