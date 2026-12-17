import { summarizeProtocol, usableNative } from "./lib/historicalTelemetry.ts";
import { relayPercent } from "./lib/relayDisposition.ts";
import type {
  AlertConfigUpdate,
  AlertConfigView,
  AuditEntry,
  AuthStatus,
  ChannelLogsResponse,
  EventSheet,
  FaultEvent,
  GroupTimelineResponse,
  LegLiveView,
  LocalNodeUpdate,
  NodesConfigView,
  OverviewResponse,
  PeerNodeUpsert,
  SignalGroupLiveView,
} from "./types";

class RequestError extends Error {
  readonly transient: boolean;

  constructor(message: string, response: Response) {
    super(message);
    this.transient = !response.headers.has("Retry-After") &&
      [408, 429, 500, 502, 503, 504].includes(response.status);
  }
}

async function reqJSON<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    credentials: "same-origin",
    headers: {
      "Content-Type": "application/json",
      ...(init?.headers ?? {}),
    },
    ...init,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    const msg = (data as { error?: string }).error || `请求失败 (HTTP ${res.status})`;
    throw new RequestError(msg, res);
  }
  return data as T;
}

const timelineCache = new Map<string, { data: GroupTimelineResponse; fetchedAt: number }>();

export function timelineRoutes(legs: { node_id: string; channel_id: string; role: string }[], peerRevision = 0) {
  return JSON.stringify([peerRevision, legs.map(l => [l.node_id, l.channel_id, l.role])]);
}

export function matchesTimelineGroup(data: GroupTimelineResponse, groupId: string, routes: string) {
  return data.group?.id === groupId && Array.isArray(data.group.legs) &&
    timelineRoutes(data.group.legs, data.live_group?.peer_revision) === routes;
}

export function getCachedTimeline(
  groupId: string,
  spanSec: number,
  maxAgeMs = 15000,
  routes?: string
): GroupTimelineResponse | null {
  const hit = timelineCache.get(`${groupId}:${spanSec}`);
  if (!hit) return null;
  if (Date.now() - hit.fetchedAt > maxAgeMs) return null;
  if (routes && timelineRoutes(hit.data.legs.map(l => l.leg), hit.data.live_group?.peer_revision) !== routes) return null;
  return hit.data;
}

export function setCachedTimeline(
  groupId: string,
  spanSec: number,
  data: GroupTimelineResponse,
  liveUpdate = false
): void {
  if (data.legs.some(leg => leg.error)) return;
  const key = groupId + ":" + spanSec;
  // SSE can extend an existing series but cannot refresh its SQL age.
  const fetchedAt = liveUpdate ? timelineCache.get(key)?.fetchedAt : Date.now();
  if (fetchedAt === undefined) return;
  timelineCache.delete(key);
  timelineCache.set(key, { data, fetchedAt });
  if (timelineCache.size > 16) {
    const oldest = timelineCache.keys().next().value;
    if (oldest !== undefined) timelineCache.delete(oldest);
  }
}

function retryDelay(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    signal.throwIfAborted();
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", abort);
      resolve();
    }, ms);
    function abort() {
      clearTimeout(timer);
      reject(signal.reason);
    }
    signal.addEventListener("abort", abort, { once: true });
  });
}

// Keep the successful legs, events and exact original bounds. Only the server
// can mark a remote failure transient. Old nodes and permanent errors opt out.
async function recoverTimeline(url: string, initial: GroupTimelineResponse, signal: AbortSignal,
  onPartial: (data: GroupTimelineResponse) => void) {
  let data = initial;
  for (const delay of [2000, 5000, 10000]) {
    if (!data.legs.some(l => l.error && l.retryable)) break;
    signal.throwIfAborted();
    onPartial(data);
    await retryDelay(delay, signal);
    const legs = await Promise.all(data.legs.map(async entry => {
      if (!entry.error || !entry.retryable) return entry;
      const { node_id, channel_id, role } = entry.leg;
      const q = new URLSearchParams({ retry_node: node_id, retry_channel: channel_id });
      let next: GroupTimelineResponse;
      try {
        next = await reqJSON<GroupTimelineResponse>(url + "&" + q, { signal });
      } catch (error) {
        signal.throwIfAborted();
        // Network interruption or a transient reverse-proxy failure uses
        // the same remaining budget. Never restart the entire group query.
        if (error instanceof TypeError || (error instanceof RequestError && error.transient)) return entry;
        return { ...entry, retryable: false };
      }
      const route = next?.legs?.[0];
      if (next?.group?.id === initial.group.id && next.from_ts === initial.from_ts && next.to_ts === initial.to_ts &&
        next.live_group?.peer_revision === initial.live_group?.peer_revision && next.legs?.length === 1 &&
        route?.leg?.node_id === node_id && route.leg.channel_id === channel_id && route.leg.role === role &&
        Array.isArray(route.samples) && Array.isArray(route.host)) return route;
      return { ...entry, retryable: false };
    }));
    signal.throwIfAborted();
    data = { ...data, legs };
  }
  return data;
}

export const api = {
  authStatus: () => reqJSON<AuthStatus>("/api/v1/auth/status"),
  login: (username: string, password: string) =>
    reqJSON<{ ok: boolean; username: string }>("/api/v1/auth/login", {
      method: "POST",
      body: JSON.stringify({ username, password }),
    }),
  logout: () => reqJSON<{ ok: boolean }>("/api/v1/auth/logout", { method: "POST" }),
  overview: () => reqJSON<OverviewResponse>("/api/v1/overview"),
  timeline: async (
    groupId: string,
    fromTS: number,
    toTS: number,
    opts?: {
      signal?: AbortSignal;
      bypassCache?: boolean;
      exactRange?: boolean;
      routes?: string;
      onPartial?: (data: GroupTimelineResponse) => void;
    }
  ) => {
    const spanSec = Math.max(0, toTS - fromTS);
    const nowSec = Math.floor(Date.now() / 1000);
    const isRelativeRecent = !opts?.exactRange && Math.abs(nowSec - toTS) <= 15;
    if (!opts?.bypassCache && isRelativeRecent) {
      const cached = getCachedTimeline(groupId, spanSec, 4000, opts?.routes);
      if (cached) return cached;
    }
    const url = `/api/v1/timeline/${encodeURIComponent(groupId)}?from=${fromTS}&to=${toTS}`;
    let res = await reqJSON<GroupTimelineResponse>(url, { signal: opts?.signal });
    if (opts?.routes && !matchesTimelineGroup(res, groupId, opts.routes)) {
      throw new Error("线路配置已变化，请重新加载历史");
    }
    if (opts?.signal && opts.onPartial) {
      res = await recoverTimeline(url, res, opts.signal, opts.onPartial);
    }
    opts?.signal?.throwIfAborted();
    if (isRelativeRecent && Math.abs(Math.floor(Date.now() / 1000) - toTS) <= 15) {
      setCachedTimeline(groupId, spanSec, res);
    }
    return res;
  },
  events: (groupId?: string) => {
    const q = groupId ? `?group_id=${encodeURIComponent(groupId)}` : "";
    return reqJSON<{ events: FaultEvent[] }>(`/api/v1/events${q}`);
  },
  getEventSheet: () => reqJSON<EventSheet>("/api/v1/event-sheet"),
  saveEventSheet: (sheet: EventSheet) =>
    reqJSON<EventSheet>("/api/v1/event-sheet", {
      method: "PUT",
      body: JSON.stringify(sheet),
    }),
  toggleExpectedActive: (groupId: string, expectedActive: boolean) =>
    reqJSON<{ ok: boolean; event_sheet: EventSheet }>(
      `/api/v1/signal-groups/${encodeURIComponent(groupId)}/expected-active`,
      {
        method: "PATCH",
        body: JSON.stringify({ expected_active: expectedActive }),
      }
    ),
  setSignalGroupEnabled: (groupId: string, enabled: boolean, force = false) =>
    reqJSON<{ ok: boolean; enabled: boolean; event_sheet: EventSheet }>(
      `/api/v1/signal-groups/${encodeURIComponent(groupId)}/enabled`,
      {
        method: "PATCH",
        body: JSON.stringify({ enabled, force }),
      }
    ),
  restartChannel: (nodeId: string, channelId: string, confirmChannelId: string) =>
    reqJSON<{ ok: boolean }>(
      `/api/v1/channels/${encodeURIComponent(nodeId)}/${encodeURIComponent(channelId)}/restart`,
      {
        method: "POST",
        body: JSON.stringify({ confirm_channel_id: confirmChannelId }),
      }
    ),
  channelLogs: (nodeId: string, channelId: string, tail: number, hideStats: boolean, signal?: AbortSignal) =>
    reqJSON<ChannelLogsResponse>(
      `/api/v1/channels/${encodeURIComponent(nodeId)}/${encodeURIComponent(channelId)}/logs?tail=${tail}&hide_stats=${hideStats ? "1" : "0"}`,
      { signal }
    ),
  auditLogs: () => reqJSON<{ entries: AuditEntry[] }>("/api/v1/audit"),
  getAlertConfig: () => reqJSON<AlertConfigView>("/api/v1/alerts/config"),
  saveAlertConfig: (payload: AlertConfigUpdate) =>
    reqJSON<AlertConfigView>("/api/v1/alerts/config", {
      method: "PUT",
      body: JSON.stringify(payload),
    }),
  testFeishu: () => reqJSON<{ ok: boolean }>("/api/v1/alerts/test", { method: "POST" }),
  getNodesConfig: () => reqJSON<NodesConfigView>("/api/v1/nodes/config"),
  updateLocalNode: (payload: LocalNodeUpdate) =>
    reqJSON<NodesConfigView>("/api/v1/nodes/local", {
      method: "PUT",
      body: JSON.stringify(payload),
    }),
  upsertPeerNode: (payload: PeerNodeUpsert) =>
    reqJSON<NodesConfigView>("/api/v1/nodes/peers", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deletePeerNode: (nodeId: string) =>
    reqJSON<NodesConfigView>(`/api/v1/nodes/peers/${encodeURIComponent(nodeId)}`, {
      method: "DELETE",
    }),
};

export function formatTime(unixSec: number): string {
  if (!unixSec) return "-";
  const d = new Date(unixSec * 1000);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function formatDateTime(unixSec: number): string {
  if (!unixSec) return "-";
  const d = new Date(unixSec * 1000);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function formatUptime(sec: number): string {
  if (!sec || sec <= 0) return "-";
  const days = Math.floor(sec / 86400);
  const hrs = Math.floor((sec % 86400) / 3600);
  const mins = Math.floor((sec % 3600) / 60);
  if (days > 0) return `${days}天${hrs}时`;
  if (hrs > 0) return `${hrs}时${mins}分`;
  return `${mins}分`;
}

export function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return "-";
  if (bytes >= 1024 ** 3) return `${(bytes / 1024 ** 3).toFixed(2)} GB`;
  if (bytes >= 1024 ** 2) return `${(bytes / 1024 ** 2).toFixed(1)} MB`;
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(0)} KB`;
  return `${bytes} B`;
}

export function formatPct(part: number, total: number): string {
  if (!total || total <= 0 || !part || part <= 0) return "0.00%";
  const pct = (part / total) * 100;
  return pct >= 10 ? `${pct.toFixed(1)}%` : `${pct.toFixed(2)}%`;
}

function formatAudioChannelsLabel(ch?: string): string {
  const v = (ch || "").trim().toLowerCase();
  if (!v) return "";
  if (v === "stereo") return "立体声";
  if (v === "mono") return "单声道";
  return ch!.trim();
}

export function compactResolution(res?: string): string {
  const v = (res || "").trim().toLowerCase();
  if (v === "3840x2160") return "4K";
  if (v === "1920x1080") return "1080p";
  if (v === "1280x720") return "720p";
  return (res || "").trim();
}

export function formatVideoFps(leg?: LegLiveView): {
  text: string;
  fullText: string;
  compactFullText: string;
  metaText: string;
  tooltip: string;
} {
  if (!leg || !leg.node_online) {
    return { text: "-", fullText: "-", compactFullText: "-", metaText: "", tooltip: "未检测到视频流" };
  }
  const s = leg.sample;
  if (!s.src_connected || s.src_mbps < 0.1) {
    return { text: "-", fullText: "-", compactFullText: "-", metaText: "", tooltip: "当前无视频信号" };
  }
  if (s.encrypted) {
    return {
      text: "-",
      fullText: "-",
      compactFullText: "-",
      metaText: "",
      tooltip: "加密 SRT 流不解密载荷，无法探测视频帧率",
    };
  }
  const fps = s.video_fps ?? 0;
  const metaParts = [s.video_resolution, s.video_codec].filter(Boolean);
  const metaText = metaParts.join(" · ");
  if (fps <= 0) {
    if (metaText) {
      const compactMeta = [compactResolution(s.video_resolution), s.video_codec]
        .filter(Boolean)
        .join(" · ");
      return {
        text: metaText,
        fullText: metaText,
        compactFullText: compactMeta || metaText,
        metaText,
        tooltip: metaText,
      };
    }
    return {
      text: "探测中",
      fullText: "探测中",
      compactFullText: "探测中",
      metaText: "",
      tooltip: "正在探测视频帧率与分辨率",
    };
  }
  const fpsNum = Math.abs(fps - Math.round(fps)) < 0.05 ? String(Math.round(fps)) : fps.toFixed(2);
  const fullParts = [...metaParts, `${fpsNum} fps`];
  const compactParts = [compactResolution(s.video_resolution), s.video_codec, `${fpsNum}fps`].filter(Boolean);
  return {
    text: `${fpsNum} fps`,
    fullText: fullParts.join(" · "),
    compactFullText: compactParts.join(" · "),
    metaText,
    tooltip: fullParts.join(" · "),
  };
}

export function formatAudioSummary(leg?: LegLiveView): {
  text: string;
  fullText: string;
  compactFullText: string;
  metaText: string;
  tone: BroadcastTone;
  tooltip: string;
} {
  if (!leg || !leg.node_online) {
    return {
      text: "-",
      fullText: "-",
      compactFullText: "-",
      metaText: "",
      tone: "idle",
      tooltip: "未检测到音频流",
    };
  }
  const s = leg.sample;
  if (s.fault_code === "STREAM_STOPPED" || !s.src_connected || s.src_mbps < 0.1) {
    return {
      text: "-",
      fullText: "-",
      compactFullText: "-",
      metaText: "",
      tone: "idle",
      tooltip: "当前无音视频信号",
    };
  }
  if (s.encrypted) {
    return {
      text: "-",
      fullText: "-",
      compactFullText: "-",
      metaText: "",
      tone: "idle",
      tooltip: "加密 SRT 流不解密载荷，无法读取音频参数",
    };
  }

  const rate = s.audio_sample_rate ?? 0;
  const kbps = s.audio_bitrate_kbps ?? 0;
  const tracks = s.audio_tracks ?? 0;
  const videoProbed = (s.video_fps ?? 0) > 0 || !!s.video_codec || !!s.video_resolution;

  if (rate <= 0 && tracks === 0) {
    if (videoProbed) {
      return {
        text: "无音轨",
        fullText: "无音轨",
        compactFullText: "无音轨",
        metaText: "",
        tone: "warn",
        tooltip: "已检测到视频画面，但流中未发现音轨（请检查编码器音频开关）",
      };
    }
    return {
      text: "探测中",
      fullText: "探测中",
      compactFullText: "探测中",
      metaText: "",
      tone: "idle",
      tooltip: "正在随缩略图探测音频采样率与码率",
    };
  }

  const rateText =
    rate > 0
      ? rate % 1000 === 0
        ? `${rate / 1000}k`
        : `${(rate / 1000).toFixed(1)}k`
      : "";
  const kbpsText = kbps > 0 ? `${kbps}k` : "";
  const trackSuffix = tracks > 1 ? ` ×${tracks}` : "";
  const chLabel = formatAudioChannelsLabel(s.audio_channels);

  let text = "-";
  if (rateText && kbpsText) {
    text = `${rateText} · ${kbpsText}${trackSuffix}`;
  } else if (rateText) {
    text = `${rateText}${s.audio_codec ? ` ${s.audio_codec}` : ""}${trackSuffix}`;
  } else if (kbpsText) {
    text = `${kbpsText}${trackSuffix}`;
  } else if (s.audio_codec) {
    text = `${s.audio_codec}${trackSuffix}`;
  }

  const compactParts = [
    s.audio_codec,
    rateText,
    kbpsText ? `${kbpsText}${trackSuffix}` : "",
  ].filter(Boolean);
  if (!kbpsText && trackSuffix && compactParts.length > 0) {
    compactParts[compactParts.length - 1] += trackSuffix;
  }
  const compactFullText = compactParts.length > 0 ? compactParts.join(" · ") : text;
  const fullText = chLabel ? `${compactFullText} · ${chLabel}` : compactFullText;
  const metaText = [s.audio_codec, chLabel, tracks > 1 ? `${tracks}音轨` : ""]
    .filter(Boolean)
    .join(" · ");

  const tooltip =
    s.audio_detail ||
    [
      s.audio_codec,
      rate > 0 ? (rate % 1000 === 0 ? `${rate / 1000} kHz` : `${(rate / 1000).toFixed(1)} kHz`) : "",
      chLabel,
      kbps > 0 ? `${kbps} kb/s` : "码率未上报(VBR)",
    ]
      .filter(Boolean)
      .join(" · ");

  return { text, fullText, compactFullText, metaText, tone: "ok", tooltip };
}

export interface ChannelLossSummary {
  text: string;
  tone: BroadcastTone;
  detail: string;
}

export function directionLoss(leg: LegLiveView, input: boolean) {
  const s = leg.sample;
  const status = (input ? s.ingest_stats : s.egress_stats)?.status;
  const available = leg.node_online && usableNative(s) &&
    (!status || status === "ok" || status === "unsupported");
  const m = available ? summarizeProtocol([s], input) : null;
  const lost = m?.lost ?? null;
  const drops = m?.singleDropped ?? m?.groupDropped ?? null;
  // A missing packet counter must not turn a positive Lost count into a synthetic 100%.
  const packets = input ? s.src_protocol_packets : s.dst_protocol_packets;
  const denominator = (packets ?? 0) > 0 ? m?.denominator ?? null : null;
  const percent = (value: number | null) =>
    denominator != null && value != null ? relayPercent(value, denominator) : "N/A";
  const direction = input ? "Input" : "Output";
  const detail = `${direction} 检测丢失 ${lost ?? "N/A"} 包 (${percent(lost)}) · 最终弃包 ${drops ?? "N/A"} 包`;
  const tone: BroadcastTone = drops ? "crit" : lost ? "warn" : denominator && lost === 0 ? "ok" : "idle";
  return { direction, lost, drops, denominator, percent, detail, tone, group: m?.groupDropped != null };
}

// Single-route tiles retain the V4.0.4 priority. Never add counters from opposite directions.
export function channelLossSummary(leg?: LegLiveView): ChannelLossSummary {
  if (!leg) return { text: "N/A", tone: "idle", detail: "最近采样 · SRT 统计不可用" };
  const pair = [directionLoss(leg, true), directionLoss(leg, false)];
  const detail = "最近采样 · " + pair.map(m => m.detail).join(" · ");
  const drop = pair.find(m => m.group && m.drops) ?? pair.find(m => m.drops);
  if (drop) return {
    text: drop.group ? `${drop.direction} Group ${drop.drops}` : `${drop.direction} ${drop.drops} (${drop.percent(drop.drops)})`,
    tone: "crit", detail,
  };
  const ratio = (m: typeof pair[number]) => m.denominator ? (m.lost ?? 0) / m.denominator : -1;
  const worst = pair.filter(m => (m.lost ?? 0) > 0).sort((a, b) => ratio(b) - ratio(a))[0];
  if (worst) return { text: `${worst.direction} ${worst.lost} (${worst.percent(worst.lost)})`, tone: "warn", detail };
  const known = pair.every(m => m.tone === "ok");
  return { text: known ? "0 (0.00%)" : "N/A", tone: known ? "ok" : "idle", detail };
}

export function resolveNodeHost(nodes: { node_id: string; public_ip: string }[], nodeId: string): string {
  const found = nodes.find((n) => n.node_id === nodeId);
  if (found?.public_ip) return found.public_ip;
  if (typeof window !== "undefined" && window.location.hostname) {
    return window.location.hostname;
  }
  return "<服务器IP>";
}

export function auditActionText(action: string): string {
  switch (action) {
    case "safe_single_restart":
    case "restart_channel":
      return "重置信号通道";
    case "start_signal_stream":
      return "启动信号流";
    case "stop_signal_stream":
      return "停止信号流";
    case "update_event_sheet":
      return "保存通道配置";
    case "toggle_expected_active":
      return "切换断流告警";
    case "update_alert_config":
      return "修改告警设置";
    case "test_feishu_alert":
    case "test_feishu":
      return "发送测试飞书";
    case "update_local_node":
      return "更新本机信息";
    case "upsert_peer_node":
      return "添加/编辑服务器";
    case "delete_peer_node":
      return "移除远端服务器";
    default:
      return action;
  }
}

export function faultLayerLabel(layer: string): string {
  switch (layer) {
    case "upstream":
      return "推流段";
    case "downstream":
      return "拉流段";
    case "cloud":
      return "中转服务器";
    case "tunnel":
      return "转发隧道";
    case "path":
      return "成员链路";
    case "app":
      return "应用转发";
    case "media":
      return "媒体流 (TS)";
    default:
      return "整路";
  }
}

export type BroadcastTone = "ok" | "warn" | "crit" | "idle";

export function isGroupAwaitingDownstream(g: SignalGroupLiveView): boolean {
  return (
    g.enabled &&
    g.legs.length > 0 &&
    g.legs.every((l) => l.node_online && l.sample.fault_code === "DOWNSTREAM_OFFLINE")
  );
}

export function groupStatusMeta(g: SignalGroupLiveView): { label: string; tone: BroadcastTone } {
  if (!g.enabled || g.severity === "STOPPED") {
    return { label: "已停止", tone: "idle" };
  }
  if (g.legs.some((l) => !l.node_online || l.sample.fault_code === "NODE_UNREACHABLE" ||
    l.sample.fault_code === "NO_NATIVE_STATS" || l.sample.fault_code === "STATS_STALE")) {
    return severityMeta("TELEMETRY_UNKNOWN");
  }
  if (isGroupAwaitingDownstream(g)) {
    return { label: "待拉流", tone: "warn" };
  }
  if (g.severity === "DEGRADED_SINGLE") {
    const onlineLegs = g.legs.filter((l) => l.node_online);
    if (onlineLegs.some((l) => l.sample.fault_code === "STATS_STALE")) {
      return { label: "遥测过期", tone: "warn" };
    }
    if (onlineLegs.some((l) => l.sample.fault_code === "CLOUD_PROCESS_RESTARTED")) {
      return { label: "通道已重启", tone: "warn" };
    }
    if (onlineLegs.some((l) => l.sample.fault_code === "APP_EGRESS_ERROR")) {
      return { label: "VPS 转发异常", tone: "warn" };
    }
    if (onlineLegs.some((l) => l.sample.src_dropped > 0 || l.sample.dst_dropped > 0)) {
      return { label: "严重丢包", tone: "crit" };
    }
    if (onlineLegs.some((l) => l.sample.fault_code === "TS_CONTINUITY_ERROR")) {
      return { label: "TS连续性异常", tone: "warn" };
    }
    if (onlineLegs.some((l) => l.sample.fault_code === "PATH_MEMBER_DEGRADED")) {
      return { label: "成员异常", tone: "warn" };
    }
  }
  return severityMeta(g.severity);
}

export function severityMeta(sev: string): { label: string; tone: BroadcastTone } {
  switch (sev) {
    case "HEALTHY":
      return { label: "正常", tone: "ok" };
    case "STOPPED":
      return { label: "已停止", tone: "idle" };
    case "DEGRADED_PROTECTED":
      return { label: "有可用路径", tone: "warn" };
    case "DEGRADED_SINGLE":
      return { label: "信号波动", tone: "warn" };
    case "TELEMETRY_UNKNOWN":
      return { label: "遥测未知", tone: "warn" };
    case "CRITICAL_OUTAGE":
      return { label: "转发中断", tone: "crit" };
    default:
      return { label: "待机", tone: "idle" };
  }
}

export function legTone(leg: LegLiveView): BroadcastTone {
  if (leg.sample.fault_code === "STREAM_STOPPED") return "idle";
  if (!leg.node_online) return "warn";
  switch (leg.sample.fault_code) {
    case "HEALTHY":
      return "ok";
    case "IDLE_EXPECTED_OFF":
      return "idle";
    case "DOWNSTREAM_OFFLINE":
    case "PATH_MEMBER_DEGRADED":
    case "APP_EGRESS_ERROR":
    case "TS_CONTINUITY_ERROR":
    case "STATS_STALE":
    case "NODE_UNREACHABLE":
      return "warn";
    case "UPSTREAM_OFFLINE":
    case "CLOUD_PROCESS_DOWN":
      return "crit";
    default:
      return "warn";
  }
}

export function redundancyText(t: string): string {
  switch (t) {
    case "makito_bonding":
      return "单机双路 Bonding";
    case "dual_hardware":
      return "双机热备";
    default:
      return "单路传输";
  }
}
