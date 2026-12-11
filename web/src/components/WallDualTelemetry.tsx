import { channelLossSummary, compactResolution, formatAudioSummary, formatVideoFps, groupStatusMeta, legTone, type BroadcastTone } from "@/api";
import { TallyDot } from "@/components/ui/badge";
import { currentAvailable, currentBitrate, directionAvailable, observedRTT } from "@/lib/broadcastTelemetry";
import { srtDropCount } from "@/lib/historicalTelemetry";
import { cn } from "@/lib/utils";
import type { LegLiveView, SignalGroupLiveView } from "@/types";

export function wallRoutes(group: SignalGroupLiveView) {
  if (group.redundancy_type !== "dual_hardware") return undefined;
  const primary = group.legs.find(leg => leg.role === "primary");
  const backup = group.legs.find(leg => leg.role === "backup");
  return primary && backup ? { primary, backup } : undefined;
}

export type WallPreview = "auto" | "primary" | "backup";

export function wallPreviewLeg(routes: NonNullable<ReturnType<typeof wallRoutes>>, mode: WallPreview) {
  if (mode !== "auto") return routes[mode];
  const { primary, backup } = routes;
  const flowing = (leg: LegLiveView) =>
    leg.sample.src_connected && (currentBitrate(leg, true) ?? 0) >= 0.1;
  return !flowing(primary) && flowing(backup) ? backup : primary;
}

type MetricTone = BroadcastTone | "active";
const valueTone: Record<MetricTone, string> = {
  ok: "text-[#4ADE80]",
  warn: "text-[#FBBF24]",
  crit: "text-[#F87171]",
  idle: "text-[#8B94A5]",
  active: "text-[#E6E9EF]",
};

function routeState(leg: LegLiveView, available: boolean, liveUnavailable: boolean, highRtt: boolean) {
  const s = leg.sample;
  if (liveUnavailable) return { tone: "warn" as const, issue: "遥测未知", unknown: true };
  if (!leg.node_online) return { tone: "warn" as const, issue: "节点遥测不可达", unknown: true };
  if (s.fault_code === "CLOUD_PROCESS_DOWN" || s.fault_code === "STREAM_STOPPED") {
    return { tone: "crit" as const, issue: "引擎未运行", unknown: false };
  }
  if (!available) {
    return { tone: "warn" as const, issue: "遥测未知", unknown: true };
  }
  const inputDrops = srtDropCount(s, true) ?? 0;
  const outputDrops = srtDropCount(s, false) ?? 0;
  const issues = [
    inputDrops > 0 && "入站 SRT 弃包",
    outputDrops > 0 && "出站 SRT 弃包",
    (s.app_send_errs ?? 0) > 0 && "Relay 发送失败",
    (s.app_queue_drops ?? 0) > (s.queue_drop_classes?.waiting_pkts ?? 0) && "Relay 队列丢弃",
  ].filter(Boolean).join(" · ");
  const diagnostic = legTone(leg);
  if (!issues && !highRtt && diagnostic === "ok" &&
      (!directionAvailable(leg, true) || !directionAvailable(leg, false))) {
    return { tone: "warn" as const, issue: "方向遥测不完整", unknown: true };
  }
  const tone: BroadcastTone = issues || diagnostic === "crit" ? "crit" : highRtt ? "warn" : diagnostic;
  const issue = issues || (diagnostic === "warn" || diagnostic === "crit"
    ? s.fault_summary || s.fault_code || "线路状态未知" : highRtt ? "入站 RTT 偏高" : "");
  return { tone, issue, unknown: false };
}

export function wallRouteTelemetry(leg: LegLiveView, enabled: boolean, liveUnavailable: boolean, highRttMs: number) {
  const available = enabled && !liveUnavailable && currentAvailable(leg);
  const input = available && directionAvailable(leg, true) &&
    leg.sample.fault_code !== "STREAM_STOPPED" && leg.sample.fault_code !== "CLOUD_PROCESS_DOWN";
  const mbps = input ? currentBitrate(leg, true) : null;
  const rtt = input ? observedRTT(leg.sample, true) : null;
  const highRtt = rtt != null && rtt >= highRttMs;
  const state = enabled ? routeState(leg, available, liveUnavailable, highRtt)
    : { tone: "idle" as const, issue: "", unknown: false };
  return { leg, input, mbps, rtt, highRtt, state };
}

type RouteTelemetry = ReturnType<typeof wallRouteTelemetry>;

export function wallGroupStatus(group: SignalGroupLiveView, primary: RouteTelemetry, backup: RouteTelemetry) {
  const base = groupStatusMeta(group);
  if (base.tone === "idle") return base;
  const { state: a } = primary;
  const { state: b } = backup;
  if (!a.issue && !b.issue) return base;
  if (!b.issue) return base.tone === "ok" ? { label: a.unknown ? "主路遥测未知" : "主路异常", tone: "warn" as const } : base;
  if (base.label === "待拉流" && primary.leg.sample.fault_code === "DOWNSTREAM_OFFLINE" &&
      backup.leg.sample.fault_code === "DOWNSTREAM_OFFLINE" && a.tone !== "crit" && b.tone !== "crit" &&
      !primary.highRtt && !backup.highRtt && !a.unknown && !b.unknown) return base;
  if (a.unknown && b.unknown) return { label: "主备遥测未知", tone: "warn" as const };
  const label = b.unknown ? "备路遥测未知" : a.issue ? "主备异常" : "备路异常";
  return { label, tone: base.tone === "crit" ? "crit" as const : "warn" as const };
}

function RouteRow({ route }: { route: RouteTelemetry }) {
  const { leg, input, mbps, rtt, highRtt, state } = route;
  const role = leg.role === "backup" ? "Backup" : "Primary";
  const video = formatVideoFps(input ? leg : undefined);
  const audio = formatAudioSummary(input ? leg : undefined);
  const sample = leg.sample;
  const resolution = compactResolution(sample.video_resolution);
  const videoValue = resolution && video.text.endsWith(" fps")
    ? resolution + video.text.slice(0, -4) : video.text === "-" ? null : resolution || video.text;
  const audioChannel = sample.audio_channels === "stereo" ? "2CH"
    : sample.audio_channels === "mono" ? "1CH" : sample.audio_channels;
  const audioValue = audio.tone === "ok" && (sample.audio_codec || audioChannel)
    ? [sample.audio_codec?.toUpperCase(), audioChannel].filter(Boolean).join(" ") : audio.compactFullText;
  const loss = channelLossSummary(input ? leg : undefined);
  const node = leg.node_name || leg.node_id;

  return <tr data-testid="wall-route" data-route={leg.role} data-node={leg.node_id} data-channel={leg.channel_id}
    data-tone={state.tone} className="h-[26px] border-t border-[#1C2029]">
    <th scope="row" title={`${role} · ${node} (${leg.node_id}/${leg.channel_id})${state.issue ? " · " + state.issue : ""}`}>
      <div className="flex min-w-0 items-center gap-1">
        <TallyDot tone={state.tone} className="h-1.5 w-1.5 shrink-0" />
        <span className="shrink-0 text-[#E6E9EF]">{role}</span>
        {state.issue && <span data-testid="wall-route-issue" aria-label={state.issue}
          className={cn("shrink-0 font-bold", valueTone[state.tone])}>!</span>}
        <span className="min-w-0 truncate text-[#8B94A5]">{node}</span>
      </div>
    </th>
    <Metric name="bitrate" value={mbps == null ? null : `${mbps.toFixed(2)} Mb/s`}
      tone={mbps != null && mbps < 0.1 && sample.fault_code === "UPSTREAM_OFFLINE" ? "crit" : mbps ? "active" : "idle"} />
    <Metric name="video" value={videoValue} title={video.tooltip} />
    <Metric name="audio" value={audioValue} title={audio.tooltip} tone={audio.tone === "warn" ? "warn" : "active"} />
    <Metric name="loss" value={loss.text} tone={loss.tone} title={loss.detail} />
    <Metric name="rtt" value={rtt == null ? null : `${rtt.toFixed(0)} ms`}
      tone={highRtt ? "warn" : "active"} />
  </tr>;
}

function Metric({ name, value, title, tone = "active" }: {
  name: string;
  value: string | null;
  title?: string;
  tone?: MetricTone;
}) {
  const known = value != null && value !== "N/A" && value !== "-" && value !== "探测中";
  return <td data-metric={name} data-tone={known ? tone : "idle"} title={title ?? value ?? undefined}
    className={cn("truncate", valueTone[known ? tone : "idle"])}>{known ? value : "N/A"}</td>;
}

export function WallDualTelemetry({ primary, backup, compact }: {
  primary: RouteTelemetry;
  backup: RouteTelemetry;
  compact: boolean;
}) {
  return <table data-testid="wall-telemetry-strip" aria-label="主备线路入站统计"
    className={cn("wall-route-table w-full shrink-0 table-fixed border-t border-[#1A1E26] bg-[#0D0F13]",
      compact && "wall-route-table-compact")}>
    <colgroup>
      <col className="w-[24%]" /><col className="w-[17%]" /><col className="w-[18%]" />
      <col className="w-[15%]" /><col className="w-[13%]" /><col className="w-[13%]" />
    </colgroup>
    <thead className="text-[#8B94A5]">
      <tr>
        <th scope="col">线路 · 入站</th>
        <th scope="col" title="当前入站媒体码率">码率</th>
        <th scope="col" title="当前可观测的入站视频">视频</th>
        <th scope="col" title="当前可观测的入站音频">音频</th>
        <th scope="col" title="最近一次有效采样的入站 SRT 检测丢失率">丢包率</th>
        <th scope="col" title="当前入站 SRT 会话 RTT">RTT</th>
      </tr>
    </thead>
    <tbody>
      <RouteRow route={primary} />
      <RouteRow route={backup} />
    </tbody>
  </table>;
}
