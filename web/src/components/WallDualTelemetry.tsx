import { directionLoss, compactResolution, formatAudioSummary, formatVideoFps, groupStatusMeta, legTone, type BroadcastTone } from "@/api";
import { TallyDot } from "@/components/ui/badge";
import { currentAvailable, currentBitrate, directionAvailable, observedRTT } from "@/lib/broadcastTelemetry";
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

function linkReading(leg: LegLiveView, input: boolean, threshold: number) {
  if (!directionAvailable(leg, input)) return null;
  const s = leg.sample;
  const loss = directionLoss(leg, input);
  const mbps = currentBitrate(leg, input);
  const rtt = observedRTT(s, input);
  const highRtt = rtt != null && rtt >= threshold;
  const connected = input ? s.src_connected : s.dst_connected;
  const offline = s.fault_code === (input ? "UPSTREAM_OFFLINE" : "DOWNSTREAM_OFFLINE");
  const degraded = s.fault_code === (input ? "UPSTREAM_DEGRADED" : "DOWNSTREAM_DEGRADED");
  const flags = [
    offline && (connected ? "无流量" : input ? "未连接" : leg.target_addr ? "未连接" : "待拉流"),
    loss.drops && `弃包 ${loss.drops}`,
    loss.lost && `检测丢失 ${loss.lost} 包 (${loss.percent(loss.lost)})`,
    highRtt && `RTT ${rtt.toFixed(0)} ms`,
    degraded && "链路波动",
  ].filter(Boolean);
  const tone: MetricTone = loss.drops || (offline && input) ? "crit" : flags.length ? "warn" : "active";
  const text = flags.join(" · ") || (!connected ? "未连接" :
    [mbps != null && `${mbps.toFixed(2)} Mb/s`, rtt != null && `${rtt.toFixed(0)} ms`].filter(Boolean).join(" · ") || "N/A");
  // Input Lost already has its own visible metric. Output has no separate wall column.
  const issue = offline || degraded || loss.drops || highRtt || ((!input || !loss.denominator) && loss.lost);
  return { loss, mbps, rtt, highRtt, text, tone, issue: issue ? text : "" };
}

export function wallRouteTelemetry(leg: LegLiveView, enabled: boolean, liveUnavailable: boolean, highRttMs: number) {
  const s = leg.sample;
  const stopped = s.fault_code === "STREAM_STOPPED" || s.fault_code === "CLOUD_PROCESS_DOWN";
  const unavailable = !enabled ? "已停止" : liveUnavailable ? "实时遥测中断" :
    !leg.node_online || s.fault_code === "NODE_UNREACHABLE" ? "节点遥测不可达" :
    stopped ? "引擎未运行" : s.stats_stale || s.fault_code === "STATS_STALE" ? "遥测过期" :
    // NO_NATIVE_STATS can describe just one direction on a fresh, valid node.
    !currentAvailable(leg) || (s.fault_code === "NO_NATIVE_STATS" && s.process_state !== "running") ? "遥测未知" : "";
  const ingress = unavailable ? null : linkReading(leg, true, highRttMs);
  const egress = unavailable ? null : linkReading(leg, false, highRttMs);
  const failures = s.app_send_errs ?? 0;
  const waiting = s.queue_drop_classes?.waiting_pkts ?? 0;
  const drops = Math.max(0, (s.app_queue_drops ?? 0) - waiting);
  const relayErrors = [
    failures && `发送失败 ${failures}`, drops && `队列丢弃 ${drops}`,
    s.app_rx_errors && `接收失败 ${s.app_rx_errors}`,
    s.app_connect_errors && `出站连接失败 ${s.app_connect_errors}`,
  ].filter(Boolean).join(" · ");
  const relayIssue = unavailable ? "" : relayErrors ||
    (s.fault_code === "APP_EGRESS_ERROR" ? s.fault_summary || "转发异常" : "");
  const relay = relayIssue || (waiting ? `待拉流丢弃 ${waiting}` :
    s.app_sent_pkts != null ? `本机已提交 ${s.app_sent_pkts} 条` :
    s.app_send_errs != null && s.app_queue_drops != null ? "发送失败 0 · 队列丢弃 0" : "N/A");
  const diagnostic = legTone(leg);
  const flags = [
    ingress?.issue && "入站 " + ingress.issue,
    relayIssue && "转发 " + relayIssue,
    egress?.issue && "出站 " + egress.issue,
    !ingress && "入站遥测未知", !egress && "出站遥测未知",
  ].filter(Boolean);
  const fallback = diagnostic === "warn" || diagnostic === "crit" ? s.fault_summary || s.fault_code : "";
  const additional = !unavailable && fallback && (!flags.length ||
    !["NO_NATIVE_STATS", "DOWNSTREAM_OFFLINE", "UPSTREAM_OFFLINE", "DOWNSTREAM_DEGRADED", "UPSTREAM_DEGRADED", "APP_EGRESS_ERROR"].includes(s.fault_code))
    ? fallback : "";
  const issue = !enabled ? "" : unavailable || [...flags, additional].filter(Boolean).join(" · ");
  const unknown = unavailable ? enabled && unavailable !== "引擎未运行" : !ingress || !egress;
  const critical = relayIssue || ingress?.tone === "crit" || egress?.tone === "crit" || diagnostic === "crit";
  const tone: BroadcastTone = !enabled ? "idle" : unavailable ? unknown ? "warn" : "crit" :
    critical ? "crit" : issue ? "warn" : diagnostic;
  const locations = [ingress?.issue && "入", relayIssue && "转", egress?.issue && "出"].filter(Boolean);
  const tag = locations.length > 1 ? locations.join("·") : egress?.issue ? "OUT" :
    ingress?.issue ? "IN" : relayIssue ? "转发" : unknown ? "?" : "!";
  return { leg, ingress, egress, relay, relayIssue, unavailable, additional, state: { issue, tone, unknown, tag } };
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
      !primary.ingress?.highRtt && !backup.ingress?.highRtt && !a.unknown && !b.unknown) return base;
  if (a.unknown && b.unknown) return { label: "主备遥测未知", tone: "warn" as const };
  const label = b.unknown ? "备路遥测未知" : a.issue ? "主备异常" : "备路异常";
  return { label, tone: base.tone === "crit" ? "crit" as const : "warn" as const };
}

export function LiveRouteSummary({ readings, selected, onSelect }: {
  readings: RouteTelemetry[];
  selected: LegLiveView;
  onSelect: (leg: LegLiveView) => void;
}) {
  return <section data-testid="live-routes" className="mb-2 overflow-hidden rounded-md border border-[#292e38] bg-[#111316] text-[12px] leading-snug tabular-nums">
    <div className="flex flex-wrap items-center gap-x-3 px-3 py-1.5 text-[#aab4c3]">
      <strong className="text-[#e6e9ef]">线路定位</strong>
      <span>最近采样 · 发送端 → VPS → 接收端</span>
      {readings.length > 1 && <span className="ml-auto">点击线路查看下方详情</span>}
    </div>
    {readings.map(({ leg, ingress, egress, relay, relayIssue, unavailable, additional, state }) => {
      const role = leg.role === "primary" ? "主路" : leg.role === "backup" ? "备路" : "单路";
      const cells = [
        { label: "入站", text: ingress?.text, tone: ingress?.tone },
        { label: "转发", text: relay, tone: relayIssue ? "crit" as const : "active" as const },
        { label: "出站", text: egress?.text, tone: egress?.tone },
      ];
      return <button type="button" key={JSON.stringify([leg.node_id, leg.channel_id])}
        data-role={leg.role} aria-pressed={selected === leg} onClick={() => onSelect(leg)}
        className={cn("grid w-full min-w-0 items-center gap-x-4 gap-y-1 border-t border-[#242932] px-3 py-2 text-left hover:bg-[#1c222c] lg:grid-cols-[minmax(0,0.7fr)_repeat(3,minmax(0,1fr))]",
          selected === leg && "bg-[#171e28] shadow-[inset_2px_0_#78baff]")}>
        <span className="flex min-w-0 items-center gap-1.5 font-medium" title={leg.node_id + " / " + leg.channel_id}>
          <TallyDot tone={state.tone} className="h-2 w-2 shrink-0" />
          <span className="break-all">{role} · {leg.node_name || leg.node_id}</span>
        </span>
        {unavailable ? <span className={cn("lg:col-span-3", valueTone[state.tone])}>{unavailable}
          {state.unknown && " · 请检查节点和管理连接，媒体状态未知"}</span> :
          cells.map(cell => <span key={cell.label} className="flex items-baseline gap-2">
            <span className="shrink-0 text-[#aab4c3]">{cell.label}</span>
            <span className={valueTone[cell.tone ?? "warn"]}>{cell.text ?? "遥测未知"}</span>
          </span>)}
        {additional && <span className={cn("break-words lg:col-span-3 lg:col-start-2", valueTone[state.tone])}>{additional}</span>}
      </button>;
    })}
  </section>;
}

function RouteRow({ route }: { route: RouteTelemetry }) {
  const { leg, ingress: input, state } = route;
  const { mbps, rtt, highRtt, loss } = input ?? {};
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
  const node = leg.node_name || leg.node_id;

  return <tr data-testid="wall-route" data-route={leg.role} data-node={leg.node_id} data-channel={leg.channel_id}
    data-tone={state.tone} className="h-[26px] border-t border-[#1C2029]">
    <th scope="row" title={`${role} · ${node} (${leg.node_id}/${leg.channel_id})${state.issue ? " · " + state.issue : ""}`}>
      <div className="flex min-w-0 items-center gap-1">
        <TallyDot tone={state.tone} className="h-1.5 w-1.5 shrink-0" />
        <span className="shrink-0 text-[#E6E9EF]">{role}</span>
        {state.issue && <span data-testid="wall-route-issue" aria-label={state.issue}
          className={cn("shrink-0 font-bold", valueTone[state.tone])}>{state.tag}</span>}
        <span className="min-w-0 truncate text-[#8B94A5]">{node}</span>
      </div>
    </th>
    <Metric name="bitrate" value={mbps == null ? null : `${mbps.toFixed(2)} Mb/s`}
      tone={mbps != null && mbps < 0.1 && sample.fault_code === "UPSTREAM_OFFLINE" ? "crit" : mbps ? "active" : "idle"} />
    <Metric name="video" value={videoValue} title={video.tooltip} />
    <Metric name="audio" value={audioValue} title={audio.tooltip} tone={audio.tone === "warn" ? "warn" : "active"} />
    <Metric name="loss" value={loss?.percent(loss.lost) ?? null} tone={loss?.tone}
      title={loss && "最近采样 · " + loss.detail} />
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
