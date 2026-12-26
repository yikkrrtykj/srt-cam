import { useEffect, useRef, useState } from "react";
import { Camera, Download, RefreshCw, RotateCcw } from "lucide-react";
import type { GroupTimelineResponse, LegLiveView, SignalGroupLiveView } from "@/types";
import { api, faultLayerLabel, formatDateTime, getCachedTimeline, matchesTimelineGroup, redundancyText, roleLabel, severityMeta, timelineRoutes } from "@/api";
import { SyncedTimeline, type SyncedTimelineHandle } from "@/components/SyncedTimeline";
import { wallRouteTelemetry } from "@/components/WallDualTelemetry";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { StatusBadge, TallyDot } from "@/components/ui/badge";
import { CLOCK_SKEW_LIMIT_MS, currentBitrate, currentRTT, sameRoute } from "@/lib/broadcastTelemetry";
import { cn } from "@/lib/utils";

interface Props {
  group: SignalGroupLiveView;
  liveUnavailable: boolean;
  highRttMs?: number;
  cleanView: boolean;
  onToggleCleanView: (on: boolean) => void;
  onRestartLeg: (leg: LegLiveView) => void;
}

const PRESETS = [
  { label: "5分钟", sec: 5 * 60 },
  { label: "15分钟", sec: 15 * 60 },
  { label: "30分钟", sec: 30 * 60 },
  { label: "1小时", sec: 3600 },
  { label: "2小时", sec: 2 * 3600 },
  { label: "6小时", sec: 6 * 3600 },
  { label: "24小时", sec: 24 * 3600 },
  { label: "72小时", sec: 72 * 3600 },
  { label: "7天", sec: 7 * 86400 },
];

function LiveLegStrip({
  group,
  highRttMs,
  onRestartLeg,
}: {
  group: SignalGroupLiveView;
  highRttMs: number;
  onRestartLeg?: (leg: LegLiveView) => void;
}) {
  return (
    <section
      data-testid="live-leg-strip"
      className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden text-[12px] tabular-nums"
    >
      <div className="flex items-center justify-between border-b border-[#1E222B] bg-[#14171C] px-3.5 py-1.5 text-[11px] text-[#8B94A5]">
        <span className="font-medium text-[#E6E9EF]">当前实时链路状态</span>
        <span>入站 · 出站 · 转发引擎</span>
      </div>
      <div className="divide-y divide-[#1A1E26]">
        {group.legs.map((leg) => {
          const rt = wallRouteTelemetry(leg, group, false, highRttMs);
          const inMbps = currentBitrate(leg, true);
          const outMbps = currentBitrate(leg, false);
          const inRtt = currentRTT(leg, true);
          const outRtt = currentRTT(leg, false);
          return (
            <div
              key={`${leg.node_id}/${leg.channel_id}`}
              className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 px-3.5 py-2"
            >
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 min-w-0">
                <span className="inline-flex items-center gap-1.5 font-medium text-[#F1F3F6]">
                  <TallyDot tone={rt.state.tone} className="h-2 w-2 shrink-0" />
                  {roleLabel(leg.role)} · {leg.node_name || leg.node_id}/{leg.channel_id}
                </span>
                {rt.unavailable ? (
                  <span className={rt.state.tone === "crit" ? "text-[#F87171]" : "text-amber-300"}>
                    {rt.unavailable}
                  </span>
                ) : (
                  <>
                    <span className="text-[#C8CFD9]">
                      入站 {inMbps != null ? `${inMbps.toFixed(2)} Mb/s` : "N/A"}
                    </span>
                    <span className="text-[#C8CFD9]">
                      {inRtt != null ? `RTT ${inRtt.toFixed(0)}ms` : "RTT N/A"}
                    </span>
                    <span className="text-[#98A1B0]">
                      出站 {outMbps != null ? `${outMbps.toFixed(2)} Mb/s` : "N/A"}
                      {outRtt != null ? ` · ${outRtt.toFixed(0)}ms` : ""}
                    </span>
                    <span className="text-[#8B94A5]">
                      {rt.state.issue || rt.relay}
                    </span>
                  </>
                )}
              </div>
              {onRestartLeg && (
                <Button
                  variant="ghost"
                  size="xs"
                  disabled={!group.enabled}
                  onClick={() => onRestartLeg(leg)}
                >
                  <RotateCcw className="h-3 w-3" />
                  重置通道
                </Button>
              )}
            </div>
          );
        })}
      </div>
    </section>
  );
}

export function DiagnosisPanel({ group, liveUnavailable, highRttMs, cleanView, onToggleCleanView, onRestartLeg }: Props) {
  const [rangeSec, setRangeSec] = useState(5 * 60);
  const [customFrom, setCustomFrom] = useState("");
  const [customTo, setCustomTo] = useState("");
  const [appliedRange, setAppliedRange] = useState<{from:number; to:number} | null>(null);
  const [showBackupOverlay, setShowBackupOverlay] = useState(true);
  const routes = timelineRoutes(group.legs, group.peer_revision);
  const [history, setData] = useState<GroupTimelineResponse | null>(() =>
    getCachedTimeline(group.id, 5 * 60, undefined, routes)
  );
  const data = history && matchesTimelineGroup(history, group.id, routes) ? history : null;
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  const chartRef = useRef<SyncedTimelineHandle>(null);
  const abortRef = useRef<AbortController | null>(null);

  async function loadTimeline(bypassCache = false) {
    abortRef.current?.abort();
    const ctrl = new AbortController();
    abortRef.current = ctrl;

    setLoading(true);
    setError("");
    const now = Math.floor(Date.now() / 1000);
    const toTS = appliedRange?.to ?? now;
    const fromTS = appliedRange?.from ?? toTS - rangeSec;
    try {
      const res = await api.timeline(group.id, fromTS, toTS, {
        signal: ctrl.signal,
        bypassCache,
        routes,
        onPartial: (partial) => {
          if (!ctrl.signal.aborted) {
            setData(partial);
            setLoading(false);
          }
        },
        exactRange: appliedRange !== null,
      });
      if (!ctrl.signal.aborted) {
        setData(res);
      }
    } catch (err) {
      if (ctrl.signal.aborted) return;
      setError(err instanceof Error ? err.message : "加载排障时间线失败");
    } finally {
      if (!ctrl.signal.aborted) {
        setLoading(false);
      }
    }
  }

  useEffect(() => {
    const cached = appliedRange ? null : getCachedTimeline(group.id, rangeSec, undefined, routes);
    setData(cached);
    void loadTimeline();
    return () => {
      abortRef.current?.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [group.id, rangeSec, routes, appliedRange]);

  function applyCustomWindow() {
    if (!customFrom || !customTo) return;
    const f = Math.floor(new Date(customFrom).getTime() / 1000);
    const t = Math.floor(new Date(customTo).getTime() / 1000);
    if (!Number.isFinite(f) || !Number.isFinite(t) || f >= t) {
      setError("结束时间需晚于开始时间");
      return;
    }
    setAppliedRange({from:f,to:t});
  }

  function handleExportPNG() {
    if (!data || !chartRef.current) return;
    const headerLines = [
      `${data.group.name} · ${data.direction_label} · ${redundancyText(data.group.redundancy_type)}`,
      `${data.event_name}  |  ${formatDateTime(data.from_ts)} ~ ${formatDateTime(data.to_ts)}`,
      liveUnavailable ? "导出时状态未知，实时遥测中断" : `导出时状态 ${group.summary}`,
    ];
    chartRef.current.exportReportPNG(headerLines);
  }

  return (
    <div className="space-y-4">
      {/* Control Strip */}
      {!cleanView ? (
        <div className="flex flex-wrap items-center justify-between gap-2.5 rounded-lg border border-[#232730] bg-[#111316] px-3.5 py-2.5">
          <div className="flex flex-wrap items-center gap-3">
            <div className="inline-flex items-center rounded-md border border-[#232730] bg-[#0B0D10] p-0.5">
              {PRESETS.map((p) => (
                <button
                  key={p.label}
                  type="button"
                  onClick={() => { setAppliedRange(null); setRangeSec(p.sec); }}
                  className={cn(
                    "rounded-[4px] px-2.5 py-1 text-[11.5px] font-medium transition-colors cursor-pointer",
                    !appliedRange && rangeSec === p.sec
                      ? "bg-[#222630] text-[#F1F3F6]"
                      : "text-[#7C8596] hover:text-[#D1D7E2]"
                  )}
                >
                  {p.label}
                </button>
              ))}
            </div>

            {group.legs.length >= 2 && (
              <label className="inline-flex items-center gap-2 text-[12px] text-[#C8CFD9] cursor-pointer select-none">
                <Switch checked={showBackupOverlay} onCheckedChange={setShowBackupOverlay} />
                叠加备路曲线
              </label>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            <Input
              type="datetime-local"
              className="h-7 w-[192px] text-[11.5px]"
              value={customFrom}
              onChange={(e) => setCustomFrom(e.target.value)}
              aria-label="开始时间"
            />
            <span className="text-[#586070]">~</span>
            <Input
              type="datetime-local"
              className="h-7 w-[192px] text-[11.5px]"
              value={customTo}
              onChange={(e) => setCustomTo(e.target.value)}
              aria-label="结束时间"
            />
            <Button variant="outline" size="xs" onClick={applyCustomWindow}>
              查询
            </Button>
            <Button
              variant="outline"
              size="xs"
              aria-label="刷新历史"
              onClick={() => void loadTimeline(true)}
              disabled={loading}
            >
              <RefreshCw className={cn("h-3 w-3", loading && "animate-spin")} />
            </Button>
            <Button variant="outline" size="xs" onClick={handleExportPNG} disabled={!data}>
              <Download className="h-3 w-3" />
              导出报告
            </Button>
            <Button variant="secondary" size="xs" onClick={() => onToggleCleanView(true)} disabled={!data}>
              <Camera className="h-3 w-3" />
              全屏快照
            </Button>
          </div>
        </div>
      ) : (
        <div className="no-print flex items-center justify-between rounded-lg border border-[#2C3240] bg-[#14171C] px-4 py-2">
          <div className="flex items-center gap-3 text-[12px] text-[#C8CFD9]">
            <strong className="text-[#F1F3F6]">{group.name}</strong>
            <span>全屏快照模式</span>
            {data && (
              <span className="tabular text-[#8B94A5]">
                {formatDateTime(data.from_ts)} ~ {formatDateTime(data.to_ts)}
              </span>
            )}
          </div>
          <div className="flex items-center gap-2">
            <Button variant="outline" size="xs" onClick={handleExportPNG}>
              <Download className="h-3 w-3" />
              导出截图报告
            </Button>
            <Button variant="primary" size="xs" onClick={() => onToggleCleanView(false)}>
              退出快照
            </Button>
          </div>
        </div>
      )}

      {error && (
        <div className="rounded-md border border-[#542228] bg-[#251316] px-3 py-2 text-[12px] text-[#F87171]">
          {error}
        </div>
      )}

      {/* 3-Stage Path Fault Isolation */}
      {liveUnavailable ? (
        <p role="status" data-testid="history-live-unavailable" className="text-xs text-amber-300">
          实时遥测中断，当前线路状态未知。下方仅显示所选时段的历史数据。
        </p>
      ) : <LiveLegStrip
        group={group}
        highRttMs={highRttMs ?? data?.high_rtt_ms ?? 250}
        onRestartLeg={cleanView ? undefined : onRestartLeg}
      />}

      {/* 4-Layer Synchronized Timeline */}
      {!data && loading && (
        <div className="rounded-lg border border-[#232730] bg-[#111316] px-4 py-12 text-center text-[12px] text-[#7C8596]">
          正在加载历史趋势曲线...
        </div>
      )}
      {data && (
        <>
          {data.legs.map(({ leg, error: legError }) => {
            const live = group.legs.find(l => sameRoute(l, leg));
            const skew = live?.clock_skew_ms ?? 0;
            if (!legError && Math.abs(skew) < CLOCK_SKEW_LIMIT_MS) return null;
            return <p key={`${leg.node_id}/${leg.channel_id}`} className="text-xs text-amber-300">
              {leg.role} · {leg.node_id}/{leg.channel_id} · {legError ? `历史不可用 · ${legError}`
                : `节点时钟偏差约 ${(skew / 1000).toFixed(1)} s，已从同步曲线排除`}
            </p>;
          })}
          <SyncedTimeline
            ref={chartRef}
            data={data}
            liveLegs={group.legs}
            showBackupOverlay={showBackupOverlay}
            cleanView={cleanView}
          />

          {/* Recent Incident Table for this Signal */}
          <div className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden">
            <div className="flex items-center justify-between border-b border-[#1E222B] bg-[#14171C] px-4 py-2">
              <span className="text-[12px] font-medium text-[#E6E9EF]">
                本路异常记录 ({data.events.length})
              </span>
              <span className="tabular text-[11px] text-[#757E8F]">
                {formatDateTime(data.from_ts)} ~ {formatDateTime(data.to_ts)}
              </span>
            </div>
            {data.events.length === 0 ? (
              <div className="px-4 py-5 text-center text-[12px] text-[#6B7485]">
                当前时间范围内无异常记录
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left text-[12px]">
                  <thead className="border-b border-[#1E222B] text-[11px] text-[#757E8F]">
                    <tr>
                      <th className="px-4 py-2 font-medium">发生时间</th>
                      <th className="px-3 py-2 font-medium">恢复时间</th>
                      <th className="px-3 py-2 font-medium">服务器 / 通道</th>
                      <th className="px-3 py-2 font-medium">状态</th>
                      <th className="px-3 py-2 font-medium">区段</th>
                      <th className="px-4 py-2 font-medium">说明</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[#1A1E26]">
                    {data.events.map((ev) => {
                      const managementOnly = ev.fault_code === "NODE_UNREACHABLE";
                      const sm = severityMeta(managementOnly ? "TELEMETRY_UNKNOWN" : ev.severity);
                      return (
                        <tr key={ev.id} className="hover:bg-white/[0.02]">
                          <td className="tabular px-4 py-2 text-[#C8CFD9] whitespace-nowrap">
                            {formatDateTime(ev.start_ts)}
                          </td>
                          <td className="tabular px-3 py-2 text-[#8B94A5] whitespace-nowrap">
                            {ev.end_ts ? formatDateTime(ev.end_ts) : "持续中"}
                          </td>
                          <td className="tabular px-3 py-2 text-[#C8CFD9] whitespace-nowrap">
                            {ev.node_id}/{ev.channel_id}
                          </td>
                          <td className="px-3 py-2">
                            <StatusBadge tone={sm.tone}>{sm.label}</StatusBadge>
                          </td>
                          <td className="px-3 py-2 text-[#98A1B0] whitespace-nowrap">
                            {faultLayerLabel(ev.fault_layer)}
                          </td>
                          <td className="px-4 py-2 text-[#D3D8E0]">
                            {managementOnly ? "管理遥测不可达，媒体状态待确认" : ev.summary}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </>
      )}
    </div>
  );
}
