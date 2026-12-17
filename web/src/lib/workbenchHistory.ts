import type { ChannelSample, FaultEvent, LegLiveView, ObservationSpan } from "../types";
import type { Finding, Range } from "./broadcastTelemetry.ts";

function entry(segment: Finding["segment"], name: string, evidence: string, tone: Finding["tone"] = "warn"): Finding {
  const check = segment === "SRT Input" ? "核对发端 Encoder、本段 RTT、缓冲和恢复记录。"
    : segment === "SRT Output" ? "核对接收端 Decoder 的收流、弃包与画面。"
    : "核对同一时段的主机、媒体引擎和采样记录。";
  return { segment, name, evidence, tone, check };
}

function directional(code: string, sample?: ChannelSample): Finding | undefined {
  const input = code.startsWith("input_");
  const segment = input ? "SRT Input" : "SRT Output";
  const name = input ? "Input" : "Output";
  const label = code.slice(input ? 6 : 7);
  const rtt = input ? sample?.src_rtt_ms : sample?.dst_rtt_ms;
  const buffer = input ? sample?.src_buf_ms : sample?.dst_buf_ms;
  switch (label) {
    case "rtt": return entry(segment, name + " RTT Elevated",
      rtt != null ? `RTT ${rtt.toFixed(1)} ms 超出配置关注线${buffer != null ? ` · Buffer ${buffer.toFixed(1)} ms` : ""}。` : "观测时 RTT 超出配置关注线。");
    case "quality": return entry(segment, name + " Network Degradation", "丢包或重传达到配置关注线。");
    case "drop": return entry(segment, name + " Protocol Drops", "观测到本地 SRT 最终弃包。", "bad");
    case "group_drop": return entry(segment, name + " Group Drops", "观测到本地原生 Bonding 组级弃包。", "bad");
    case "latency_risk": return entry(segment, "Input Latency Margin Risk", "配置低于 4×RTT 经验参考。");
    case "path": return entry(segment, "Bonding Path Degradation", "成员路径异常。组级媒体质量由独立证据判定。");
    case "interruption": return entry(segment, name + " Transport Interruption", "已建立过的会话处于断开状态。", "bad");
    case "waiting": return entry(segment, input ? "Waiting for Source" : "Waiting for Receiver", "等待连接，当前引擎实例无已建立会话证据。", "unknown");
    case "idle": return entry(segment, name + " Connected · No Media", "会话已连接，观测码率为零。");
    case "unavailable": return entry(segment, name + " Telemetry Unavailable", "此方向的观测缺失。", "unknown");
    default: return undefined;
  }
}

export function observationFinding(code: string, sample?: ChannelSample): Finding | undefined {
  if (code.startsWith("input_") || code.startsWith("output_")) return directional(code, sample);
  switch (code) {
    case "relay_interruption": return entry("Relay", "Relay Interruption", "预期在播时引擎未运行。", "bad");
    case "relay_inactive": return entry("Relay", "Relay Inactive", "引擎未运行，采样时无在播预期。", "unknown");
    case "planned_stop": return entry("Relay", "Planned Stop", "采样时通道按配置停止。", "unknown");
    case "relay_restart": return entry("Relay", "Engine Restart Observed", "重启计数发生变化。");
    case "relay_io": return entry("Relay", "Application I/O Error", "观测到发送、连接或接收接口错误。");
    case "relay_queue": return entry("Relay", "Relay Queue Pressure", "已连接状态下观测到队列丢弃。", "bad");
    case "relay_udp": return entry("Relay", "VPS UDP Errors", "主机 UDP 缓冲异常与通道证据同时出现。");
    case "telemetry_unavailable": return entry("Telemetry", "Telemetry Unavailable", "采样时引擎遥测不可用，媒体状态待确认。", "unknown");
    default: return undefined;
  }
}

function legacyFinding(code: string): Finding | undefined {
  switch (code) {
    case "UPSTREAM_OFFLINE":
      return entry("SRT Input", "Input Flow Absent · Legacy", "旧故障码记录入站无流，既往连接及停播原因未记录。");
    case "DOWNSTREAM_OFFLINE":
      return entry("SRT Output", "Output Flow Absent · Legacy", "旧故障码记录出站无流，无法细分初次等待、断开及已连接无流。");
    case "CLOUD_PROCESS_DOWN":
      return entry("Relay", "Relay Interruption", "旧故障码记录引擎未运行，采样当时的播出预期未知。", "warn");
    case "UPSTREAM_DEGRADED":
      return entry("SRT Input", "Input Network Degradation", "旧记录有入站降级证据；其他方向可能未记录。");
    case "DOWNSTREAM_DEGRADED":
      return entry("SRT Output", "Output Network Degradation", "旧记录有出站降级证据；其他方向可能未记录。");
    case "NO_NATIVE_STATS":
    case "STATS_STALE":
    case "NODE_UNREACHABLE":
      return observationFinding("telemetry_unavailable");
    case "STREAM_STOPPED": return observationFinding("planned_stop");
    case "CLOUD_PROCESS_RESTARTED": return observationFinding("relay_restart");
    case "APP_EGRESS_ERROR": return observationFinding("relay_io");
    case "CLOUD_UDP_BUF_DROP": return observationFinding("relay_udp");
    default: return undefined;
  }
}

const legacyObservationKeys: Record<string, string[]> = {
  UPSTREAM_OFFLINE: ["input_interruption", "input_waiting", "input_idle"],
  DOWNSTREAM_OFFLINE: ["output_interruption", "output_waiting", "output_idle"],
  UPSTREAM_DEGRADED: ["input_rtt", "input_quality", "input_drop", "input_latency_risk", "input_group_drop"],
  DOWNSTREAM_DEGRADED: ["output_rtt", "output_quality", "output_drop", "output_group_drop"],
  CLOUD_PROCESS_DOWN: ["relay_interruption", "relay_inactive"],
  CLOUD_PROCESS_RESTARTED: ["relay_restart"], STREAM_STOPPED: ["planned_stop"],
  APP_EGRESS_ERROR: ["relay_io", "relay_queue"], CLOUD_UDP_BUF_DROP: ["relay_udp"],
  NO_NATIVE_STATS: ["telemetry_unavailable", "input_unavailable", "output_unavailable"], STATS_STALE: ["telemetry_unavailable"],
};

export function historicalFindings(points: ChannelSample[], events: FaultEvent[], leg: LegLiveView, range?: Range): Finding[] {
  const timed = new Map<string, Finding>();
  const append = (finding: Finding, first: number, last?: number, source: Finding["timeSource"] = "sample") => {
    if (!Number.isFinite(first) || first <= 0 || (last != null && (!Number.isFinite(last) || last < first))) return;
    if (range && (first > range.to || (last ?? Number.POSITIVE_INFINITY) < range.from)) return;
    const key = `${source}/${finding.segment}/${finding.name}/${finding.incidentId ?? ""}`;
    const prev = timed.get(key);
    if (prev) {
      prev.tone = finding.tone;
      prev.evidence = finding.evidence;
      prev.check = finding.check;
      prev.first = Math.min(prev.first ?? first, first);
      prev.last = prev.last == null || last == null ? undefined : Math.max(prev.last, last);
    } else {
      timed.set(key, {
        ...finding,
        timeSource: source,
        first,
        last: last == null ? undefined : last,
      });
    }
  };
  for (let i = 0; i < points.length; i++) {
    const point = points[i];
    const obs = point.diagnostic_observations;
    let hasObs = false;
    if (obs) {
      for (const code in obs) {
        hasObs = true;
        const span = obs[code] as ObservationSpan | undefined;
        if (!span) continue;
        const finding = observationFinding(code);
        if (finding) append(finding, span.first_ts, span.last_ts);
      }
    }
    const ts = point.timeline_bucket ? point.timeline_bucket.fault_ts : point.ts;
    // A structured record describes its own samples; its prioritized legacy
    // fault may still describe a *different* raw row in an aggregate bucket.
    if (!point.timeline_bucket && hasObs) continue;
    const keys = legacyObservationKeys[point.fault_code];
    if (keys && obs) {
      let covered = false;
      for (let k = 0; k < keys.length; k++) {
        const span = obs[keys[k]];
        if (span?.first_ts === ts || span?.last_ts === ts) {
          covered = true;
          break;
        }
      }
      if (covered) continue;
    }
    const legacy = legacyFinding(point.fault_code);
    if (legacy) append(legacy, ts, ts, "legacy");
  }
  for (let i = 0; i < events.length; i++) {
    const ev = events[i];
    if (ev.node_id !== leg.node_id || ev.channel_id !== leg.channel_id) continue;
    const finding = legacyFinding(ev.fault_code);
    if (finding) append({ ...finding, incidentId: ev.id }, ev.start_ts, ev.end_ts || undefined, "incident");
  }
  return [...timed.values()];
}
