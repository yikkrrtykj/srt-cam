import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { echarts, type ECharts, type SeriesOption, type YAXisComponentOption } from "@/lib/echarts";
import { RotateCcw, X } from "lucide-react";
import { toast } from "sonner";
import type { GroupTimelineResponse, LegLiveView, SignalGroupLiveView } from "@/types";
import { api, formatTime, getCachedTimeline, setCachedTimeline, timelineRoutes } from "@/api";
import { cn } from "@/lib/utils";
import { mergeLiveTimeline, retainFailedTimelineLegs } from "@/lib/rollingTimeline.ts";
import { BroadcastStatistics, HistoryStatus } from "@/components/BroadcastStatistics";
import { StreamOverview } from "@/components/StreamOverview";
import {
  CLOCK_SKEW_LIMIT_MS,
  observedBitrate,
  observedRTT,
  observedSRTLink,
  sameRoute,
  srtPacketsToMbps,
  withLiveAvailability,
} from "@/lib/broadcastTelemetry";
import { srtSingleDropCount, srtGroupDropCount, srtRetransCount } from "@/lib/historicalTelemetry";
import {
  CHART_LABEL_COLOR,
  CHART_SPLIT_COLOR,
  computeGapThresholdSec,
  createDarkTooltipBase,
  createTimeAxis,
} from "@/lib/chartUtils";
import { delayAxisMax } from "@/lib/chartRefresh";
import { wallRoutes } from "@/components/WallDualTelemetry";

interface Props {
  group: SignalGroupLiveView;
  legIdx: number;
  technical: boolean;
  compare?: boolean;
  liveUnavailable: boolean;
  onOpenHistory?: () => void;
}

const LIVE_WINDOWS = [
  { label: "5分钟", sec: 5 * 60 },
  { label: "15分钟", sec: 15 * 60 },
  { label: "30分钟", sec: 30 * 60 },
];

const DIAGNOSTIC_WINDOWS = [
  ...LIVE_WINDOWS,
  { label: "1小时", sec: 3600 },
  { label: "2小时", sec: 2 * 3600 },
  { label: "24小时", sec: 24 * 3600 },
  { label: "72小时", sec: 72 * 3600 },
];

// Broadcast instrument trace colors (no neon purple)
const COLOR_WHITE = "#E6E9EF";
const COLOR_TEAL = "#2DD4BF";
const COLOR_AMBER = "#F59E0B";
const COLOR_CRIMSON = "#EF4444";
const REALTIME_SYNC_GROUP = "srt-cam-realtime-sync";

function formatChartTooltip(raw: unknown): string {
  const items = (Array.isArray(raw) ? raw : [raw]) as Array<{
    axisValue?: number | string;
    marker?: string;
    seriesName?: string;
    value?: unknown;
  }>;
  if (!items.length) return "";
  const lines: string[] = [];
  for (let i = 0; i < items.length; i++) {
    const p = items[i];
    const val = Array.isArray(p.value) ? p.value[1] : p.value;
    if (typeof val !== "number" || !Number.isFinite(val)) continue;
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
    lines.push(`<div style="display:flex;justify-content:space-between;gap:12px;"><span>${p.marker ?? ""}${name}</span><strong style="font-variant-numeric:tabular-nums;">${formatted}</strong></div>`);
  }
  if (!lines.length) return "";
  const tsMs = Array.isArray(items[0].value) ? Number(items[0].value[0]) : Number(items[0].axisValue ?? 0);
  const header = Number.isFinite(tsMs) && tsMs > 0 ? formatTime(Math.floor(tsMs / 1000)) : "";
  return (header ? `<div style="margin-bottom:4px;color:#94a3b8;font-size:11px;">${header}</div>` : "") + lines.join("");
}

const CHART_TOOLTIP = {
  ...createDarkTooltipBase(11.5),
  formatter: formatChartTooltip,
};

function computeRateAndFpsAxes(maxRate: number, maxFps: number) {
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

export function TelemetryChartsAndStats({ group, legIdx, technical, compare = false, liveUnavailable, onOpenHistory }: Props) {
  const serverResetTs = group.stats_reset_ts ?? 0;
  const [prevGroup, setPrevGroup] = useState({ id: group.id, resetTs: serverResetTs });
  const [windowSec, setWindowSec] = useState(5 * 60);
  const [customRange, setCustomRange] = useState<{ from: number; to: number } | null>(null);
  const [localResetOverride, setLocalResetOverride] = useState<{ groupId: string; ts: number } | null>(null);
  const [rangeMode, setRangeMode] = useState<"since_reset" | "window" | "custom">(
    () => (serverResetTs > 0 ? "since_reset" : "window"),
  );
  const [resetBusy, setResetBusy] = useState(false);

  if (prevGroup.id !== group.id) {
    setPrevGroup({ id: group.id, resetTs: serverResetTs });
    setCustomRange(null);
    setLocalResetOverride(null);
    setWindowSec(5 * 60);
    setRangeMode(serverResetTs > 0 ? "since_reset" : "window");
  } else if (prevGroup.resetTs !== serverResetTs) {
    setPrevGroup({ id: group.id, resetTs: serverResetTs });
    setLocalResetOverride(null);
    if (serverResetTs > 0 && (!technical || rangeMode === "since_reset")) {
      setRangeMode("since_reset");
      setCustomRange(null);
    } else if (serverResetTs === 0 && rangeMode === "since_reset") {
      setRangeMode("window");
      setWindowSec(5 * 60);
    }
  }

  // A reset can be applied and cleared by another operator while the first
  // HTTP response is in flight. Compare committed state by identity so a
  // round trip from 0 to a timestamp and back to 0 also counts as a change.
  const committedReset = useRef(prevGroup);
  useLayoutEffect(() => { committedReset.current = prevGroup; }, [prevGroup]);

  function superseded(ts: number) {
    const current = committedReset.current;
    return current.id !== group.id || (current !== prevGroup && current.resetTs !== ts);
  }

  const activeResetTs = localResetOverride?.groupId === group.id ? localResetOverride.ts : serverResetTs;
  const isSinceReset = rangeMode === "since_reset" && activeResetTs > 0;
  const isCustom = rangeMode === "custom" && customRange !== null;
  const routes = timelineRoutes(group.legs, group.peer_revision);
  const scopeKey = JSON.stringify([
    group.id,
    routes,
    rangeMode,
    isSinceReset ? activeResetTs : windowSec,
    isCustom ? customRange.from : null,
    isCustom ? customRange.to : null,
  ]);
  const [historyFailed, setHistoryFailed] = useState(false);
  const [loadedScope, setLoadedScope] = useState(scopeKey);
  const [timeline, setTimeline] = useState<GroupTimelineResponse | null>(() =>
    rangeMode === "window" ? getCachedTimeline(group.id, 5 * 60, undefined, routes) : null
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
  const leftInstRef = useRef<ECharts | null>(null);
  const rightInstRef = useRef<ECharts | null>(null);

  const latestGroup = useRef(group);
  useEffect(() => { latestGroup.current = group; }, [group]);

  const safeIdx = legIdx < group.legs.length ? legIdx : 0;
  const activeLeg = group.legs[safeIdx];
  const paired = compare ? wallRoutes(group) : undefined;
  const showCharts = !technical && !paired && Boolean(activeLeg);

  // Initial history load + light 60s/120s SQLite reconciliation; live 2s ticks come from SSE below.
  useEffect(() => {
    let active = true;
    let inFlight = false;
    let currentCtrl: AbortController | null = null;
    let nextTimer: number | null = null;
    const pollSpan = isSinceReset ? Math.max(0, Math.floor(Date.now() / 1000) - activeResetTs) : windowSec;
    const pollMs = pollSpan >= 6 * 3600 ? 120000 : 60000;

    const cached = rangeMode === "window" ? getCachedTimeline(group.id, windowSec, undefined, routes) : null;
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
            if (isCustom) return loaded;
            if (isSinceReset) {
              return mergeLiveTimeline(
                loaded,
                prev,
                latestGroup.current,
                Math.max(60, now - activeResetTs),
                activeResetTs + 1,
              );
            }
            return mergeLiveTimeline(loaded, prev, latestGroup.current, windowSec);
          });
          setHistoryFailed(false);
        }
      }
      try {
        const fromTS = isSinceReset
          ? activeResetTs + 1
          : isCustom
            ? customRange.from
            : now - windowSec;
        const toTS = isSinceReset
          ? Math.max(now, activeResetTs + 1)
          : isCustom
            ? customRange.to
            : now;
        const res = await api.timeline(group.id, fromTS, toTS, {
          signal: ctrl.signal,
          bypassCache: bypassCache || isSinceReset,
          routes,
          onPartial: display,
          exactRange: isCustom || isSinceReset,
        });
        display(res);
      } catch {
        if (active && !ctrl.signal.aborted) setHistoryFailed(true);
      } finally {
        inFlight = false;
        if (currentCtrl === ctrl) currentCtrl = null;
        if (active && !isCustom) {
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
  }, [group.id, windowSec, customRange, rangeMode, isSinceReset, isCustom, activeResetTs, scopeKey, routes]);

  // Reconcile SQLite and live samples without restarting the SSE stream.
  useEffect(() => {
    if (isCustom || loadedScope !== scopeKey || liveUnavailable || historyFailed) return;
    setTimeline(prev => {
      if (!prev || prev.group.id !== group.id) return prev;
      if (isSinceReset) {
        return mergeLiveTimeline(
          prev,
          null,
          group,
          Math.max(60, Math.floor(Date.now() / 1000) - activeResetTs),
          activeResetTs + 1,
        );
      }
      return mergeLiveTimeline(prev, null, group, windowSec);
    });
  }, [group, windowSec, isCustom, isSinceReset, activeResetTs, loadedScope, scopeKey, liveUnavailable, historyFailed]);

  // Keep the timeline cache aligned outside the setTimeline updater (StrictMode-safe).
  useEffect(() => {
    if (!timeline || isCustom || isSinceReset || loadedScope !== scopeKey || timeline.group.id !== group.id) return;
    setCachedTimeline(group.id, windowSec, timeline, true);
  }, [timeline, group.id, windowSec, isCustom, isSinceReset, loadedScope, scopeKey]);

  // Manage ECharts instances and ResizeObserver strictly on chart mount/unmount.
  useEffect(() => {
    if (!showCharts) {
      echarts.disconnect(REALTIME_SYNC_GROUP);
      leftInstRef.current?.dispose();
      rightInstRef.current?.dispose();
      leftInstRef.current = null;
      rightInstRef.current = null;
      return;
    }
    const leftEl = leftChartRef.current;
    const rightEl = rightChartRef.current;
    if (!leftEl || !rightEl) return;

    const cLeft = echarts.init(leftEl);
    const cRight = echarts.init(rightEl);
    cLeft.group = REALTIME_SYNC_GROUP;
    cRight.group = REALTIME_SYNC_GROUP;
    echarts.connect(REALTIME_SYNC_GROUP);
    leftInstRef.current = cLeft;
    rightInstRef.current = cRight;

    const ro = new ResizeObserver(() => {
      cLeft.resize();
      cRight.resize();
    });
    ro.observe(leftEl);
    ro.observe(rightEl);

    return () => {
      ro.disconnect();
      echarts.disconnect(REALTIME_SYNC_GROUP);
      cLeft.dispose();
      cRight.dispose();
      leftInstRef.current = null;
      rightInstRef.current = null;
    };
  }, [showCharts]);

  const activeLegHistory = useMemo(() => {
    if (!timeline || loadedScope !== scopeKey || timeline.group.id !== group.id || !activeLeg) return null;
    return timeline.legs.find((l) => sameRoute(l.leg, activeLeg)) ?? null;
  }, [timeline, activeLeg, group.id, loadedScope, scopeKey]);

  // Update chart options in a single pass over samples without recreating instances or ResizeObserver.
  useEffect(() => {
    if (!showCharts) return;
    const cLeft = leftInstRef.current;
    const cRight = rightInstRef.current;
    if (!cLeft || !cRight) return;
    if (!timeline || !activeLegHistory) {
      cLeft.clear();
      cRight.clear();
      return;
    }

    const chartRange = activeLegHistory.retained_range ?? { from: timeline.from_ts, to: timeline.to_ts };
    const axisFrom = isSinceReset ? activeResetTs : chartRange.from;
    const axisTo = isSinceReset ? Math.max(chartRange.to, activeResetTs + 10) : chartRange.to;
    const spanSec = isSinceReset
      ? Math.max(10, axisTo - axisFrom)
      : isCustom
        ? Math.max(1, chartRange.to - chartRange.from)
        : Math.max(chartRange.to - chartRange.from, windowSec);
    const gapThresholdSec = computeGapThresholdSec(spanSec);
    const cadenceSec = activeLegHistory.sample_interval_sec ?? 2;
    const isInput = chartDir === "input";
    const xAxis = createTimeAxis(axisFrom, axisTo, spanSec, 10);

    const samples = activeLegHistory.samples;
    const rttData: Array<[number, number | null]> = [];
    const bufData: Array<[number, number | null]> = [];
    const latData: Array<[number, number | null]> = [];
    const rateData: Array<[number, number | null]> = [];
    const fpsData: Array<[number, number | null]> = [];
    const retransData: Array<[number, number | null]> = [];
    const droppedData: Array<[number, number | null]> = [];

    let leftHasPositive = false;
    let maxRate = 0;
    let maxFps = 0;
    const firstEndTs = samples[0]?.timeline_bucket?.latest_ts ?? samples[0]?.ts ?? 0;
    const firstDt = samples.length > 1 ? Math.max(samples[1].ts - firstEndTs, cadenceSec) : cadenceSec;

    for (let i = 0; i < samples.length; i++) {
      const s = samples[i];
      const tsMs = s.ts * 1000;
      const prevEndTs = i > 0 ? (samples[i - 1].timeline_bucket?.latest_ts ?? samples[i - 1].ts) : 0;
      const isGap = i > 0 && s.ts - prevEndTs > gapThresholdSec;
      const gapMs = isGap ? (prevEndTs + 1) * 1000 : 0;
      const dt = i > 0 ? Math.max(s.ts - prevEndTs, cadenceSec) : firstDt;
      const bondingEnabled = isInput ? s.ingest_bonding?.enabled : s.egress_bonding?.enabled;
      const dirLinked = observedSRTLink(s, isInput);

      if (showRtt) {
        if (isGap) rttData.push([gapMs, null]);
        const rtt = observedRTT(s, isInput);
        if (rtt != null) {
          leftHasPositive = true;
          rttData.push([tsMs, Number(rtt.toFixed(1))]);
        } else {
          rttData.push([tsMs, null]);
        }
      }
      if (showBuf) {
        if (isGap) bufData.push([gapMs, null]);
        if (dirLinked && !bondingEnabled) {
          const v = (isInput ? s.src_buf_ms : s.dst_buf_ms) ?? 0;
          if (v > 0) leftHasPositive = true;
          bufData.push([tsMs, Number(v.toFixed(1))]);
        } else {
          bufData.push([tsMs, null]);
        }
      }
      if (showLatency) {
        if (isGap) latData.push([gapMs, null]);
        const lat = (isInput ? s.src_tsbpd_ms : s.dst_tsbpd_ms) ?? 0;
        if (dirLinked && !bondingEnabled && lat > 0) {
          leftHasPositive = true;
          latData.push([tsMs, Number(lat.toFixed(1))]);
        } else {
          latData.push([tsMs, null]);
        }
      }

      const rateVal = observedBitrate(s, isInput);
      if (rateVal != null && rateVal > maxRate) maxRate = rateVal;
      if (showRate) {
        if (isGap) rateData.push([gapMs, null]);
        rateData.push([tsMs, rateVal != null ? Number(rateVal.toFixed(2)) : null]);
      }

      const rawFps = s.video_fps ?? 0;
      const fpsVal = (isInput ? dirLinked : observedSRTLink(s, true)) && rawFps > 0
        ? Number(rawFps.toFixed(2))
        : null;
      if (fpsVal != null && fpsVal > maxFps) maxFps = fpsVal;
      if (showFps) {
        if (isGap) fpsData.push([gapMs, null]);
        fpsData.push([tsMs, fpsVal]);
      }

      const retransMbps = srtPacketsToMbps(s, isInput, srtRetransCount(s, isInput), dt, cadenceSec);
      if (retransMbps != null && retransMbps > maxRate) maxRate = retransMbps;
      if (showRetrans) {
        if (isGap) retransData.push([gapMs, null]);
        retransData.push([tsMs, retransMbps]);
      }

      const dropCnt = bondingEnabled ? srtGroupDropCount(s, isInput) : srtSingleDropCount(s, isInput);
      const dropMbps = srtPacketsToMbps(s, isInput, dropCnt, dt, cadenceSec);
      if (dropMbps != null && dropMbps > maxRate) maxRate = dropMbps;
      if (showDropped) {
        if (isGap) droppedData.push([gapMs, null]);
        droppedData.push([tsMs, dropMbps]);
      }
    }

    // Chart 1: Single-direction Delay & Buffer (ms), <= 3 series
    const leftSeries: SeriesOption[] = [];
    if (showRtt) {
      leftSeries.push({
        name: "RTT (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_WHITE },
        lineStyle: { width: 1.7, color: COLOR_WHITE },
        data: rttData,
      });
    }
    if (showBuf) {
      leftSeries.push({
        name: isInput ? "Receive Buffer (ms)" : "Send Buffer (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_TEAL },
        lineStyle: { width: 1.5, color: COLOR_TEAL },
        data: bufData,
      });
    }
    if (showLatency) {
      leftSeries.push({
        name: isInput ? "Input Latency (ms)" : "Output Latency (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_AMBER },
        lineStyle: { width: 1.5, color: COLOR_AMBER },
        data: latData,
      });
    }

    cLeft.setOption(
      {
        animation: false,
        tooltip: CHART_TOOLTIP,
        grid: { left: 44, right: 12, top: 22, bottom: 20 },
        xAxis,
        yAxis: {
          type: "value",
          name: "ms",
          nameGap: 6,
          nameTextStyle: { color: CHART_LABEL_COLOR, fontSize: 10 },
          min: 0,
          minInterval: 1,
          max: delayAxisMax(leftHasPositive),
          splitLine: { lineStyle: { color: CHART_SPLIT_COLOR } },
          axisLabel: { color: CHART_LABEL_COLOR, fontSize: 10 },
        },
        series: leftSeries,
      },
      { replaceMerge: ["series"] }
    );

    // Chart 2: Bitrate (Mb/s), Live Video FPS (fps), Retransmit (Mb/s), Dropped (Mb/s) — 2 Y-axes only
    const rightSeries: SeriesOption[] = [];
    if (showRate) {
      rightSeries.push({
        name: isInput ? "Input Bitrate (Mb/s)" : "Output Bitrate (Mb/s)",
        type: "line",
        yAxisIndex: 0,
        showSymbol: false,
        itemStyle: { color: COLOR_TEAL },
        lineStyle: { width: 1.8, color: COLOR_TEAL },
        areaStyle: { color: "rgba(45, 212, 191, 0.12)" },
        data: rateData,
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
        data: fpsData,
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
        data: retransData,
      });
    }
    if (showDropped) {
      rightSeries.push({
        name: "丢弃流量 (Mb/s)",
        type: "bar",
        yAxisIndex: 0,
        barMaxWidth: 5,
        itemStyle: { color: COLOR_CRIMSON },
        data: droppedData,
      });
    }

    const axes = computeRateAndFpsAxes(maxRate, maxFps);
    const rightYAxis: YAXisComponentOption[] = [
      {
        type: "value",
        name: "Mb/s",
        nameGap: 6,
        nameTextStyle: { color: COLOR_TEAL, fontSize: 10 },
        min: 0,
        max: axes.rateMax,
        interval: axes.rateInterval,
        splitLine: { lineStyle: { color: CHART_SPLIT_COLOR } },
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
        tooltip: CHART_TOOLTIP,
        grid: { left: 40, right: 40, top: 22, bottom: 20 },
        xAxis,
        yAxis: rightYAxis,
        series: rightSeries,
      },
      { replaceMerge: ["series"] }
    );
  }, [
    showCharts,
    timeline,
    activeLegHistory,
    windowSec,
    customRange,
    isSinceReset,
    isCustom,
    activeResetTs,
    chartDir,
    showRtt,
    showBuf,
    showLatency,
    showRate,
    showFps,
    showRetrans,
    showDropped,
  ]);

  const responseRange = useMemo(
    () => (loadedScope === scopeKey && timeline?.group.id === group.id
      ? { from: timeline.from_ts, to: timeline.to_ts }
      : undefined),
    [loadedScope, scopeKey, timeline, group.id],
  );
  const selected = isCustom
    ? customRange
    : isSinceReset && responseRange
      ? { from: activeResetTs, to: Math.max(activeResetTs, responseRange.to) }
      : responseRange;

  const { single, pairedRoutes } = useMemo(() => {
    const build = (leg: LegLiveView) => {
      const history = responseRange ? timeline?.legs.find((l) => sameRoute(l.leg, leg)) : undefined;
      // A returned group range only covers the routes actually present in that response.
      const loadedRange = history && (
        history.error
          ? history.retained_range
          : isSinceReset && responseRange
            ? { from: activeResetTs, to: Math.max(activeResetTs, responseRange.to) }
            : responseRange
      );
      const events = history?.retained_events ?? (responseRange ? timeline?.events ?? [] : []);
      const relayRange = loadedRange ?? selected;
      const points = history?.samples ?? [];
      const relayPoints = relayRange ? points.filter((p) => {
        const bounds = p.relay_interval_bounds;
        return !bounds || (bounds.from_ms >= relayRange.from * 1000 && bounds.to_ms < (relayRange.to + 1) * 1000);
      }) : [];
      return {
        group, leg: withLiveAvailability(leg, liveUnavailable), points, relayPoints, range: selected, loadedRange, events,
        cadence: history?.sample_interval_sec, historical: isCustom, technical,
        comparison: Boolean(paired), historyFailed: historyFailed || Boolean(history?.error || (responseRange && !history)),
        sinceResetTs: isSinceReset ? activeResetTs : undefined,
      };
    };
    if (paired) {
      return {
        single: null,
        pairedRoutes: [
          ["Primary", paired.primary, build(paired.primary)],
          ["Backup", paired.backup, build(paired.backup)],
        ] as const,
      };
    }
    return {
      single: activeLeg ? build(activeLeg) : null,
      pairedRoutes: null,
    };
  }, [group, activeLeg, paired, timeline, responseRange, selected, liveUnavailable, isCustom, isSinceReset, activeResetTs, technical, historyFailed]);

  if (!activeLeg) return null;

  async function handleResetStats() {
    const targetGroupId = group.id;
    const targetGroupName = group.name;
    setResetBusy(true);
    try {
      const res = await api.resetSignalStats(targetGroupId, false);
      if (superseded(res.stats_reset_ts)) return;
      setLocalResetOverride({ groupId: targetGroupId, ts: res.stats_reset_ts });
      setCustomRange(null);
      setRangeMode("since_reset");
      toast.success(`已清零 ${targetGroupName} 统计计数（历史库保留）`);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "清零统计计数失败");
    } finally {
      setResetBusy(false);
    }
  }

  async function handleClearReset() {
    const targetGroupId = group.id;
    const targetGroupName = group.name;
    setResetBusy(true);
    try {
      await api.resetSignalStats(targetGroupId, true);
      if (superseded(0)) return;
      setLocalResetOverride({ groupId: targetGroupId, ts: 0 });
      if (rangeMode === "since_reset") {
        setRangeMode("window");
        setWindowSec(5 * 60);
      }
      toast.success(`已清除 ${targetGroupName} 清零起点`);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "清除清零起点失败");
    } finally {
      setResetBusy(false);
    }
  }

  const chartNotice = single && (
    !single.loadedRange ? (
      <div className="pointer-events-none absolute inset-0 flex items-center justify-center text-[11.5px] text-[#aab4c3]">
        {single.historyFailed ? "历史曲线不可用" : "正在加载曲线数据..."}
      </div>
    ) : isSinceReset && single.points.length === 0 && !single.historyFailed ? (
      <div className="pointer-events-none absolute inset-0 flex items-center justify-center text-[11.5px] text-[#aab4c3]">
        已清零 · 等待新采样...
      </div>
    ) : null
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

  const windows = technical ? DIAGNOSTIC_WINDOWS : LIVE_WINDOWS;
  const activeExtendedWindow = !technical && rangeMode === "window"
    ? DIAGNOSTIC_WINDOWS.find((w) => w.sec === windowSec && !LIVE_WINDOWS.some((lw) => lw.sec === w.sec))
    : undefined;
  const resetControls = (
    <div className="flex flex-wrap items-center gap-1.5 pb-1.5">
      <button
        type="button"
        data-testid="reset-stats-btn"
        disabled={resetBusy}
        onClick={() => void handleResetStats()}
        className="inline-flex items-center gap-1 rounded border border-[#343b48] bg-[#151920] px-2 py-0.5 text-[11px] font-medium text-[#D7DCE4] hover:border-[#4c5566] hover:text-[#F1F3F6] disabled:opacity-50 cursor-pointer"
      >
        <RotateCcw className="h-3 w-3" />
        Reset 统计
      </button>
      {activeResetTs > 0 && (
        <span className="inline-flex items-center gap-1 rounded border border-[#2a303b] bg-[#141820] px-1.5 py-0.5 text-[11px] tabular-nums text-[#aeb8c7]">
          清零于 {formatTime(activeResetTs)}
          <button
            type="button"
            data-testid="clear-reset-btn"
            aria-label="清除清零起点"
            disabled={resetBusy}
            onClick={() => void handleClearReset()}
            className="rounded p-0.5 text-[#7c8596] hover:bg-[#232936] hover:text-[#f1f3f6] disabled:opacity-50 cursor-pointer"
          >
            <X className="h-3 w-3" />
          </button>
        </span>
      )}
      {!technical && !compare && onOpenHistory && (
        <button
          type="button"
          data-testid="open-history-btn"
          onClick={onOpenHistory}
          className="rounded border border-[#2a303b] px-2 py-0.5 text-[11px] text-[#98a1b0] hover:border-[#3e4656] hover:text-[#e6e9ef] cursor-pointer"
        >
          历史趋势 →
        </button>
      )}
    </div>
  );

  // ==============================================================
  return (
    <div className="min-w-0 space-y-2">
      {/* Charts Panel with Underline Time Window Tabs */}
      <div className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#1E222B] px-4 pt-2.5">
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1" role="group" aria-label="时间窗口">
            {activeResetTs > 0 && (
              <button
                type="button"
                aria-pressed={isSinceReset}
                onClick={() => { setCustomRange(null); setRangeMode("since_reset"); }}
                className={cn(
                  "relative pb-2.5 text-[12px] font-medium transition-colors cursor-pointer",
                  isSinceReset
                    ? "text-[#F1F3F6] after:absolute after:inset-x-0 after:bottom-[-1px] after:h-[2px] after:bg-[#F1F3F6]"
                    : "text-[#7C8596] hover:text-[#D1D7E2]"
                )}
              >
                自清零
              </button>
            )}
            {windows.map((w) => (
              <button
                key={w.label}
                type="button"
                aria-pressed={rangeMode === "window" && windowSec === w.sec}
                onClick={() => { setCustomRange(null); setRangeMode("window"); setWindowSec(w.sec); }}
                className={cn(
                  "relative pb-2.5 text-[12px] font-medium transition-colors cursor-pointer",
                  rangeMode === "window" && windowSec === w.sec
                    ? "text-[#F1F3F6] after:absolute after:inset-x-0 after:bottom-[-1px] after:h-[2px] after:bg-[#F1F3F6]"
                    : "text-[#7C8596] hover:text-[#D1D7E2]"
                )}
              >
                {w.label}
              </button>
            ))}
            {activeExtendedWindow && (
              <span data-testid="extended-window-badge" className="inline-flex items-center gap-1 rounded border border-[#343b48] bg-[#171c24] px-2 py-0.5 mb-1.5 text-[11px] font-medium text-[#F1F3F6]">
                当前窗口：{activeExtendedWindow.label}
                <button
                  type="button"
                  aria-label="返回 5 分钟实时"
                  onClick={() => { setCustomRange(null); setRangeMode("window"); setWindowSec(5 * 60); }}
                  className="rounded p-0.5 text-[#8b95a7] hover:bg-[#232936] hover:text-[#f1f3f6] cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </span>
            )}
            {!technical && isCustom && (
              <span data-testid="custom-range-badge" className="inline-flex items-center gap-1 rounded border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 mb-1.5 text-[11px] font-medium text-amber-200">
                自定义时段 · 实时已暂停
                <button
                  type="button"
                  aria-label="退出自定义时段"
                  onClick={() => { setCustomRange(null); setRangeMode(activeResetTs > 0 ? "since_reset" : "window"); setWindowSec(5 * 60); }}
                  className="rounded p-0.5 text-amber-200/80 hover:bg-amber-500/20 hover:text-amber-100 cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </span>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {resetControls}
            {technical && (
              <RangePicker onChange={(range) => { setCustomRange(range); setRangeMode("custom"); }} />
            )}
            {!paired && <span className="tabular pb-2 text-[11px] text-[#6B7485]">
              {activeLeg.src_device || "发端"} → {activeLeg.node_id} (:{activeLeg.in_port} / :
              {activeLeg.out_port}) → {activeLeg.dst_device || "收端"}
            </span>}
          </div>
        </div>

        {!technical && single && <section aria-label="Transmission Charts" data-testid="transmission-charts">
        <div className="flex flex-wrap items-center justify-between gap-2 px-3 pt-2">
          <h3 className="text-[13px] font-semibold text-[#edf1f6]">Transmission Charts</h3>
          <HistoryStatus loadedRange={single.loadedRange} historyFailed={single.historyFailed} sinceResetTs={single.sinceResetTs} hasSamples={single.points.length > 0} />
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
      {pairedRoutes ? <div data-testid="route-compare" className="route-compare grid min-w-0 gap-x-3 gap-y-2 xl:grid-cols-2">
        {pairedRoutes.map(([role, leg, data]) => (
          <section key={role} data-testid="compare-route" data-role={leg.role} className="min-w-0 space-y-2">
            <div data-testid="compare-overview" className="min-w-0 rounded-md border border-[#292e38] bg-[#111316] px-3 py-2">
              <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
                <h2 className="break-all font-semibold">{role} · {leg.node_name || leg.node_id}</h2>
                <HistoryStatus loadedRange={data.loadedRange} historyFailed={data.historyFailed} sinceResetTs={data.sinceResetTs} hasSamples={data.points.length > 0} />
              </div>
              <div className="break-all text-xs text-[#aab4c3]">{leg.node_id} / {leg.channel_id}</div>
              {leg.clock_skew_ms != null && Math.abs(leg.clock_skew_ms) >= CLOCK_SKEW_LIMIT_MS &&
                <p className="text-xs text-amber-300">节点时钟偏差约 {(leg.clock_skew_ms / 1000).toFixed(1)} s · 历史沿用节点采样时间</p>}
              <div className="mt-2"><StreamOverview group={group} leg={data.leg} /></div>
            </div>
            <BroadcastStatistics {...data} />
          </section>
        ))}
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
