import { directionLoss, compactResolution, formatAudioSummary, formatVideoFps, groupStatusMeta, legTone, roleLabel, type BroadcastTone } from "@/api";
import { TallyDot } from "@/components/ui/badge";
import { abnormalQueueDrops, currentAvailable, currentBitrate, currentObservations, currentRTT, directionAvailable, isHighRTT, isLiveSample, successfulConnections } from "@/lib/broadcastTelemetry";
import { srtRetransCount } from "@/lib/historicalTelemetry";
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

function linkReading(leg: LegLiveView, input: boolean, threshold: number, observations: ReturnType<typeof currentObservations>) {
  const has = (key: string) => observations?.has((input ? "input_" : "output_") + key);
  if (has("unavailable") || !directionAvailable(leg, input)) return null;
  const s = leg.sample;
  const loss = directionLoss(leg, input);
  const mbps = currentBitrate(leg, input);
  const rtt = currentRTT(leg, input);
  const highRtt = has("rtt") || isHighRTT(rtt, threshold);
  const connected = input ? s.src_connected : s.dst_connected;
  const offline = s.fault_code === (input ? "UPSTREAM_OFFLINE" : "DOWNSTREAM_OFFLINE");
  const degraded = s.fault_code === (input ? "UPSTREAM_DEGRADED" : "DOWNSTREAM_DEGRADED");
  const previous = offline && !connected && !has("waiting") && !has("interruption") ? successfulConnections(s, input) : undefined;
  const interrupted = has("interruption") || (previous ?? 0) > 0;
  const waiting = has("waiting") || previous === 0;
  const absent = interrupted ? "连接中断" : waiting ? (input ? "等待推流" : "待拉流") :
    has("idle") ? "已连接无流量" : offline ? (connected ? "无流量" : "未连接") : "";
  // Only the node knows which configured quality threshold was reached.
  const quality = has("quality");
  const retrans = quality ? srtRetransCount(s, input) : null;
  const dropped = loss.drops || has("drop") || has("group_drop");
  const flags = [
    absent,
    dropped && (loss.drops ? `弃包 ${loss.drops}` : "最终弃包"),
    loss.lost && `检测丢失 ${loss.lost} 包 (${loss.percent(loss.lost)})`,
    retrans && `重传 ${retrans} 包`,
    quality && !loss.lost && !retrans && "丢包或重传异常",
    highRtt && (rtt == null ? "RTT 偏高" : `RTT ${rtt.toFixed(0)} ms`),
    has("latency_risk") && "时延余量风险",
    has("path") && "成员路径异常",
  ].filter(Boolean);
  if (degraded && (!observations || !flags.length)) flags.push("链路波动");
  const tone: MetricTone = dropped || interrupted || (offline && input && !waiting) ? "crit" : flags.length ? "warn" : "active";
  const text = flags.join(" · ") || (s.fault_code === "IDLE_EXPECTED_OFF" ? "待机" : !connected ? "未连接" :
    [mbps != null && `${mbps.toFixed(2)} Mb/s`, rtt != null && `${rtt.toFixed(0)} ms`].filter(Boolean).join(" · ") || "N/A");
  // Input Lost already has its own visible metric. Output has no separate wall column.
  const issue = absent || degraded || quality || dropped || highRtt || has("latency_risk") || has("path") ||
    ((!input || !loss.denominator) && loss.lost);
  return { loss, mbps, rtt, highRtt, text, tone, waiting, interrupted, issue: issue ? text : "" };
}

export function wallRouteTelemetry(leg: LegLiveView, group: SignalGroupLiveView, liveUnavailable: boolean, highRttMs: number) {
  const s = leg.sample;
  const observations = group.enabled && !liveUnavailable ? currentObservations(leg) : undefined;
  const stopped = s.fault_code === "CLOUD_PROCESS_DOWN" || observations?.has("relay_interruption");
  const unavailable = !group.enabled ? "已停止" : liveUnavailable ? "实时遥测中断" :
    !leg.node_online || s.fault_code === "NODE_UNREACHABLE" ? "节点遥测不可达" :
    s.stats_stale || s.stats_status === "stale" || s.fault_code === "STATS_STALE" ? "遥测过期" :
    !isLiveSample(leg) ? "遥测未知" :
    s.fault_code === "STREAM_STOPPED" || observations?.has("planned_stop") ? "已停止" :
    observations?.has("relay_inactive") || (!group.expected_active && stopped) ? "待机" :
    stopped ? "引擎未运行" :
    // NO_NATIVE_STATS can describe just one direction on a fresh, valid node.
    !currentAvailable(leg) || observations?.has("telemetry_unavailable") ? "遥测未知" : "";
  const idle = unavailable === "已停止" || unavailable === "待机";
  const ingress = unavailable ? null : linkReading(leg, true, highRttMs, observations);
  const egress = unavailable ? null : linkReading(leg, false, highRttMs, observations);
  const failures = s.app_send_errs ?? 0;
  const { waiting, abnormal: drops } = abnormalQueueDrops(s);
  const relayErrors = [
    failures && `发送失败 ${failures}`, drops && `队列丢弃 ${drops}`,
    s.app_rx_errors && `接收失败 ${s.app_rx_errors}`,
    s.app_connect_errors && `出站连接失败 ${s.app_connect_errors}`,
  ].filter(Boolean).join(" · ");
  const relayIssue = unavailable ? "" : [
    relayErrors,
    observations?.has("relay_io") && !failures && !s.app_rx_errors && !s.app_connect_errors && "收发接口异常",
    observations?.has("relay_queue") && !drops && "队列丢弃",
    (observations?.has("relay_udp") || s.fault_code === "CLOUD_UDP_BUF_DROP") && "UDP 缓冲异常",
    (observations?.has("relay_restart") || s.fault_code === "CLOUD_PROCESS_RESTARTED") && "引擎重启",
  ].filter(Boolean).join(" · ") || (s.fault_code === "APP_EGRESS_ERROR" ? s.fault_summary || "转发异常" : "");
  const relayCritical = !!relayIssue && !!(relayErrors || observations?.has("relay_queue") ||
    observations?.has("relay_io") || s.fault_code === "APP_EGRESS_ERROR");
  const relay = relayIssue || (waiting ? `待拉流丢弃 ${waiting}` :
    s.app_sent_pkts != null ? `本机已提交 ${s.app_sent_pkts} 条` :
    s.app_send_errs != null && s.app_queue_drops != null ? "发送失败 0 · 队列丢弃 0" : "N/A");
  const diagnostic = ingress?.waiting && s.fault_code === "UPSTREAM_OFFLINE" ? "warn" : legTone(leg);
  const flags = [
    ingress?.issue && "入站 " + ingress.issue,
    relayIssue && "转发 " + relayIssue,
    egress?.issue && "出站 " + egress.issue,
    !ingress && "入站遥测未知", !egress && "出站遥测未知",
  ].filter(Boolean);
  const fallback = diagnostic === "warn" || diagnostic === "crit" ? s.fault_summary || s.fault_code : "";
  const pathCovered = s.fault_code === "PATH_MEMBER_DEGRADED" && (observations?.has("input_path") || observations?.has("output_path"));
  const additional = !unavailable && !pathCovered && fallback && (!flags.length ||
    !["NO_NATIVE_STATS", "DOWNSTREAM_OFFLINE", "UPSTREAM_OFFLINE", "DOWNSTREAM_DEGRADED", "UPSTREAM_DEGRADED",
      "APP_EGRESS_ERROR", "CLOUD_UDP_BUF_DROP", "CLOUD_PROCESS_RESTARTED"].includes(s.fault_code))
    ? fallback : "";
  const issue = idle ? "" : unavailable || [...flags, additional].filter(Boolean).join(" · ");
  const confirmed = ingress?.issue || egress?.issue || relayIssue;
  const unknown = unavailable ? !idle && unavailable !== "引擎未运行" : !confirmed && (!ingress || !egress);
  const critical = relayCritical || ingress?.tone === "crit" || egress?.tone === "crit" || diagnostic === "crit";
  const tone: BroadcastTone = idle ? "idle" : unavailable ? unknown ? "warn" : "crit" :
    critical ? "crit" : issue ? "warn" : diagnostic;
  const locations = [ingress?.issue && "入", relayIssue && "转", egress?.issue && "出"].filter(Boolean);
  const tag = locations.length > 1 ? locations.join("·") : egress?.issue ? "OUT" :
    ingress?.issue ? "IN" : relayIssue ? "转发" : unknown ? "?" : "!";
  const relayTone: MetricTone = relayCritical ? "crit" : relayIssue ? "warn" : "active";
  const onlyWaiting = !relayIssue && !additional && ingress && egress &&
    (!ingress.issue || ingress.waiting) && (!egress.issue || egress.waiting);
  const waitingFor = onlyWaiting && ingress.waiting ? "待推流" : onlyWaiting && egress.waiting ? "待拉流" : "";
  return { leg, ingress, egress, relay, relayTone, unavailable, additional, state: { issue, tone, unknown, tag, waitingFor } };
}

type RouteTelemetry = ReturnType<typeof wallRouteTelemetry>;

export function wallGroupStatus(group: SignalGroupLiveView, primary: RouteTelemetry | undefined, backup?: RouteTelemetry) {
  const base = groupStatusMeta(group);
  if (!primary || !group.enabled || group.severity === "STOPPED") return base;
  const { state: a } = primary;
  const b = backup?.state;
  if (!a.issue && !b?.issue) {
    if (a.tone === "idle" && (!b || b.tone === "idle")) return { label: "待机", tone: "idle" as const };
    return base;
  }
  if (a.waitingFor && (!b || b.waitingFor === a.waitingFor)) return { label: a.waitingFor, tone: "warn" as const };
  if (!b) {
    if (primary.egress?.interrupted) return { label: "出站中断", tone: "crit" as const };
    if (a.unknown || base.tone === "ok" || base.tone === "idle" || base.label === "待拉流") {
      return { label: a.unknown ? "遥测未知" : "线路异常", tone: a.tone };
    }
    return base;
  }
  if (!b.issue) {
    if (a.waitingFor) return { label: "主路" + a.waitingFor, tone: "warn" as const };
    if (a.unknown) return { label: base.tone === "ok" ? "主路遥测未知" : "遥测未知", tone: "warn" as const };
    return base.tone === "ok" || base.tone === "idle" ? { label: "主路异常", tone: "warn" as const } : base;
  }
  if (!a.issue && b.waitingFor) return { label: "备路" + b.waitingFor, tone: "warn" as const };
  if (a.unknown && b.unknown) return { label: "主备遥测未知", tone: "warn" as const };
  if (!a.unknown && a.issue && b.unknown) {
    return {
      label: a.tone === "crit" ? "主路中断 · 备路遥测未知" : "主路异常 · 备路遥测未知",
      tone: "warn" as const,
    };
  }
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
    {readings.map(({ leg, ingress, egress, relay, relayTone, unavailable, additional, state }) => {
      const role = roleLabel(leg.role);
      const cells = [
        { label: "入站", text: ingress?.text, tone: ingress?.tone },
        { label: "转发", text: relay, tone: relayTone },
        { label: "出站", text: egress?.text, tone: egress?.tone },
      ];
      return <button type="button" key={`${leg.node_id}\0${leg.channel_id}`}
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
      tone={mbps != null && mbps < 0.1 && sample.fault_code === "UPSTREAM_OFFLINE" && !input?.waiting ? "crit" : mbps ? "active" : "idle"} />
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
