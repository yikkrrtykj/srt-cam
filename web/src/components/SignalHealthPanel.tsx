import { ArrowRight, Lock, RotateCcw } from "lucide-react";
import type { BondingGroupStatus, BondingMemberStatus, LegLiveView, SignalGroupLiveView } from "@/types";
import { formatUptime, legTone, type BroadcastTone } from "@/api";
import { StatusBadge, TallyDot } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { cn } from "@/lib/utils";

export interface LegWindowStats {
  maxRestarts: number;
  udpDrops: number;
}

interface Props {
  group: SignalGroupLiveView;
  legStats?: Record<string, LegWindowStats>;
  highRttMs?: number;
  onRestartLeg?: (leg: LegLiveView) => void;
}

function roleLabel(role: string): string {
  if (role === "primary") return "主路";
  if (role === "backup") return "备路";
  return "单路";
}

function connBadge(connected: boolean, mbps: number, awaiting = false): { label: string; tone: BroadcastTone } {
  if (connected && mbps >= 0.1) return { label: "正常", tone: "ok" };
  if (awaiting) return { label: "待拉流", tone: "warn" };
  if (connected) return { label: "待机", tone: "idle" };
  return { label: "断开", tone: "crit" };
}

function barColor(level: "ok" | "warn" | "crit" | "idle"): string {
  if (level === "crit") return "bg-[#EF4444]";
  if (level === "warn") return "bg-[#F59E0B]";
  if (level === "ok") return "bg-[#22C55E]";
  return "bg-[#38404F]";
}

function textTone(tone: BroadcastTone): string {
  if (tone === "crit") return "text-[#F87171]";
  if (tone === "warn") return "text-[#FBBF24]";
  if (tone === "ok") return "text-[#4ADE80]";
  return "text-[#98A1B0]";
}

function formatBufBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return "-";
  if (bytes >= 1024 * 1024) {
    const mb = bytes / (1024 * 1024);
    return Number.isInteger(mb) ? `${mb} MB` : `${mb.toFixed(1)} MB`;
  }
  return `${Math.round(bytes / 1024)} KB`;
}

function bondingModeLabel(mode?: string): string {
  if (!mode) return "";
  const m = mode.toLowerCase();
  if (m === "broadcast") return "双发合流";
  if (m === "backup" || m === "mainbackup") return "主备模式";
  if (m === "balancing") return "负载均衡";
  return mode;
}

function memberStatusMeta(status: string): { label: string; tone: BroadcastTone } {
  const st = status.toLowerCase();
  if (st === "running") return { label: "传输中", tone: "ok" };
  if (st === "idle") return { label: "待命", tone: "idle" };
  if (st === "pending") return { label: "建链中", tone: "warn" };
  return { label: "断开", tone: "crit" };
}

function BondingGroupStrip({
  label,
  group,
  fallbackMembers,
  fallbackMode,
}: {
  label: string;
  group?: BondingGroupStatus;
  fallbackMembers?: BondingMemberStatus[];
  fallbackMode?: string;
}) {
  const members = group?.members ?? fallbackMembers ?? [];
  const mode = group?.mode || fallbackMode;
  if (!group?.enabled && members.length === 0) return null;

  const isEgress = group?.direction === "egress";
  const onlineCount = members.filter((m) => m.status.toLowerCase() === "running").length;
  const native = group?.native_group;
  const nativeDrop = native?.group_drop_pkts;
  const remoteUnsupported = group?.native_group?.remote_rcv_stats_status === "unsupported";

  return (
    <div className="border-t border-[#1E222B] bg-[#0D1014] px-3.5 py-2.5">
      <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2 text-[11px]">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-medium text-[#98A1B0]">
            SRT Bonding 成员链路 · {label}
            {mode ? `（${bondingModeLabel(mode)}）` : ""}
          </span>
          {group && native?.supported && native.valid !== false && (
            <span className="tabular text-[#6F7889]">
              组去重 {group.native_group.unique_mbps.toFixed(2)} Mb/s · 物理路径合计{" "}
              {group.path_total_mbps.toFixed(2)} Mb/s
              {typeof nativeDrop === "number" && (
                <>
                  {" "}
                  ·{" "}
                  <span className={nativeDrop > 0 ? "text-[#F87171]" : "text-[#98A1B0]"}>
                    {isEgress ? "本机组发送弃包" : "本机组接收弃包"} {nativeDrop}
                  </span>
                </>
              )}
              {group.path_total_dropped > 0 && (
                <span className="text-[#FBBF24]"> · 路径弃包 {group.path_total_dropped}</span>
              )}
            </span>
          )}
          {isEgress && remoteUnsupported && (
            <span className="rounded border border-[#2A2F3A] bg-[#151820] px-1.5 py-0.5 text-[10px] text-[#8B94A5]">
              待接收端确认
            </span>
          )}
        </div>
        <span className="tabular text-[#6F7889]">
          在线 {onlineCount} / {members.length}
        </span>
      </div>
      <div className="grid grid-cols-1 md:grid-cols-2 gap-1.5">
        {members.map((m, idx) => {
          const st = memberStatusMeta(m.status);
          const showRtt = m.rtt_valid !== undefined ? m.rtt_valid && m.rtt_ms > 0 : m.rtt_ms > 0;
          return (
            <div
              key={`${label}-${m.token}-${idx}`}
              className="flex items-center justify-between gap-2 rounded border border-[#1E222B] bg-[#13161B] px-2.5 py-1.5 text-[11px]"
            >
              <div className="flex items-center gap-2 min-w-0">
                <StatusBadge tone={st.tone}>{st.label}</StatusBadge>
                <span className="tabular text-[#E6E9EF] truncate">
                  成员 #{idx + 1} · {m.peer_ip || `SID ${m.token}`}
                </span>
                {(m.weight ?? 0) > 0 && (
                  <span className="tabular text-[10px] text-[#757E8F]">W{m.weight}</span>
                )}
              </div>
              <div className="tabular flex items-center gap-2.5 text-[#98A1B0] shrink-0">
                <span className="text-[#E6E9EF]">{m.mbps.toFixed(2)} M</span>
                <span>{showRtt ? `${m.rtt_ms.toFixed(0)}ms` : "-"}</span>
                <span className={m.dropped > 0 ? "text-[#F87171]" : "text-[#757E8F]"} title="成员会话累计丢包/弃包">
                  累计 丢{m.lost}/弃{m.dropped}
                </span>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

export function SignalHealthPanel({ group, legStats, highRttMs, onRestartLeg }: Props) {
  const rttThreshold = highRttMs && highRttMs > 0 ? Math.round(highRttMs) : 250;
  const rttWarnThreshold = Math.round(rttThreshold * 0.75);

  return (
    <div className="space-y-3">
      {group.legs.map((leg) => {
        const s = leg.sample;
        const key = `${leg.node_id}/${leg.channel_id}`;
        const tone = legTone(leg);
        const srcFlowing = s.src_mbps >= 0.1;
        const dstFlowing = s.dst_mbps >= 0.1;

        const win = legStats?.[key];
        const restarts = win ? Math.max(win.maxRestarts, s.restart_count) : s.restart_count;
        const udpDrops = win ? win.udpDrops : leg.host.udp_rcvbuf_errors;

        // Haivision 4×RTT buffer margin rule
        const hasTSBPD = s.src_tsbpd_ms > 0;
        const fourXRTT = s.src_rtt_ms * 4;
        const marginLevel: "ok" | "warn" | "crit" | "idle" =
          hasTSBPD && srcFlowing && fourXRTT > s.src_tsbpd_ms ? "warn" : "idle";

        const dstRttPct = Math.min(100, Math.round((s.dst_rtt_ms / rttThreshold) * 100));
        const dstRttLevel: "ok" | "warn" | "crit" | "idle" =
          !dstFlowing || s.dst_rtt_ms <= 0
            ? "idle"
            : s.dst_rtt_ms >= rttThreshold
            ? "crit"
            : s.dst_rtt_ms >= rttWarnThreshold
            ? "warn"
            : "ok";

        const statsUnknown = s.fault_code === "NO_NATIVE_STATS" || s.fault_code === "STATS_STALE";
        const unknownBadge = { tone: "warn" as const, label: "待确认" };
        const srcBadge = statsUnknown ? unknownBadge : connBadge(s.src_connected, s.src_mbps);
        const dstBadge = statsUnknown ? unknownBadge : connBadge(s.dst_connected, s.dst_mbps, s.fault_code === "DOWNSTREAM_OFFLINE");

        const hasBufInfo = (s.src_buf_req_bytes ?? 0) > 0 || (s.dst_buf_req_bytes ?? 0) > 0;
        const bufReq = Math.max(s.src_buf_req_bytes ?? 0, s.dst_buf_req_bytes ?? 0);
        const bufEffCandidates = [s.src_buf_eff_bytes ?? 0, s.dst_buf_eff_bytes ?? 0].filter((v) => v > 0);
        const bufEff = bufEffCandidates.length > 0 ? Math.min(...bufEffCandidates) : 0;
        const drops = s.queue_drop_classes;
        const waitingDrops = drops?.waiting_pkts ?? 0;
        const abnormalDrops = (s.app_queue_drops ?? 0) - waitingDrops;
        const appErrs =
          (s.app_send_errs ?? 0) +
          abnormalDrops +
          (s.app_connect_errors ?? 0) +
          (s.app_rx_errors ?? 0);
        const hasIngestBonding = Boolean(s.ingest_bonding?.enabled);
        const hasEgressBonding = Boolean(s.egress_bonding?.enabled);
        const showLegacyBonding = !hasIngestBonding && !hasEgressBonding && (s.bonding_members?.length ?? 0) > 0;

        const showIngestPathRate =
          (s.ingest_path_mbps ?? 0) > 0 && s.src_mbps > 0 && (s.ingest_path_mbps ?? 0) > s.src_mbps * 1.15;
        const showEgressPathRate =
          (s.egress_path_mbps ?? 0) > 0 && s.dst_mbps > 0 && (s.egress_path_mbps ?? 0) > s.dst_mbps * 1.15;

        return (
          <div
            key={key}
            className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden"
          >
            {/* Leg Top Bar */}
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#1E222B] bg-[#14171C] px-3.5 py-2">
              <div className="flex flex-wrap items-center gap-2">
                <TallyDot tone={tone} />
                <span className="text-[12.5px] font-medium text-[#F1F3F6]">
                  {roleLabel(leg.role)}
                  {leg.carrier ? ` · ${leg.carrier}` : ""}
                </span>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <span className="rounded border border-[#262B35] bg-[#191C22] px-1.5 py-0.5 text-[10.5px] text-[#98A1B0]">
                      SRT 原生引擎
                    </span>
                  </TooltipTrigger>
                  <TooltipContent>
                    {s.engine_version
                      ? `数据面引擎：${s.engine_version}${s.instance_id ? ` · 实例 #${s.instance_id.slice(0, 8)}` : ""}`
                      : "Rust + libsrt 原生零跳转发引擎"}
                  </TooltipContent>
                </Tooltip>
                {s.stats_stale && (
                  <span className="tabular rounded border border-[#5B4016] bg-[#251C0D] px-1.5 py-0.5 text-[10.5px] text-[#FBBF24]">
                    遥测过期 {((s.stats_age_ms ?? 0) / 1000).toFixed(1)}s
                  </span>
                )}
                {!s.stats_stale && s.fault_code === "NO_NATIVE_STATS" && s.process_state === "running" && (
                  <span className="rounded border border-[#542228] bg-[#251316] px-1.5 py-0.5 text-[10.5px] text-[#FCA5A5]">
                    {s.stats_status === "invalid" ? "遥测无效" : s.stats_status === "unsupported" ? "遥测不支持" : "统计不可用"}
                  </span>
                )}
                {hasIngestBonding && (
                  <span className="rounded border border-[#1E4645] bg-[#102627] px-1.5 py-0.5 text-[10.5px] text-[#2DD4BF]">
                    入站 Bonding · {bondingModeLabel(s.ingest_bonding?.mode)}
                  </span>
                )}
                {hasEgressBonding && (
                  <span className="rounded border border-[#1E3A5F] bg-[#0F1E33] px-1.5 py-0.5 text-[10.5px] text-[#38BDF8]">
                    出站 Bonding · {bondingModeLabel(s.egress_bonding?.mode)}
                  </span>
                )}
                {!hasIngestBonding && !hasEgressBonding && s.bonding_mode && (
                  <span className="rounded border border-[#1E4645] bg-[#102627] px-1.5 py-0.5 text-[10.5px] text-[#2DD4BF]">
                    Bonding · {bondingModeLabel(s.bonding_mode)}
                  </span>
                )}
                {hasBufInfo && (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <span
                        className={cn(
                          "tabular rounded border px-1.5 py-0.5 text-[10.5px]",
                          s.buf_capped
                            ? "border-[#5B4016] bg-[#251C0D] text-[#FBBF24]"
                            : "border-[#1D402C] bg-[#102318] text-[#4ADE80]"
                        )}
                      >
                        {s.buf_capped
                          ? `缓冲受限 ${formatBufBytes(bufEff)}/${formatBufBytes(bufReq)}`
                          : `缓冲 ${formatBufBytes(bufEff)} ✓`}
                      </span>
                    </TooltipTrigger>
                    <TooltipContent>
                      {s.buf_capped
                        ? `内核 Socket 缓冲上限截断了申请值（入站 ${formatBufBytes(s.src_buf_eff_bytes)}/${formatBufBytes(s.src_buf_req_bytes)}，出站 ${formatBufBytes(s.dst_buf_eff_bytes)}/${formatBufBytes(s.dst_buf_req_bytes)}），请在 VPS 执行 sudo bash scripts/init-node.sh --tune-only`
                        : `内核已生效：入站 ${formatBufBytes(s.src_buf_eff_bytes)} / 出站 ${formatBufBytes(s.dst_buf_eff_bytes)}`}
                    </TooltipContent>
                  </Tooltip>
                )}
                {s.encrypted && (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <span className="inline-flex items-center gap-1 rounded border border-[#2C3340] bg-[#191D24] px-1.5 py-0.5 text-[10.5px] text-[#CBD2DE]">
                        <Lock className="h-2.5 w-2.5" />
                        AES
                      </span>
                    </TooltipTrigger>
                    <TooltipContent>SRT 端到端加密传输</TooltipContent>
                  </Tooltip>
                )}
                {s.path_medium && s.path_medium !== "-" && (
                  <StatusBadge tone={s.path_medium.includes("LO") ? "warn" : "idle"}>
                    {s.path_medium}
                  </StatusBadge>
                )}
                {!leg.node_online && <StatusBadge tone="warn">管理遥测不可达</StatusBadge>}
              </div>

              <div className="flex items-center gap-2.5">
                <span className={cn("text-[12px]", textTone(tone))}>{s.fault_summary || "-"}</span>
                {onRestartLeg && (
                  <Button variant="outline" size="xs" onClick={() => onRestartLeg(leg)}>
                    <RotateCcw className="h-3 w-3" />
                    重置通道
                  </Button>
                )}
              </div>
            </div>

            {/* 3-Stage Fault Isolation Grid */}
            <div className="grid grid-cols-1 lg:grid-cols-[1fr_24px_0.85fr_24px_1fr] items-stretch gap-2 p-3">
              {/* Stage 1: Ingest */}
              <div className="rounded-md border border-[#1E222B] bg-[#0E1014] p-3 flex flex-col gap-2.5">
                <div className="flex items-center justify-between">
                  <span className="text-[11px] font-medium text-[#7C8596]">推流端 · 发端</span>
                  <StatusBadge tone={srcBadge.tone}>{srcBadge.label}</StatusBadge>
                </div>
                <div>
                  <div className="text-[13px] font-medium text-[#F1F3F6] truncate">
                    {leg.src_device || "发端编码器"}
                  </div>
                  <div className="tabular mt-0.5 flex flex-wrap gap-x-3 text-[11.5px] text-[#98A1B0]">
                    <span>IP {s.src_peer_ip || "-"}</span>
                    <span>
                      {s.src_mbps.toFixed(2)} Mb/s
                      {showIngestPathRate && (
                        <span className="text-[10.5px] text-[#6F7889]">
                          {" "}
                          (物理 {(s.ingest_path_mbps ?? 0).toFixed(2)})
                        </span>
                      )}
                    </span>
                    <span>RTT {s.src_rtt_ms > 0 ? `${s.src_rtt_ms.toFixed(0)}ms` : "-"}</span>
                  </div>
                </div>

                <div className="space-y-1">
                  <div className="flex items-center justify-between text-[11px]">
                    <span className="text-[#7C8596]">建议延迟参考 / SRT 接收延迟设置</span>
                    <span className={cn("tabular", textTone(marginLevel))}>
                      {hasTSBPD
                        ? `${fourXRTT.toFixed(0)} / ${s.src_tsbpd_ms.toFixed(0)} ms`
                        : "-"}
                    </span>
                  </div>
                  <p className="text-[10px] text-[#98A1B0]">4×RTT · 延迟配置经验参考</p>
                </div>

                <div className="grid grid-cols-3 gap-1.5 pt-0.5">
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">检测丢包</div>
                    <div className="tabular text-[12.5px] font-medium text-[#E6E9EF]">{s.src_lost}</div>
                  </div>
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">重传接收</div>
                    <div className="tabular text-[12.5px] font-medium text-[#E6E9EF]">{s.src_retrans}</div>
                  </div>
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">
                      {hasIngestBonding ? "SRT 组接收丢弃" : "SRT 接收丢弃"}
                    </div>
                    <div
                      className={cn(
                        "tabular text-[12.5px] font-medium",
                        s.src_dropped > 0 ? "text-[#F87171]" : "text-[#98A1B0]"
                      )}
                    >
                      {s.src_dropped}
                    </div>
                  </div>
                </div>
              </div>

              <div className="hidden lg:flex items-center justify-center text-[#454D5C]">
                <ArrowRight className="h-4 w-4" />
              </div>

              {/* Stage 2: Relay Gateway */}
              <div className="rounded-md border border-[#1E222B] bg-[#0E1014] p-3 flex flex-col gap-2.5">
                <div className="flex items-center justify-between">
                  <span className="text-[11px] font-medium text-[#7C8596]">中转服务器</span>
                  <span className="tabular text-[11px] text-[#98A1B0]">{leg.node_id}</span>
                </div>
                <div className="tabular text-[13px] font-medium text-[#F1F3F6]">
                  {leg.channel_id}{" "}
                  <span className="text-[11px] font-normal text-[#757E8F]">
                    (:{leg.in_port}→:{leg.out_port})
                  </span>
                </div>
                <div className="grid grid-cols-2 gap-1.5 mt-auto">
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">通道状态</div>
                    <div className={cn("text-[12px] font-medium", s.process_state === "running" ? "text-[#4ADE80]" : "text-[#F87171]")}>
                      {s.process_state === "running" ? "运行中" : s.process_state || "-"}
                    </div>
                  </div>
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">异常重启</div>
                    <div className={cn("tabular text-[12px] font-medium", restarts === 0 ? "text-[#4ADE80]" : "text-[#F87171]")}>
                      {restarts} 次
                    </div>
                  </div>
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">发送队列 (峰值)</div>
                    <div className={cn("tabular text-[12px] font-medium", appErrs > 0 ? "text-[#F87171]" : "text-[#E6E9EF]")}>
                      {s.queue_depth ?? 0}/{s.queue_cap ?? 512}
                      {(s.queue_peak ?? 0) > 0 && (
                        <span className="text-[10.5px] font-normal text-[#757E8F]"> ({s.queue_peak})</span>
                      )}
                    </div>
                  </div>
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]" title={drops
                      ? `已连接时队列丢弃 ${drops.connected_pkts} · 连接状态未知时丢弃 ${drops.unknown_pkts} · 等待拉流时队列丢弃 ${waitingDrops} · 远端实际收流与画面需在接收端确认`
                      : undefined}>
                      {appErrs > 0 ? "发送失败 / 异常丢弃" : waitingDrops > 0 && udpDrops === 0 ? "等待拉流时队列丢弃" : "系统 UDP 溢出"}
                    </div>
                    <div
                      className={cn(
                        "tabular text-[12px] font-medium",
                        appErrs > 0 || udpDrops > 0 ? "text-[#F87171]" :
                          waitingDrops > 0 ? "text-[#FBBF24]" : "text-[#4ADE80]"
                      )}
                    >
                      {appErrs > 0
                        ? `${s.app_send_errs ?? 0} / ${abnormalDrops}`
                        : udpDrops > 0 ? udpDrops : waitingDrops}
                    </div>
                  </div>
                </div>
                <div className="flex items-center justify-between text-[10.5px] text-[#757E8F] tabular pt-0.5">
                  <span>持续运行 {formatUptime(s.uptime_sec)}</span>
                  {s.engine_version && <span className="truncate">{s.engine_version}</span>}
                </div>
              </div>

              <div className="hidden lg:flex items-center justify-center text-[#454D5C]">
                <ArrowRight className="h-4 w-4" />
              </div>

              {/* Stage 3: Egress */}
              <div className="rounded-md border border-[#1E222B] bg-[#0E1014] p-3 flex flex-col gap-2.5">
                <div className="flex items-center justify-between">
                  <span className="text-[11px] font-medium text-[#7C8596]">拉流端 · 收端</span>
                  <StatusBadge tone={dstBadge.tone}>{dstBadge.label}</StatusBadge>
                </div>
                <div>
                  <div className="text-[13px] font-medium text-[#F1F3F6] truncate">
                    {leg.dst_device || "收端解码器"}
                  </div>
                  <div className="tabular mt-0.5 flex flex-wrap gap-x-3 text-[11.5px] text-[#98A1B0]">
                    <span>IP {s.dst_peer_ip || "-"}</span>
                    <span>
                      {s.dst_mbps.toFixed(2)} Mb/s
                      {showEgressPathRate && (
                        <span className="text-[10.5px] text-[#6F7889]">
                          {" "}
                          (物理 {(s.egress_path_mbps ?? 0).toFixed(2)})
                        </span>
                      )}
                    </span>
                    <span>RTT {s.dst_rtt_ms > 0 ? `${s.dst_rtt_ms.toFixed(0)}ms` : "-"}</span>
                  </div>
                </div>

                <div className="space-y-1">
                  <div className="flex items-center justify-between text-[11px]">
                    <span className="text-[#7C8596]">拉流时延 (告警阈值 {rttThreshold}ms)</span>
                    <span className={cn("tabular", textTone(dstRttLevel))}>
                      {s.dst_rtt_ms > 0 ? `${s.dst_rtt_ms.toFixed(0)} ms` : "-"}
                    </span>
                  </div>
                  <div className="h-1.5 w-full overflow-hidden rounded-full bg-[#1D212A]">
                    <div
                      className={cn("h-full transition-all", barColor(dstRttLevel))}
                      style={{ width: `${dstFlowing && s.dst_rtt_ms > 0 ? dstRttPct : 0}%` }}
                    />
                  </div>
                </div>

                <div className="grid grid-cols-3 gap-1.5 pt-0.5">
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">出站检测丢包</div>
                    <div className="tabular text-[12.5px] font-medium text-[#E6E9EF]">{s.dst_lost}</div>
                  </div>
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">重传发送</div>
                    <div className="tabular text-[12.5px] font-medium text-[#E6E9EF]">{s.dst_retrans}</div>
                  </div>
                  <div className="rounded border border-[#1E222B] bg-[#13161B] px-2 py-1.5">
                    <div className="text-[10px] text-[#757E8F]">SRT 发送丢弃</div>
                    <div
                      className={cn(
                        "tabular text-[12.5px] font-medium",
                        s.dst_dropped > 0 ? "text-[#F87171]" : "text-[#98A1B0]"
                      )}
                    >
                      {s.dst_dropped}
                    </div>
                  </div>
                </div>
              </div>
            </div>

            {/* Independent Bidirectional Native SRT Bonding Member Strips */}
            {hasIngestBonding && <BondingGroupStrip label="入站" group={s.ingest_bonding} />}
            {hasEgressBonding && <BondingGroupStrip label="出站" group={s.egress_bonding} />}
            {showLegacyBonding && (
              <BondingGroupStrip
                label="通道"
                fallbackMembers={s.bonding_members}
                fallbackMode={s.bonding_mode}
              />
            )}
          </div>
        );
      })}
    </div>
  );
}
