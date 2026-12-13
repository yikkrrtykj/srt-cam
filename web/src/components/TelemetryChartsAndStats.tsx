import { useEffect, useMemo, useRef, useState } from "react";
import * as echarts from "echarts";
import type { ChannelSample, GroupTimelineResponse, LegLiveView, SignalGroupLiveView } from "@/types";
import { api, formatTime, getCachedTimeline, setCachedTimeline, timelineRoutes } from "@/api";
import { cn } from "@/lib/utils";
import { mergeLiveTimeline, retainFailedTimelineLegs } from "@/lib/rollingTimeline.ts";
import { BroadcastStatistics, HistoryStatus, StreamOverview } from "@/components/BroadcastStatistics";
import { observedBitrate, observedRTT, observedSRTLink, srtPacketsToMbps } from "@/lib/broadcastTelemetry";
import { srtSingleDropCount, srtGroupDropCount, srtRetransCount } from "@/lib/historicalTelemetry";
import { wallRoutes } from "@/components/WallDualTelemetry";

interface Props {
  group: SignalGroupLiveView;
  legIdx: number;
  technical: boolean;
  compare?: boolean;
  liveUnavailable: boolean;
}

const WINDOWS = [
  { label: "5分钟", short: "5m", sec: 5 * 60 },
  { label: "15分钟", short: "15m", sec: 15 * 60 },
  { label: "30分钟", short: "30m", sec: 30 * 60 },
  { label: "1小时", short: "1h", sec: 3600 },
  { label: "2小时", short: "2h", sec: 2 * 3600 },
  { label: "24小时", short: "24h", sec: 24 * 3600 },
];

// Broadcast instrument trace colors (no neon purple)
const COLOR_WHITE = "#E6E9EF";
const COLOR_TEAL = "#2DD4BF";
const COLOR_AMBER = "#F59E0B";
const COLOR_CRIMSON = "#EF4444";
const REALTIME_SYNC_GROUP = "srt-cam-realtime-sync";

function toSeries<T extends { ts: number }>(
  items: T[],
  gapThresholdSec: number,
  pick: (item: T, dtSec: number) => number | null,
  cadenceSec = 2
): Array<[number, number | null]> {
  const out: Array<[number, number | null]> = [];
  const firstDt = items.length > 1 ? Math.max(items[1].ts - items[0].ts, cadenceSec) : cadenceSec;
  for (let i = 0; i < items.length; i++) {
    const cur = items[i];
    const dtSec = i > 0 ? Math.max(cur.ts - items[i - 1].ts, cadenceSec) : firstDt;
    if (i > 0 && cur.ts - items[i - 1].ts > gapThresholdSec) {
      out.push([(items[i - 1].ts + 1) * 1000, null]);
    }
    out.push([cur.ts * 1000, pick(cur, dtSec)]);
  }
  return out;
}

function fpsSeriesPoint(s: ChannelSample): number | null {
  const fps = s.video_fps ?? 0;
  return observedSRTLink(s, true) && fps > 0 ? Number(fps.toFixed(2)) : null;
}

function calcLegRetransMbps(
  s: ChannelSample,
  isInput: boolean,
  dtSec: number,
  cadenceSec: number
): number | null {
  const cnt = srtRetransCount(s, isInput);
  return srtPacketsToMbps(s, isInput, cnt, dtSec, cadenceSec);
}

function calcLegDropMbps(
  s: ChannelSample,
  isInput: boolean,
  dtSec: number,
  cadenceSec: number
): number | null {
  const bondingEnabled = isInput ? s.ingest_bonding?.enabled : s.egress_bonding?.enabled;
  const cnt = bondingEnabled ? srtGroupDropCount(s, isInput) : srtSingleDropCount(s, isInput);
  return srtPacketsToMbps(s, isInput, cnt, dtSec, cadenceSec);
}

function calcRateAndFpsAxes(
  samples: ChannelSample[],
  isInput: boolean,
  cadenceSec: number
): {
  rateMax: number;
  rateInterval: number;
  fpsMin: number;
  fpsMax: number;
  fpsInterval: number;
} {
  let maxRate = 0;
  let maxFps = 0;
  const firstDt = samples.length > 1 ? Math.max(samples[1].ts - samples[0].ts, cadenceSec) : cadenceSec;
  for (let i = 0; i < samples.length; i++) {
    const s = samples[i];
    maxRate = Math.max(maxRate, observedBitrate(s, isInput) ?? 0);
    const dt = i > 0 ? Math.max(s.ts - samples[i - 1].ts, cadenceSec) : firstDt;
    const r = calcLegRetransMbps(s, isInput, dt, cadenceSec);
    if (r != null && r > maxRate) maxRate = r;
    const d = calcLegDropMbps(s, isInput, dt, cadenceSec);
    if (d != null && d > maxRate) maxRate = d;
    const f = fpsSeriesPoint(s) ?? 0;
    if (f > maxFps) maxFps = f;
  }

  let rateMax = 12;
  let splits = 6;
  if (maxRate <= 11.8) {
    rateMax = 12;
    splits = 6; // 0, 2, 4, 6, 8, 10, 12 -> 60 fps aligns with 10 Mb/s
  } else if (maxRate <= 14.8) {
    rateMax = 15;
    splits = 5; // 0, 3, 6, 9, 12, 15    -> 60 fps aligns with 12 Mb/s
  } else if (maxRate <= 17.8) {
    rateMax = 18;
    splits = 6;
  } else if (maxRate <= 23.5) {
    rateMax = 24;
    splits = 6;
  } else {
    rateMax = Math.ceil((maxRate * 1.05) / 6) * 6;
    splits = 6;
  }

  const fpsStep = splits === 5 ? 15 : 12;
  let fpsMax = fpsStep * splits; // 75 (5 splits) or 72 (6 splits)
  if (maxFps > fpsMax - 2) {
    fpsMax = Math.ceil((maxFps + 4) / splits) * splits;
  }

  return {
    rateMax,
    rateInterval: rateMax / splits,
    fpsMin: 0,
    fpsMax,
    fpsInterval: fpsMax / splits,
  };
}

export function TelemetryChartsAndStats({ group, legIdx, technical, compare = false, liveUnavailable }: Props) {
  const [windowSec, setWindowSec] = useState(5 * 60);
  const [customRange, setCustomRange] = useState<{ from: number; to: number } | null>(null);
  const routes = timelineRoutes(group.legs, group.peer_revision);
  const scopeKey = JSON.stringify([group.id, routes, windowSec, customRange?.from, customRange?.to]);
  const [historyFailed, setHistoryFailed] = useState(false);
  const [loadedScope, setLoadedScope] = useState(scopeKey);
  const [timeline, setTimeline] = useState<GroupTimelineResponse | null>(() =>
    getCachedTimeline(group.id, 5 * 60, undefined, routes)
  );

  const [chartDir, setChartDir] = useState<"input" | "output">("input");
  const [showRtt, setShowRtt] = useState(true);
  const [showBuf, setShowBuf] = useState(true);
  const [showLatency, setShowLatency] = useState(true);

  const [showRate, setShowRate] = useState(true);
  const [showFps, setShowFps] = useState(true);
  const [showRetrans, setShowRetrans] = useState(true);
  const [showDropped, setShowDropped] = useState(true);

  const leftChartRef = useRef<HTMLDivElement>(null);
  const rightChartRef = useRef<HTMLDivElement>(null);
  const leftInstRef = useRef<echarts.ECharts | null>(null);
  const rightInstRef = useRef<echarts.ECharts | null>(null);

  const latestGroup = useRef(group);
  useEffect(() => { latestGroup.current = group; }, [group]);

  const safeIdx = legIdx < group.legs.length ? legIdx : 0;
  const activeLeg = group.legs[safeIdx];
  const paired = compare ? wallRoutes(group) : undefined;

  // Initial history load + light 60s SQLite reconciliation; live 2s ticks come from SSE below.
  useEffect(() => {
    let active = true;
    let inFlight = false;
    let currentCtrl: AbortController | null = null;
    let nextTimer: number | null = null;
    const pollMs = windowSec >= 6 * 3600 ? 120000 : 60000;

    const cached = customRange ? null : getCachedTimeline(group.id, windowSec, undefined, routes);
    setTimeline(cached ?? null);
    setHistoryFailed(false);
    setLoadedScope(scopeKey);

    async function load(bypassCache: boolean) {
      if (!active || inFlight) return;
      inFlight = true;
      const ctrl = new AbortController();
      currentCtrl = ctrl;
      const now = Math.floor(Date.now() / 1000);
      function display(res: GroupTimelineResponse) {
        if (active && !ctrl.signal.aborted) {
          setTimeline(prev => {
            const loaded = retainFailedTimelineLegs(res, prev);
            return customRange ? loaded : mergeLiveTimeline(loaded, prev, latestGroup.current, windowSec);
          });
          setHistoryFailed(false);
        }
      }
      try {
        const res = await api.timeline(group.id, customRange?.from ?? now - windowSec, customRange?.to ?? now, {
          signal: ctrl.signal, bypassCache, routes, onPartial: display,
          exactRange: customRange !== null,
        });
        display(res);
      } catch {
        if (active && !ctrl.signal.aborted) setHistoryFailed(true);
      } finally {
        inFlight = false;
        if (currentCtrl === ctrl) currentCtrl = null;
        if (active && !customRange) {
          nextTimer = window.setTimeout(() => void load(true), pollMs);
        }
      }
    }

    void load(false);
    return () => {
      active = false;
      if (nextTimer !== null) window.clearTimeout(nextTimer);
      if (currentCtrl) currentCtrl.abort();
    };
  }, [group.id, windowSec, customRange, scopeKey, routes]);

  // Reconcile SQLite and live samples without restarting the SSE stream.
  useEffect(() => {
    if (customRange || loadedScope !== scopeKey || liveUnavailable || historyFailed) return;
    setTimeline(prev => {
      if (!prev || prev.group.id !== group.id) return prev;
      const next = mergeLiveTimeline(prev, null, group, windowSec);
      if (next !== prev) setCachedTimeline(group.id, windowSec, next, true);
      return next;
    });
  }, [group, windowSec, customRange, loadedScope, scopeKey, liveUnavailable, historyFailed]);

  useEffect(() => {
    return () => {
      leftInstRef.current?.dispose();
      rightInstRef.current?.dispose();
      leftInstRef.current = null;
      rightInstRef.current = null;
    };
  }, []);

  const activeLegHistory = useMemo(() => {
    if (!timeline || loadedScope !== scopeKey || timeline.group.id !== group.id || !activeLeg) return null;
    return (
      timeline.legs.find(
        (l) => l.leg.node_id === activeLeg.node_id && l.leg.channel_id === activeLeg.channel_id
      ) ?? null
    );
  }, [timeline, activeLeg, group.id, loadedScope, scopeKey]);

  useEffect(() => {
    if (technical || paired) {
      leftInstRef.current?.dispose();
      rightInstRef.current?.dispose();
      leftInstRef.current = null;
      rightInstRef.current = null;
      return;
    }
    const leftEl = leftChartRef.current;
    const rightEl = rightChartRef.current;
    if (!leftEl || !rightEl || !timeline || !activeLegHistory) {
      leftInstRef.current?.clear();
      rightInstRef.current?.clear();
      return;
    }

    if (leftInstRef.current && leftInstRef.current.getDom() !== leftEl) {
      leftInstRef.current.dispose();
      leftInstRef.current = null;
    }
    if (rightInstRef.current && rightInstRef.current.getDom() !== rightEl) {
      rightInstRef.current.dispose();
      rightInstRef.current = null;
    }
    const cLeft = leftInstRef.current ?? echarts.init(leftEl);
    const cRight = rightInstRef.current ?? echarts.init(rightEl);
    leftInstRef.current = cLeft;
    rightInstRef.current = cRight;
    cLeft.group = REALTIME_SYNC_GROUP;
    cRight.group = REALTIME_SYNC_GROUP;
    echarts.connect(REALTIME_SYNC_GROUP);

    const splitColor = "rgba(255,255,255,0.045)";
    const axisColor = "#232730";
    const labelColor = "#757E8F";
    const formatChartTooltip = (raw: unknown): string => {
      const items = (Array.isArray(raw) ? raw : [raw]) as Array<{
        axisValue?: number | string;
        marker?: string;
        seriesName?: string;
        value?: unknown;
      }>;
      const valid = items.filter((p) => {
        const val = Array.isArray(p.value) ? p.value[1] : p.value;
        return typeof val === "number" && Number.isFinite(val);
      });
      if (!items.length || !valid.length) return "";
      const tsMs = Array.isArray(items[0].value) ? Number(items[0].value[0]) : Number(items[0].axisValue ?? 0);
      const header = Number.isFinite(tsMs) && tsMs > 0 ? formatTime(Math.floor(tsMs / 1000)) : "";
      const lines = valid.map((p) => {
        const val = Array.isArray(p.value) ? Number(p.value[1]) : Number(p.value);
        const name = p.seriesName ?? "";
        let formatted: string;
        if (name.includes("fps")) {
          formatted = `${val.toFixed(2)} fps`;
        } else if (name.includes("ms")) {
          formatted = `${val.toFixed(1)} ms`;
        } else {
          const decimals = val > 0 && val < 0.01 ? 4 : 2;
          formatted = `${val.toFixed(decimals)} Mb/s`;
        }
        return `<div style="display:flex;justify-content:space-between;gap:12px;"><span>${p.marker ?? ""}${name}</span><strong style="font-variant-numeric:tabular-nums;">${formatted}</strong></div>`;
      });
      return (header ? `<div style="margin-bottom:4px;color:#94a3b8;font-size:11px;">${header}</div>` : "") + lines.join("");
    };

    const tooltipStyle = {
      trigger: "axis" as const,
      confine: true,
      appendToBody: true,
      axisPointer: { type: "line" as const, lineStyle: { color: "#4E5768", type: "dashed" as const } },
      backgroundColor: "rgba(17, 19, 24, 0.96)",
      borderColor: "#2C3240",
      textStyle: { color: "#F1F3F6", fontSize: 11.5 },
      formatter: formatChartTooltip,
    };

    const chartRange = activeLegHistory.retained_range ?? { from: timeline.from_ts, to: timeline.to_ts };
    const spanSec = customRange ? Math.max(1, chartRange.to - chartRange.from) : Math.max(chartRange.to - chartRange.from, windowSec);
    const gapThresholdSec = Math.max(30, Math.ceil((spanSec / 600) * 3));
    const cadenceSec = activeLegHistory.sample_interval_sec ?? 2;
    const isInput = chartDir === "input";

    const xAxis = {
      type: "time" as const,
      min: chartRange.from * 1000,
      max: chartRange.to * 1000,
      axisLine: { lineStyle: { color: axisColor } },
      axisTick: { show: false },
      axisLabel: {
        color: labelColor,
        fontSize: 10,
        formatter: (v: number) => {
          const d = new Date(v);
          const pad = (n: number) => String(n).padStart(2, "0");
          if (spanSec >= 12 * 3600) return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
          return formatTime(Math.floor(v / 1000));
        },
      },
    };

    const samples = activeLegHistory.samples;

    // Chart 1: Single-direction Delay & Buffer (ms), <= 3 series
    const leftSeries: echarts.SeriesOption[] = [];
    let leftHasPositive = false;
    if (showRtt) {
      leftSeries.push({
        name: "RTT (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_WHITE },
        lineStyle: { width: 1.7, color: COLOR_WHITE },
        data: toSeries(samples, gapThresholdSec, (s) => {
          const rtt = observedRTT(s, isInput);
          if (rtt == null) return null;
          leftHasPositive = true;
          return Number(rtt.toFixed(1));
        }),
      });
    }
    if (showBuf) {
      leftSeries.push({
        name: isInput ? "Receive Buffer (ms)" : "Send Buffer (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_TEAL },
        lineStyle: { width: 1.5, color: COLOR_TEAL },
        data: toSeries(samples, gapThresholdSec, (s) => {
          const bondingEnabled = isInput ? s.ingest_bonding?.enabled : s.egress_bonding?.enabled;
          if (!observedSRTLink(s, isInput) || bondingEnabled) return null;
          const v = (isInput ? s.src_buf_ms : s.dst_buf_ms) ?? 0;
          if (v > 0) leftHasPositive = true;
          return Number(v.toFixed(1));
        }),
      });
    }
    if (showLatency) {
      leftSeries.push({
        name: isInput ? "Input Latency (ms)" : "Output Latency (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_AMBER },
        lineStyle: { width: 1.5, color: COLOR_AMBER },
        data: toSeries(samples, gapThresholdSec, (s) => {
          const bondingEnabled = isInput ? s.ingest_bonding?.enabled : s.egress_bonding?.enabled;
          const lat = (isInput ? s.src_tsbpd_ms : s.dst_tsbpd_ms) ?? 0;
          if (!observedSRTLink(s, isInput) || bondingEnabled || !(lat > 0)) return null;
          leftHasPositive = true;
          return Number(lat.toFixed(1));
        }),
      });
    }

    cLeft.setOption(
      {
        animation: false,
        tooltip: tooltipStyle,
        grid: { left: 44, right: 12, top: 22, bottom: 20 },
        xAxis,
        yAxis: {
          type: "value",
          name: "ms",
          nameGap: 6,
          nameTextStyle: { color: labelColor, fontSize: 10 },
          min: 0,
          minInterval: 1,
          ...(!leftHasPositive ? { max: 100 } : {}),
          splitLine: { lineStyle: { color: splitColor } },
          axisLabel: { color: labelColor, fontSize: 10 },
        },
        series: leftSeries,
      },
      { notMerge: true }
    );

    // Chart 2: Bitrate (Mb/s), Live Video FPS (fps), Retransmit (Mb/s), Dropped (Mb/s) — 2 Y-axes only
    const rightSeries: echarts.SeriesOption[] = [];
    if (showRate) {
      rightSeries.push({
        name: isInput ? "Input Bitrate (Mb/s)" : "Output Bitrate (Mb/s)",
        type: "line",
        yAxisIndex: 0,
        showSymbol: false,
        itemStyle: { color: COLOR_TEAL },
        lineStyle: { width: 1.8, color: COLOR_TEAL },
        areaStyle: { color: "rgba(45, 212, 191, 0.12)" },
        data: toSeries(samples, gapThresholdSec, (s) => {
          const v = observedBitrate(s, isInput);
          return v != null ? Number(v.toFixed(2)) : null;
        }),
      });
    }
    if (showFps) {
      rightSeries.push({
        name: "实时帧率 (fps)",
        type: "line",
        yAxisIndex: 1,
        showSymbol: false,
        itemStyle: { color: COLOR_WHITE },
        lineStyle: { width: 1.5, color: COLOR_WHITE },
        data: toSeries(samples, gapThresholdSec, (s) => fpsSeriesPoint(s)),
      });
    }
    if (showRetrans) {
      rightSeries.push({
        name: "重传带宽 (Mb/s)",
        type: "line",
        yAxisIndex: 0,
        showSymbol: false,
        itemStyle: { color: COLOR_AMBER },
        lineStyle: { width: 1.5, color: COLOR_AMBER },
        data: toSeries(samples, gapThresholdSec, (s, dt) => calcLegRetransMbps(s, isInput, dt, cadenceSec), cadenceSec),
      });
    }
    if (showDropped) {
      rightSeries.push({
        name: "丢弃流量 (Mb/s)",
        type: "bar",
        yAxisIndex: 0,
        barMaxWidth: 5,
        itemStyle: { color: COLOR_CRIMSON },
        data: toSeries(samples, gapThresholdSec, (s, dt) => calcLegDropMbps(s, isInput, dt, cadenceSec), cadenceSec),
      });
    }

    const axes = calcRateAndFpsAxes(samples, isInput, cadenceSec);
    const rightYAxis: echarts.YAXisComponentOption[] = [
      {
        type: "value",
        name: "Mb/s",
        nameGap: 6,
        nameTextStyle: { color: COLOR_TEAL, fontSize: 10 },
        min: 0,
        max: axes.rateMax,
        interval: axes.rateInterval,
        splitLine: { lineStyle: { color: splitColor } },
        axisLabel: { color: COLOR_TEAL, fontSize: 10 },
      },
      {
        type: "value",
        name: "fps",
        nameGap: 6,
        nameTextStyle: { color: COLOR_WHITE, fontSize: 10 },
        min: axes.fpsMin,
        max: axes.fpsMax,
        interval: axes.fpsInterval,
        splitLine: { show: false },
        axisLabel: { color: COLOR_WHITE, fontSize: 10 },
      },
    ];

    cRight.setOption(
      {
        animation: false,
        tooltip: tooltipStyle,
        grid: { left: 40, right: 40, top: 22, bottom: 20 },
        xAxis,
        yAxis: rightYAxis,
        series: rightSeries,
      },
      { notMerge: true }
    );

    const ro = new ResizeObserver(() => {
      cLeft.resize();
      cRight.resize();
    });
    ro.observe(leftEl);
    ro.observe(rightEl);
    return () => {
      ro.disconnect();
    };
  }, [
    timeline,
    activeLegHistory,
    windowSec,
    technical,
    Boolean(paired),
    customRange,
    chartDir,
    showRtt,
    showBuf,
    showLatency,
    showRate,
    showFps,
    showRetrans,
    showDropped,
  ]);

  if (!activeLeg) return null;

  const responseRange = loadedScope === scopeKey && timeline?.group.id === group.id
    ? { from: timeline.from_ts, to: timeline.to_ts } : undefined;
  const selected = customRange ?? responseRange;
  const currentLeg = (leg: LegLiveView) => liveUnavailable ? {
    ...leg, sample: { ...leg.sample, stats_status: "stale" as const, stats_stale: true },
  } : leg;

  function routeData(leg: LegLiveView) {
    const history = responseRange ? timeline?.legs.find(l =>
      l.leg.node_id === leg.node_id && l.leg.channel_id === leg.channel_id) : undefined;
    // A returned group range only covers the routes actually present in that response.
    const loadedRange = history && (history.error ? history.retained_range : responseRange);
    const events = history?.retained_events ?? (responseRange ? timeline?.events ?? [] : []);
    const relayRange = loadedRange ?? selected;
    const points = history?.samples ?? [];
    const relayPoints = relayRange ? points.filter((p) => {
      const bounds = p.relay_interval_bounds;
      return !bounds || (bounds.from_ms >= relayRange.from * 1000 && bounds.to_ms < (relayRange.to + 1) * 1000);
    }) : [];
    return {
      group, leg: currentLeg(leg), points, relayPoints, range: selected, loadedRange, events,
      cadence: history?.sample_interval_sec, historical: customRange !== null, technical,
      comparison: Boolean(paired), historyFailed: historyFailed || Boolean(history?.error || (responseRange && !history)),
    };
  }
  const single = paired ? null : routeData(activeLeg);
  const chartNotice = single && !single.loadedRange && (
    <div className="pointer-events-none absolute inset-0 flex items-center justify-center text-[11.5px] text-[#aab4c3]">
      {single.historyFailed ? "历史曲线不可用" : "正在加载曲线数据..."}
    </div>
  );

  const legendBtn = (on: boolean, color: string, label: string, onClick: () => void) => (
    <button
      key={label}
      type="button"
      onClick={onClick}
      className={cn(
        "inline-flex items-center gap-1.5 rounded px-1.5 py-0.5 text-[11px] transition-opacity cursor-pointer",
        on ? "text-[#C5CCD8] hover:text-[#F1F3F6]" : "text-[#586070] opacity-50 line-through"
      )}
    >
      <span className="h-2 w-2 rounded-full shrink-0" style={{ backgroundColor: color }} />
      {label}
    </button>
  );

  // ==============================================================
  return (
    <div className="min-w-0 space-y-2">
      {/* Charts Panel with Underline Time Window Tabs */}
      <div className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#1E222B] px-4 pt-2.5">
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1" role="group" aria-label="时间窗口">
            {WINDOWS.map((w) => (
              <button
                key={w.label}
                type="button"
                aria-pressed={!customRange && windowSec === w.sec}
                onClick={() => { setCustomRange(null); setWindowSec(w.sec); }}
                className={cn(
                  "relative pb-2.5 text-[12px] font-medium transition-colors cursor-pointer",
                  !customRange && windowSec === w.sec
                    ? "text-[#F1F3F6] after:absolute after:inset-x-0 after:bottom-[-1px] after:h-[2px] after:bg-[#F1F3F6]"
                    : "text-[#7C8596] hover:text-[#D1D7E2]"
                )}
              >
                {w.label}
              </button>
            ))}
          </div>

          <RangePicker onChange={setCustomRange} />
          {!paired && <span className="tabular pb-2 text-[11px] text-[#6B7485]">
            {activeLeg.src_device || "发端"} → {activeLeg.node_id} (:{activeLeg.in_port} / :
            {activeLeg.out_port}) → {activeLeg.dst_device || "收端"}
          </span>}
        </div>

        {!technical && single && <section aria-label="Transmission Charts" data-testid="transmission-charts">
        <div className="flex flex-wrap items-center justify-between gap-2 px-3 pt-2">
          <h3 className="text-[13px] font-semibold text-[#edf1f6]">Transmission Charts</h3>
          <HistoryStatus loadedRange={single.loadedRange} historyFailed={single.historyFailed} />
          <div className="inline-flex rounded border border-[#252A34] bg-[#0B0D10] p-0.5 text-[11px]" role="group" aria-label="Chart Direction" data-testid="chart-direction-switch">
            <button
              type="button"
              aria-pressed={chartDir === "input"}
              onClick={() => setChartDir("input")}
              className={cn(
                "px-2 py-0.5 rounded transition-colors",
                chartDir === "input" ? "bg-[#1C212B] text-[#F1F3F6] font-medium" : "text-[#7C8596] hover:text-[#D1D7E2]"
              )}
            >
              入站 Input
            </button>
            <button
              type="button"
              aria-pressed={chartDir === "output"}
              onClick={() => setChartDir("output")}
              className={cn(
                "px-2 py-0.5 rounded transition-colors",
                chartDir === "output" ? "bg-[#1C212B] text-[#F1F3F6] font-medium" : "text-[#7C8596] hover:text-[#D1D7E2]"
              )}
            >
              出站 Output
            </button>
          </div>
        </div>
        <div className="grid grid-cols-1 lg:grid-cols-2 divide-y lg:divide-y-0 lg:divide-x divide-[#1E222B]">
          {/* Left Chart */}
          <div className="min-w-0 p-2">
            <div className="flex flex-wrap items-center justify-between gap-2 mb-2">
              <span className="text-[12px] font-medium text-[#D7DCE4]">
                传输时延与缓冲 · ms ({chartDir === "input" ? "入站 Input" : "出站 Output"})
              </span>
              <div className="flex flex-wrap items-center gap-1">
                {legendBtn(showRtt, COLOR_WHITE, "RTT", () => setShowRtt((v) => !v))}
                {legendBtn(showBuf, COLOR_TEAL, chartDir === "input" ? "Receive Buffer" : "Send Buffer", () => setShowBuf((v) => !v))}
                {legendBtn(showLatency, COLOR_AMBER, "Latency", () => setShowLatency((v) => !v))}
              </div>
            </div>
            <div className="relative w-full h-[154px]">
              <div ref={leftChartRef} className="w-full h-full" />
              {chartNotice}
            </div>
          </div>

          {/* Right Chart */}
          <div className="min-w-0 p-2">
            <div className="flex flex-wrap items-center justify-between gap-2 mb-2">
              <span className="text-[12px] font-medium text-[#D7DCE4]">
                码率、帧率与丢包 ({chartDir === "input" ? "入站 Input" : "出站 Output"})
              </span>
              <div className="flex flex-wrap items-center gap-1">
                {legendBtn(showRate, COLOR_TEAL, "Bitrate", () => setShowRate((v) => !v))}
                {legendBtn(showFps, COLOR_WHITE, "实时帧率", () => setShowFps((v) => !v))}
                {legendBtn(showRetrans, COLOR_AMBER, "重传带宽", () => setShowRetrans((v) => !v))}
                {legendBtn(showDropped, COLOR_CRIMSON, "丢弃流量", () => setShowDropped((v) => !v))}
              </div>
            </div>
            <div className="relative w-full h-[154px]">
              <div ref={rightChartRef} className="w-full h-full" />
              {chartNotice}
            </div>
          </div>
        </div>
        </section>}
      </div>
      {paired ? <div data-testid="route-compare" className="route-compare grid min-w-0 gap-x-3 gap-y-2 xl:grid-cols-2">
        {([["Primary", paired.primary], ["Backup", paired.backup]] as const).map(([role, leg]) => {
          const data = routeData(leg);
          return <section key={role} data-testid="compare-route" data-role={leg.role} className="min-w-0 space-y-2">
            <div data-testid="compare-overview" className="min-w-0 rounded-md border border-[#292e38] bg-[#111316] px-3 py-2">
              <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
                <h2 className="break-all font-semibold">{role} · {leg.node_name || leg.node_id}</h2>
                <HistoryStatus loadedRange={data.loadedRange} historyFailed={data.historyFailed} />
              </div>
              <div className="break-all text-xs text-[#aab4c3]">{leg.node_id} / {leg.channel_id}</div>
              {leg.clock_skew_ms != null && Math.abs(leg.clock_skew_ms) >= 2000 &&
                <p className="text-xs text-amber-300">节点时钟偏差约 {(leg.clock_skew_ms / 1000).toFixed(1)} s · 历史沿用节点采样时间</p>}
              <div className="mt-2"><StreamOverview group={group} leg={data.leg} /></div>
            </div>
            <BroadcastStatistics {...data} />
          </section>;
        })}
      </div> : single && <BroadcastStatistics {...single} />}
    </div>
  );
}

function RangePicker({ onChange }: { onChange: (range: { from: number; to: number }) => void }) {
  const [invalid, setInvalid] = useState(false);
  return (
    <div className="min-w-0 pb-1 text-[11px] text-[#aeb8c7]">
      <form className="flex min-w-0 flex-wrap items-end gap-2 py-1" onSubmit={(event) => {
        event.preventDefault();
        const form = new FormData(event.currentTarget);
        const from = Math.floor(new Date(String(form.get("from"))).getTime() / 1000);
        const to = Math.floor(new Date(String(form.get("to"))).getTime() / 1000);
        const valid = Number.isFinite(from) && Number.isFinite(to) && from < to;
        setInvalid(!valid);
        if (valid) onChange({ from, to });
      }}>
        <label className="grid min-w-0 gap-1">开始<input required type="datetime-local" name="from" className="min-w-0 rounded border border-[#343b48] bg-[#151920] p-1" /></label>
        <label className="grid min-w-0 gap-1">结束<input required type="datetime-local" name="to" className="min-w-0 rounded border border-[#343b48] bg-[#151920] p-1" /></label>
        <button type="submit" className="rounded border border-[#343b48] px-2 py-1">应用</button>
        {invalid && <span role="alert" className="text-[#f87171]">结束时间应晚于开始时间</span>}
      </form>
    </div>
  );
}
