import { useEffect, useMemo, useRef, useState } from "react";
import * as echarts from "echarts";
import { Check, Copy } from "lucide-react";
import { toast } from "sonner";
import type {
  ChannelSample,
  GroupTimelineResponse,
  LegLiveView,
  NodeLiveStatus,
  SignalGroupLiveView,
} from "@/types";
import {
  api,
  formatBytes,
  formatPct,
  formatTime,
  formatUptime,
  getCachedTimeline,
  resolveNodeHost,
  setCachedTimeline,
} from "@/api";
import { cn } from "@/lib/utils";
import { copyToClipboard } from "@/lib/clipboard";

interface Props {
  group: SignalGroupLiveView;
  nodes: NodeLiveStatus[];
  legIdx: number;
  layout: "wide" | "inspector";
}

const WINDOWS = [
  { label: "5分钟", short: "5m", sec: 5 * 60 },
  { label: "15分钟", short: "15m", sec: 15 * 60 },
  { label: "30分钟", short: "30m", sec: 30 * 60 },
  { label: "2小时", short: "2h", sec: 2 * 3600 },
  { label: "24小时", short: "24h", sec: 24 * 3600 },
];

// Broadcast instrument trace colors (no neon purple)
const COLOR_WHITE = "#E6E9EF";
const COLOR_CYAN = "#38BDF8";
const COLOR_TEAL = "#2DD4BF";
const COLOR_AMBER = "#F59E0B";
const COLOR_CRIMSON = "#EF4444";
const REALTIME_SYNC_GROUP = "srt-cam-realtime-sync";

function statsUnavailable(s: ChannelSample): boolean {
  return s.fault_code === "NO_NATIVE_STATS" || s.fault_code === "STATS_STALE" || s.fault_code === "NODE_UNREACHABLE";
}

function intervalTS(s: ChannelSample, side: "ingest_ts" | "egress_ts") {
  return s.timeline_bucket ? s.timeline_bucket[side] : s[side];
}

function protocolPackets(s: ChannelSample, side: "src" | "dst"): number {
  if (s.protocol_counters_version === 1) return s[`${side}_protocol_packets`] ?? 0;
  return s[`${side}_packets`] ?? 0;
}

function srcStatusText(leg: LegLiveView): { label: string; cls: string } {
  if (!leg.node_online) return { label: "管理遥测不可达", cls: "text-[#FBBF24]" };
  const s = leg.sample;
  if (s.fault_code === "IDLE_EXPECTED_OFF") return { label: "待机", cls: "text-[#8B94A5]" };
  if (s.fault_code === "CLOUD_PROCESS_DOWN") return { label: "通道未启动", cls: "text-[#F87171]" };
  if (statsUnavailable(s)) return { label: "媒体状态待确认", cls: "text-[#FBBF24]" };
  if (!s.src_connected && s.src_mbps < 0.1) return { label: "未连接", cls: "text-[#F87171]" };
  if (s.src_mbps < 0.1) return { label: "无信号", cls: "text-[#F87171]" };
  if (s.fault_code === "UPSTREAM_DEGRADED") return { label: "推流波动", cls: "text-[#FBBF24]" };
  return { label: "正常推流", cls: "text-[#4ADE80]" };
}

function dstStatusText(leg: LegLiveView): { label: string; cls: string } {
  if (!leg.node_online) return { label: "管理遥测不可达", cls: "text-[#FBBF24]" };
  const s = leg.sample;
  if (s.fault_code === "IDLE_EXPECTED_OFF") return { label: "待机", cls: "text-[#8B94A5]" };
  if (s.fault_code === "CLOUD_PROCESS_DOWN") return { label: "通道未启动", cls: "text-[#F87171]" };
  if (statsUnavailable(s)) return { label: "媒体状态待确认", cls: "text-[#FBBF24]" };
  if (s.fault_code === "DOWNSTREAM_OFFLINE") return { label: "待拉流", cls: "text-[#FBBF24]" };
  if (s.dst_mbps < 0.1) return { label: "未连接", cls: "text-[#F87171]" };
  if (s.fault_code === "DOWNSTREAM_DEGRADED") return { label: "拉流波动", cls: "text-[#FBBF24]" };
  return { label: "本机出站有流量", cls: "text-[#4ADE80]" };
}

function toSeries<T extends { ts: number }>(
  items: T[],
  gapThresholdSec: number,
  pick: (item: T, dtSec: number) => number | null
): Array<[number, number | null]> {
  const out: Array<[number, number | null]> = [];
  for (let i = 0; i < items.length; i++) {
    const cur = items[i];
    const dtSec = i > 0 ? Math.max(cur.ts - items[i - 1].ts, 2) : 2;
    if (i > 0 && cur.ts - items[i - 1].ts > gapThresholdSec) {
      out.push([(items[i - 1].ts + 1) * 1000, null]);
    }
    out.push([cur.ts * 1000, pick(cur, dtSec)]);
  }
  return out;
}

function fpsSeriesPoint(s: ChannelSample): number | null {
  const fps = s.video_fps ?? 0;
  if (fps > 0) return Number(fps.toFixed(2));
  if (s.src_connected && s.src_mbps >= 0.1) return null;
  return 0;
}

function legRetransMbps(mbps: number, pkts: number, retrans: number, dtSec: number): number {
  if (retrans <= 0) return 0;
  if (pkts > 0 && mbps > 0) {
    return (mbps * retrans) / pkts;
  }
  return (retrans * 1360 * 8) / (Math.max(dtSec, 2) * 1e6);
}

function calcRetransMbps(s: ChannelSample, dtSec: number): number {
  const srcVal = legRetransMbps(s.src_mbps, protocolPackets(s, "src"), s.src_retrans, dtSec);
  const dstVal = legRetransMbps(s.dst_mbps, protocolPackets(s, "dst"), s.dst_retrans, dtSec);
  return Number((srcVal + dstVal).toFixed(3));
}

function calcRateAndFpsAxes(samples: ChannelSample[]): {
  rateMax: number;
  rateInterval: number;
  fpsMin: number;
  fpsMax: number;
  fpsInterval: number;
} {
  let maxRate = 0;
  let maxFps = 0;
  for (let i = 0; i < samples.length; i++) {
    const s = samples[i];
    if (s.src_mbps > maxRate) maxRate = s.src_mbps;
    const dt = i > 0 ? Math.max(s.ts - samples[i - 1].ts, 2) : 2;
    const r = calcRetransMbps(s, dt);
    if (r > maxRate) maxRate = r;
    const f = s.video_fps ?? 0;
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

function calcMinMaxPositive(samples: ChannelSample[], pick: (s: ChannelSample) => number): [number, number] | null {
  let minV = Infinity;
  let maxV = 0;
  for (const s of samples) {
    const v = pick(s);
    if (v > 0) {
      if (v < minV) minV = v;
      if (v > maxV) maxV = v;
    }
  }
  if (!Number.isFinite(minV) || maxV <= 0) return null;
  return [minV, maxV];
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

export function TelemetryChartsAndStats({ group, nodes, legIdx, layout }: Props) {
  const [windowSec, setWindowSec] = useState(5 * 60);
  const [timeline, setTimeline] = useState<GroupTimelineResponse | null>(() =>
    getCachedTimeline(group.id, 5 * 60)
  );
  const [copiedKey, setCopiedKey] = useState("");

  const [showRtt, setShowRtt] = useState(true);
  const [showDstRtt, setShowDstRtt] = useState(true);
  const [showLatency, setShowLatency] = useState(true);
  const [showRecvBuf, setShowRecvBuf] = useState(true);

  const [showRate, setShowRate] = useState(true);
  const [showFps, setShowFps] = useState(true);
  const [showRetrans, setShowRetrans] = useState(true);
  const [showDropped, setShowDropped] = useState(true);

  const leftChartRef = useRef<HTMLDivElement>(null);
  const rightChartRef = useRef<HTMLDivElement>(null);
  const leftInstRef = useRef<echarts.ECharts | null>(null);
  const rightInstRef = useRef<echarts.ECharts | null>(null);

  const safeIdx = legIdx < group.legs.length ? legIdx : 0;
  const activeLeg = group.legs[safeIdx];

  // Initial history load + light 60s SQLite reconciliation; live 2s ticks come from SSE below.
  useEffect(() => {
    let active = true;
    let inFlight = false;
    let currentCtrl: AbortController | null = null;
    let nextTimer: number | null = null;
    const pollMs = windowSec >= 6 * 3600 ? 120000 : 60000;

    const cached = getCachedTimeline(group.id, windowSec);
    setTimeline((prev) => cached ?? (prev?.group.id === group.id ? prev : null));

    async function load(bypassCache: boolean) {
      if (!active || inFlight) return;
      inFlight = true;
      const ctrl = new AbortController();
      currentCtrl = ctrl;
      const now = Math.floor(Date.now() / 1000);
      try {
        const res = await api.timeline(group.id, now - windowSec, now, {
          signal: ctrl.signal,
          bypassCache,
        });
        if (active && !ctrl.signal.aborted) setTimeline(res);
      } catch {
        // retain last snapshot
      } finally {
        inFlight = false;
        if (currentCtrl === ctrl) currentCtrl = null;
        if (active) {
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
  }, [group.id, windowSec]);

  // Append incoming 2s live SSE samples directly into the loaded timeline window
  // so charts stay live without hammering /api/v1/timeline every 5s over slow WAN links.
  useEffect(() => {
    if (!activeLeg || activeLeg.sample.ts <= 0) return;
    const liveTS = activeLeg.sample.ts;
    setTimeline((prev) => {
      if (!prev || prev.group.id !== group.id) return prev;
      let changed = false;
      const nextTo = Math.max(prev.to_ts, liveTS);
      const nextFrom = Math.max(prev.from_ts, nextTo - windowSec);
      const nextLegs = prev.legs.map((lt) => {
        const liveLeg = group.legs.find(
          (l) => l.node_id === lt.leg.node_id && l.channel_id === lt.leg.channel_id
        );
        if (!liveLeg || liveLeg.sample.ts <= 0) return lt;
        const ls = liveLeg.sample;
        const last = lt.samples[lt.samples.length - 1];
        if (last && ls.ts <= last.ts) return lt;
        changed = true;
        const trimmed = lt.samples.filter((pt) => pt.ts >= nextFrom - 10);
        trimmed.push(ls);
        return { ...lt, samples: trimmed };
      });
      if (!changed) return prev;
      const next: GroupTimelineResponse = {
        ...prev,
        from_ts: nextFrom,
        to_ts: nextTo,
        live_group: group,
        legs: nextLegs,
      };
      setCachedTimeline(group.id, windowSec, next);
      return next;
    });
  }, [group, activeLeg, windowSec]);

  useEffect(() => {
    return () => {
      leftInstRef.current?.dispose();
      rightInstRef.current?.dispose();
      leftInstRef.current = null;
      rightInstRef.current = null;
    };
  }, []);

  const activeLegHistory = useMemo(() => {
    if (!timeline || !activeLeg) return null;
    return (
      timeline.legs.find(
        (l) => l.leg.node_id === activeLeg.node_id && l.leg.channel_id === activeLeg.channel_id
      ) ?? timeline.legs[safeIdx] ?? null
    );
  }, [timeline, activeLeg, safeIdx]);

  useEffect(() => {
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
    const tooltipStyle = {
      trigger: "axis" as const,
      confine: true,
      appendToBody: true,
      axisPointer: { type: "line" as const, lineStyle: { color: "#4E5768", type: "dashed" as const } },
      backgroundColor: "rgba(17, 19, 24, 0.96)",
      borderColor: "#2C3240",
      textStyle: { color: "#F1F3F6", fontSize: 11.5 },
    };

    const spanSec = Math.max(timeline.to_ts - timeline.from_ts, windowSec);
    const gapThresholdSec = Math.max(30, Math.ceil((spanSec / 600) * 3));

    const xAxis = {
      type: "time" as const,
      min: timeline.from_ts * 1000,
      max: timeline.to_ts * 1000,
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

    // Chart 1: Delay & Buffer (ms)
    const leftSeries: echarts.SeriesOption[] = [];
    let leftHasPositive = false;
    if (showLatency) {
      leftSeries.push({
        name: "设定缓冲 (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_AMBER },
        lineStyle: { width: 1.5, color: COLOR_AMBER },
        data: toSeries(samples, gapThresholdSec, (s) => {
          if (s.src_tsbpd_ms > 0) leftHasPositive = true;
          return Number(s.src_tsbpd_ms.toFixed(0));
        }),
      });
    }
    if (showRecvBuf) {
      leftSeries.push({
        name: "接收缓冲 (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_TEAL },
        lineStyle: { width: 1.5, color: COLOR_TEAL },
        data: toSeries(samples, gapThresholdSec, (s) => {
          const v = s.src_buf_ms ?? 0;
          if (v > 0) leftHasPositive = true;
          return Number(v.toFixed(1));
        }),
      });
    }
    if (showRtt) {
      leftSeries.push({
        name: "入站 RTT (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_WHITE },
        lineStyle: { width: 1.7, color: COLOR_WHITE },
        data: toSeries(samples, gapThresholdSec, (s) => {
          if (s.src_rtt_ms > 0) leftHasPositive = true;
          return Number(s.src_rtt_ms.toFixed(1));
        }),
      });
    }
    if (showDstRtt) {
      leftSeries.push({
        name: "出站 RTT (ms)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_CYAN },
        lineStyle: { width: 1.3, type: "dashed", color: COLOR_CYAN },
        data: toSeries(samples, gapThresholdSec, (s) => {
          if (s.dst_rtt_ms > 0) leftHasPositive = true;
          return Number(s.dst_rtt_ms.toFixed(1));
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

    // Chart 2: Bitrate (Mb/s), Live Video FPS (fps), Retransmit (Mb/s), Dropped (pkt)
    const rightSeries: echarts.SeriesOption[] = [];
    if (showRate) {
      rightSeries.push({
        name: "实时码率 (Mb/s)",
        type: "line",
        showSymbol: false,
        itemStyle: { color: COLOR_TEAL },
        lineStyle: { width: 1.8, color: COLOR_TEAL },
        areaStyle: { color: "rgba(45, 212, 191, 0.12)" },
        data: toSeries(samples, gapThresholdSec, (s) => Number(s.src_mbps.toFixed(2))),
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
        showSymbol: false,
        itemStyle: { color: COLOR_AMBER },
        lineStyle: { width: 1.5, color: COLOR_AMBER },
        data: toSeries(samples, gapThresholdSec, (s, dt) => calcRetransMbps(s, dt)),
      });
    }
    if (showDropped) {
      rightSeries.push({
        name: "未恢复弃包 (包)",
        type: "bar",
        yAxisIndex: 2,
        barMaxWidth: 5,
        itemStyle: { color: "rgba(239, 68, 68, 0.85)" },
        data: toSeries(samples, gapThresholdSec, (s) => s.src_dropped + s.dst_dropped),
      });
    }

    const axes = calcRateAndFpsAxes(samples);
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
      {
        type: "value",
        show: false,
        min: 0,
        max: (v: { max: number }) => Math.max(v.max, 10),
        minInterval: 1,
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
    layout,
    showRtt,
    showDstRtt,
    showLatency,
    showRecvBuf,
    showRate,
    showFps,
    showRetrans,
    showDropped,
  ]);

  if (!activeLeg) return null;

  const s = activeLeg.sample;
  const srcSt = srcStatusText(activeLeg);
  const dstSt = dstStatusText(activeLeg);
  const winLabel = WINDOWS.find((w) => w.sec === windowSec)?.label ?? "5分钟";
  const histSamples = activeLegHistory?.samples ?? [];
  const hasHist = histSamples.length > 0;

  const winSrcPackets = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.src_packets ?? 0), 0)
    : s.src_packets ?? 0;
  const winSrcProtocolPackets = hasHist
    ? histSamples.reduce((acc, x) => acc + protocolPackets(x, "src"), 0)
    : protocolPackets(s, "src");
  const winSrcBytes = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.src_bytes ?? 0), 0)
    : s.src_bytes ?? 0;
  const winSrcLost = hasHist ? histSamples.reduce((acc, x) => acc + x.src_lost, 0) : s.src_lost;
  const winSrcRetrans = hasHist ? histSamples.reduce((acc, x) => acc + x.src_retrans, 0) : s.src_retrans;
  const winSrcDropped = hasHist ? histSamples.reduce((acc, x) => acc + x.src_dropped, 0) : s.src_dropped;
  const winSrcBelated = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.src_belated ?? 0), 0)
    : s.src_belated ?? 0;
  const winSrcReconnects = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.src_reconnects ?? 0), 0)
    : s.src_reconnects ?? 0;

  const winDstPackets = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.dst_packets ?? 0), 0)
    : s.dst_packets ?? 0;
  const winDstProtocolPackets = hasHist
    ? histSamples.reduce((acc, x) => acc + protocolPackets(x, "dst"), 0)
    : protocolPackets(s, "dst");
  const winDstBytes = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.dst_bytes ?? 0), 0)
    : s.dst_bytes ?? 0;
  const winDstLost = hasHist ? histSamples.reduce((acc, x) => acc + x.dst_lost, 0) : s.dst_lost;
  const winDstRetrans = hasHist ? histSamples.reduce((acc, x) => acc + x.dst_retrans, 0) : s.dst_retrans;
  const winDstDropped = hasHist ? histSamples.reduce((acc, x) => acc + x.dst_dropped, 0) : s.dst_dropped;
  const winDstReconnects = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.dst_reconnects ?? 0), 0)
    : s.dst_reconnects ?? 0;

  const winAppRxOK = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.app_rx_ok_pkts ?? 0), 0)
    : s.app_rx_ok_pkts ?? 0;
  const winAppSent = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.app_sent_pkts ?? 0), 0)
    : s.app_sent_pkts ?? 0;
  const winAppSendErrs = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.app_send_errs ?? 0), 0)
    : s.app_send_errs ?? 0;
  const winAppQueueDrops = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.app_queue_drops ?? 0), 0)
    : s.app_queue_drops ?? 0;
  const winAppReconnectFlush = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.app_reconnect_flush_pkts ?? 0), 0)
    : s.app_reconnect_flush_pkts ?? 0;
  const winAppRxErrors = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.app_rx_errors ?? 0), 0)
    : s.app_rx_errors ?? 0;
  const winAppConnectErrors = hasHist
    ? histSamples.reduce((acc, x) => acc + (x.app_connect_errors ?? 0), 0)
    : s.app_connect_errors ?? 0;
  const winInTSPackets = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "ingest_ts")?.ts_packets ?? 0), 0)
    : s.ingest_ts?.ts_packets ?? 0;
  const winInTSCC = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "ingest_ts")?.cc_errors ?? 0), 0)
    : s.ingest_ts?.cc_errors ?? 0;
  const winInTSSync = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "ingest_ts")?.sync_errors ?? 0), 0)
    : s.ingest_ts?.sync_errors ?? 0;
  const winInTSTEI = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "ingest_ts")?.tei_errors ?? 0), 0)
    : s.ingest_ts?.tei_errors ?? 0;
  const winInTSDup = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "ingest_ts")?.duplicate_packets ?? 0), 0)
    : s.ingest_ts?.duplicate_packets ?? 0;
  const winInTSDiscont = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "ingest_ts")?.discontinuity_events ?? 0), 0)
    : s.ingest_ts?.discontinuity_events ?? 0;
  const winOutTSPackets = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "egress_ts")?.ts_packets ?? 0), 0)
    : s.egress_ts?.ts_packets ?? 0;
  const winOutTSCC = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "egress_ts")?.cc_errors ?? 0), 0)
    : s.egress_ts?.cc_errors ?? 0;
  const winOutTSSync = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "egress_ts")?.sync_errors ?? 0), 0)
    : s.egress_ts?.sync_errors ?? 0;
  const winOutTSTEI = hasHist
    ? histSamples.reduce((acc, x) => acc + (intervalTS(x, "egress_ts")?.tei_errors ?? 0), 0)
    : s.egress_ts?.tei_errors ?? 0;

  const hasAppIssues =
    winAppSendErrs > 0 || winAppQueueDrops > 0 || winAppConnectErrors > 0 || winAppRxErrors > 0;
  const hasSrcBuf = (s.src_buf_req_bytes ?? 0) > 0;
  const hasDstBuf = (s.dst_buf_req_bytes ?? 0) > 0;
  const srcBufCapped = hasSrcBuf && (s.src_buf_eff_bytes ?? 0) < (s.src_buf_req_bytes ?? 0);
  const dstBufCapped = hasDstBuf && (s.dst_buf_eff_bytes ?? 0) < (s.dst_buf_req_bytes ?? 0);
  const ingestBonding = s.ingest_bonding?.enabled ? s.ingest_bonding : undefined;
  const egressBonding = s.egress_bonding?.enabled ? s.egress_bonding : undefined;
  const bondingMembers = ingestBonding?.members ?? s.bonding_members ?? [];
  const winPeakQueue = hasHist
    ? histSamples.reduce((m, x) => Math.max(m, x.queue_peak ?? 0), s.queue_peak ?? 0)
    : s.queue_peak ?? 0;

  const srcRttRange = calcMinMaxPositive(histSamples, (x) => x.src_rtt_ms);
  const dstRttRange = calcMinMaxPositive(histSamples, (x) => x.dst_rtt_ms);

  const srcFlowing = activeLeg.node_online && s.src_mbps >= 0.1;
  const dstFlowing = activeLeg.node_online && s.dst_mbps >= 0.1;

  const hasTSBPD = s.src_tsbpd_ms > 0;
  const marginPct = hasTSBPD ? Math.round(((s.src_rtt_ms * 4) / s.src_tsbpd_ms) * 100) : 0;
  const marginCls =
    marginPct > 100 ? "text-[#F87171]" : marginPct >= 75 ? "text-[#FBBF24]" : "text-[#4ADE80]";

  const maxRestarts = activeLegHistory
    ? activeLegHistory.samples.reduce((m, x) => Math.max(m, x.restart_count), s.restart_count)
    : s.restart_count;
  const udpDrops = activeLegHistory
    ? activeLegHistory.host.reduce((acc, h) => acc + h.udp_rcvbuf_errors, 0)
    : activeLeg.host.udp_rcvbuf_errors;

  const hostAddr = resolveNodeHost(nodes, activeLeg.node_id);
  const pushUrl = `srt://${hostAddr}:${activeLeg.in_port}`;
  const pullUrl = `srt://${hostAddr}:${activeLeg.out_port}`;

  async function copyUrl(key: string, label: string, text: string) {
    const ok = await copyToClipboard(text);
    if (ok) {
      setCopiedKey(key);
      toast.success(`已复制${label}`);
      window.setTimeout(() => setCopiedKey((cur) => (cur === key ? "" : cur)), 1500);
    } else {
      toast.error("复制失败，请手动复制");
    }
  }

  const showFaultNote =
    s.fault_code !== "HEALTHY" && s.fault_code !== "IDLE_EXPECTED_OFF" && Boolean(s.fault_summary);
  const isCritNote =
    s.fault_code === "UPSTREAM_OFFLINE" ||
    s.fault_code === "CLOUD_PROCESS_DOWN" ||
    s.fault_code === "NODE_UNREACHABLE";

  const formatLatVal = (v?: number | null) =>
    typeof v === "number" && Number.isFinite(v) ? `${v.toFixed(2)}` : "N/A";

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
  // INSPECTOR LAYOUT (Option A Multiviewer Right Docked Panel)
  // ==============================================================
  if (layout === "inspector") {
    return (
      <div className="space-y-3.5">
        {/* Time window segmented selector */}
        <div className="inline-flex w-full items-center rounded-md border border-[#232730] bg-[#0B0D10] p-0.5">
          {WINDOWS.map((w) => (
            <button
              key={w.short}
              type="button"
              onClick={() => setWindowSec(w.sec)}
              className={cn(
                "flex-1 rounded-[4px] py-1 text-[11.5px] font-medium transition-colors cursor-pointer",
                windowSec === w.sec
                  ? "bg-[#222630] text-[#F1F3F6]"
                  : "text-[#7C8596] hover:text-[#D1D7E2]"
              )}
            >
              {w.short}
            </button>
          ))}
        </div>

        {/* Stacked Dual Charts */}
        <div className="space-y-3">
          <div className="rounded-md border border-[#1E222B] bg-[#0D0F12] p-2.5">
            <div className="flex flex-wrap items-center justify-between gap-1 mb-1">
              <span className="text-[11.5px] font-medium text-[#C8CFD9]">时延与缓冲 · ms</span>
              <div className="flex flex-wrap items-center gap-1">
                {legendBtn(showRtt, COLOR_WHITE, "RTT", () => setShowRtt((v) => !v))}
                {legendBtn(showRecvBuf, COLOR_TEAL, "缓冲", () => setShowRecvBuf((v) => !v))}
                {legendBtn(showLatency, COLOR_AMBER, "上限", () => setShowLatency((v) => !v))}
              </div>
            </div>
            <div ref={leftChartRef} className="w-full h-[142px]" />
          </div>

          <div className="rounded-md border border-[#1E222B] bg-[#0D0F12] p-2.5">
            <div className="flex flex-wrap items-center justify-between gap-1 mb-1">
              <span className="text-[11.5px] font-medium text-[#C8CFD9]">码率、帧率与丢包</span>
              <div className="flex flex-wrap items-center gap-1">
                {legendBtn(showRate, COLOR_TEAL, "码率", () => setShowRate((v) => !v))}
                {legendBtn(showFps, COLOR_WHITE, "帧率", () => setShowFps((v) => !v))}
                {legendBtn(showRetrans, COLOR_AMBER, "重传", () => setShowRetrans((v) => !v))}
                {legendBtn(showDropped, COLOR_CRIMSON, "弃包", () => setShowDropped((v) => !v))}
              </div>
            </div>
            <div ref={rightChartRef} className="w-full h-[142px]" />
          </div>
        </div>

        {/* Concise Ingest & Egress Summary + Copyable URLs */}
        <div className="space-y-3 border-t border-[#1E222B] pt-3">
          {(ingestBonding || egressBonding || s.bonding_mode || s.buf_capped || s.stats_stale) && (
            <div className="flex flex-wrap items-center gap-1.5 text-[10.5px]">
              {s.stats_stale && (
                <span className="tabular rounded border border-[#5B4016] bg-[#251C0D] px-1.5 py-0.5 text-[#FBBF24]">
                  遥测过期 {((s.stats_age_ms ?? 0) / 1000).toFixed(1)}s
                </span>
              )}
              {ingestBonding && (
                <span className="rounded border border-[#1E4645] bg-[#102627] px-1.5 py-0.5 text-[#2DD4BF]">
                  入站 Bonding · {bondingModeLabel(ingestBonding.mode)}
                  {(ingestBonding.members?.length ?? 0) > 0 ? ` (${ingestBonding.members?.length})` : ""}
                </span>
              )}
              {egressBonding && (
                <span className="rounded border border-[#1E3A5F] bg-[#0F1E33] px-1.5 py-0.5 text-[#38BDF8]">
                  出站 Bonding · {bondingModeLabel(egressBonding.mode)}
                  {(egressBonding.members?.length ?? 0) > 0 ? ` (${egressBonding.members?.length})` : ""}
                </span>
              )}
              {!ingestBonding && !egressBonding && s.bonding_mode && (
                <span className="rounded border border-[#1E4645] bg-[#102627] px-1.5 py-0.5 text-[#2DD4BF]">
                  Bonding · {bondingModeLabel(s.bonding_mode)}
                  {bondingMembers.length > 0 ? ` (${bondingMembers.length} 成员)` : ""}
                </span>
              )}
              {s.buf_capped && (
                <span className="rounded border border-[#5B4016] bg-[#251C0D] px-1.5 py-0.5 text-[#FBBF24]">
                  Socket 缓冲受限
                </span>
              )}
            </div>
          )}

          {/* Ingest block */}
          <div className="space-y-1.5">
            <div className="flex items-center justify-between text-[11.5px]">
              <span className="font-medium text-[#E6E9EF]">推流端（入站）</span>
              <span className={cn("font-medium", srcSt.cls)}>{srcSt.label}</span>
            </div>
            <div className="grid grid-cols-3 gap-2 rounded-md border border-[#1E222B] bg-[#0D0F12] px-2.5 py-2 text-[11px]">
              <div>
                <div className="text-[#6F7889]">码率</div>
                <div className="tabular text-[12px] font-medium text-[#F1F3F6]">{s.src_mbps.toFixed(2)} M</div>
              </div>
              <div>
                <div className="text-[#6F7889]">RTT</div>
                <div className="tabular text-[12px] font-medium text-[#F1F3F6]">
                  {s.src_rtt_ms > 0 ? `${s.src_rtt_ms.toFixed(0)} ms` : "-"}
                </div>
              </div>
              <div>
                <div className="text-[#6F7889]">丢包 / 弃包</div>
                <div className="tabular text-[12px] font-medium text-[#F1F3F6]">
                  {winSrcLost} /{" "}
                  <span className={winSrcDropped > 0 ? "text-[#F87171]" : "text-[#4ADE80]"}>
                    {winSrcDropped}
                  </span>
                </div>
              </div>
            </div>
            <div className="flex items-center justify-between gap-2 rounded-md border border-[#1E222B] bg-[#0D0F12] px-2.5 py-1.5">
              <span className="text-[11px] text-[#757E8F] shrink-0">推流</span>
              <code className="tabular text-[11.5px] text-[#D7DCE4] truncate flex-1">{pushUrl}</code>
              <button
                type="button"
                onClick={() => void copyUrl("push", "推流地址", pushUrl)}
                className="inline-flex items-center gap-1 rounded border border-[#2A2F3A] bg-[#171A21] px-2 py-0.5 text-[10.5px] text-[#C8CFD9] hover:text-white hover:border-[#3A4150] cursor-pointer shrink-0"
              >
                {copiedKey === "push" ? <Check className="h-3 w-3 text-[#4ADE80]" /> : <Copy className="h-3 w-3" />}
                {copiedKey === "push" ? "已复制" : "复制"}
              </button>
            </div>
          </div>

          {/* Egress block */}
          <div className="space-y-1.5">
            <div className="flex items-center justify-between text-[11.5px]">
              <span className="font-medium text-[#E6E9EF]">拉流端（出站）</span>
              <span className={cn("font-medium", dstSt.cls)}>{dstSt.label}</span>
            </div>
            <div className="grid grid-cols-3 gap-2 rounded-md border border-[#1E222B] bg-[#0D0F12] px-2.5 py-2 text-[11px]">
              <div>
                <div className="text-[#6F7889]">码率</div>
                <div className="tabular text-[12px] font-medium text-[#F1F3F6]">{s.dst_mbps.toFixed(2)} M</div>
              </div>
              <div>
                <div className="text-[#6F7889]">RTT</div>
                <div className="tabular text-[12px] font-medium text-[#F1F3F6]">
                  {s.dst_rtt_ms > 0 ? `${s.dst_rtt_ms.toFixed(0)} ms` : "-"}
                </div>
              </div>
              <div>
                <div className="text-[#6F7889]">丢包 / 弃包</div>
                <div className="tabular text-[12px] font-medium text-[#F1F3F6]">
                  {winDstLost} /{" "}
                  <span className={winDstDropped > 0 ? "text-[#F87171]" : "text-[#4ADE80]"}>
                    {winDstDropped}
                  </span>
                </div>
              </div>
            </div>
            {hasAppIssues && (
              <div className="tabular rounded-md border border-[#542228] bg-[#251316] px-2.5 py-1.5 text-[11px] text-[#FCA5A5]">
                应用层发送错 {winAppSendErrs} · 队列溢出 {winAppQueueDrops} · 连接错 {winAppConnectErrors}（深度{" "}
                {s.queue_depth ?? 0}/{s.queue_cap ?? 512}）
              </div>
            )}
            <div className="flex items-center justify-between gap-2 rounded-md border border-[#1E222B] bg-[#0D0F12] px-2.5 py-1.5">
              <span className="text-[11px] text-[#757E8F] shrink-0">拉流</span>
              <code className="tabular text-[11.5px] text-[#D7DCE4] truncate flex-1">{pullUrl}</code>
              <button
                type="button"
                onClick={() => void copyUrl("pull", "拉流地址", pullUrl)}
                className="inline-flex items-center gap-1 rounded border border-[#2A2F3A] bg-[#171A21] px-2 py-0.5 text-[10.5px] text-[#C8CFD9] hover:text-white hover:border-[#3A4150] cursor-pointer shrink-0"
              >
                {copiedKey === "pull" ? <Check className="h-3 w-3 text-[#4ADE80]" /> : <Copy className="h-3 w-3" />}
                {copiedKey === "pull" ? "已复制" : "复制"}
              </button>
            </div>
          </div>
        </div>

        {showFaultNote && (
          <div
            className={cn(
              "rounded-md border px-3 py-2 text-[11.5px] leading-relaxed",
              isCritNote
                ? "border-[#542228] bg-[#251316] text-[#FCA5A5]"
                : "border-[#463315] bg-[#211A0E] text-[#FCD34D]"
            )}
          >
            {s.fault_summary}
          </div>
        )}
      </div>
    );
  }

  // ==============================================================
  // WIDE WORKSPACE LAYOUT (Option B Master-Detail Focus View)
  // ==============================================================
  const showIngestPathRate =
    (s.ingest_path_mbps ?? 0) > 0 && s.src_mbps > 0 && (s.ingest_path_mbps ?? 0) > s.src_mbps * 1.15;
  const showEgressPathRate =
    (s.egress_path_mbps ?? 0) > 0 && s.dst_mbps > 0 && (s.egress_path_mbps ?? 0) > s.dst_mbps * 1.15;
  const consKnown = s.app_conservation_known ?? (!!s.instance_id && s.stats_status === "ok");
  const consOK = s.app_conservation_ok === true && (s.app_pkt_imbalance ?? 0) === 0 && (s.app_byte_imbalance ?? 0) === 0;
  const lat = s.engine_latency;

  return (
    <div className="space-y-4">
      {/* Charts Panel with Underline Time Window Tabs */}
      <div className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#1E222B] px-4 pt-2.5">
          <div className="flex items-center gap-5" role="group" aria-label="时间窗口">
            {WINDOWS.map((w) => (
              <button
                key={w.label}
                type="button"
                onClick={() => setWindowSec(w.sec)}
                className={cn(
                  "relative pb-2.5 text-[12px] font-medium transition-colors cursor-pointer",
                  windowSec === w.sec
                    ? "text-[#F1F3F6] after:absolute after:inset-x-0 after:bottom-[-1px] after:h-[2px] after:bg-[#F1F3F6]"
                    : "text-[#7C8596] hover:text-[#D1D7E2]"
                )}
              >
                {w.label}
              </button>
            ))}
          </div>

          <span className="tabular pb-2 text-[11px] text-[#6B7485]">
            {activeLeg.src_device || "发端"} → {activeLeg.node_id} (:{activeLeg.in_port} / :
            {activeLeg.out_port}) → {activeLeg.dst_device || "收端"}
          </span>
        </div>

        <div className="grid grid-cols-1 xl:grid-cols-2 divide-y xl:divide-y-0 xl:divide-x divide-[#1E222B]">
          {/* Left Chart */}
          <div className="p-4">
            <div className="flex flex-wrap items-center justify-between gap-2 mb-2">
              <span className="text-[12px] font-medium text-[#D7DCE4]">传输时延与缓冲 · ms</span>
              <div className="flex flex-wrap items-center gap-1">
                {legendBtn(showRtt, COLOR_WHITE, "入站 RTT", () => setShowRtt((v) => !v))}
                {legendBtn(showDstRtt, COLOR_CYAN, "出站 RTT", () => setShowDstRtt((v) => !v))}
                {legendBtn(showRecvBuf, COLOR_TEAL, "接收缓冲", () => setShowRecvBuf((v) => !v))}
                {legendBtn(showLatency, COLOR_AMBER, "设定缓冲", () => setShowLatency((v) => !v))}
              </div>
            </div>
            <div className="relative w-full h-[210px]">
              <div ref={leftChartRef} className="w-full h-full" />
              {!timeline && (
                <div className="pointer-events-none absolute inset-0 flex items-center justify-center text-[11.5px] text-[#6B7485]">
                  正在加载曲线数据...
                </div>
              )}
            </div>
          </div>

          {/* Right Chart */}
          <div className="p-4">
            <div className="flex flex-wrap items-center justify-between gap-2 mb-2">
              <span className="text-[12px] font-medium text-[#D7DCE4]">码率、帧率与丢包</span>
              <div className="flex flex-wrap items-center gap-1">
                {legendBtn(showRate, COLOR_TEAL, "实时码率", () => setShowRate((v) => !v))}
                {legendBtn(showFps, COLOR_WHITE, "实时帧率", () => setShowFps((v) => !v))}
                {legendBtn(showRetrans, COLOR_AMBER, "重传带宽", () => setShowRetrans((v) => !v))}
                {legendBtn(showDropped, COLOR_CRIMSON, "未恢复弃包", () => setShowDropped((v) => !v))}
              </div>
            </div>
            <div className="relative w-full h-[210px]">
              <div ref={rightChartRef} className="w-full h-full" />
              {!timeline && (
                <div className="pointer-events-none absolute inset-0 flex items-center justify-center text-[11.5px] text-[#6B7485]">
                  正在加载曲线数据...
                </div>
              )}
            </div>
          </div>
        </div>
      </div>

      {/* Full Dual-Column Source & Destination Telemetry Tables (Borderless Hairline Style) */}
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
        {/* Source / Ingest */}
        <div className="rounded-lg border border-[#232730] bg-[#111316] p-4">
          <div className="mb-2.5 flex items-center justify-between">
            <h3 className="text-[12.5px] font-medium text-[#E6E9EF]">
              推流端统计（入站 · {winLabel}）
            </h3>
            <span className={cn("text-[12px] font-medium", srcSt.cls)}>{srcSt.label}</span>
          </div>
          <div className="divide-y divide-[#1C2028] text-[12px]">
            <StatRow label="发端来源 IP">
              <span className="tabular text-[#E6E9EF]">
                {s.src_peer_ip || "-"}
                {s.path_medium && s.path_medium !== "-" && (
                  <span className="ml-1.5 text-[11px] text-[#757E8F]">({s.path_medium})</span>
                )}
              </span>
            </StatRow>
            <StatRow label="入站码率（逻辑去重）">
              <span className="tabular text-[#F1F3F6] font-medium">
                {s.src_mbps.toFixed(2)} Mb/s
                {showIngestPathRate && (
                  <span className="ml-1.5 text-[11px] font-normal text-[#757E8F]">
                    · 物理路径合计 {(s.ingest_path_mbps ?? 0).toFixed(2)} Mb/s
                  </span>
                )}
              </span>
            </StatRow>
            <StatRow label="入站时延 RTT">
              <span className="tabular text-[#E6E9EF]">
                {s.src_rtt_ms > 0 ? `${s.src_rtt_ms.toFixed(0)} ms` : "-"}
                {srcRttRange && (
                  <span className="ml-1.5 text-[11px] text-[#757E8F]">
                    ({srcRttRange[0].toFixed(0)}–{srcRttRange[1].toFixed(0)})
                  </span>
                )}
              </span>
            </StatRow>
            <StatRow label="设定缓冲 / 当前缓冲">
              <span className="tabular text-[#E6E9EF]">
                {hasTSBPD ? (
                  <>
                    {s.src_tsbpd_ms.toFixed(0)} / {(s.src_buf_ms ?? 0).toFixed(0)} ms
                    <span className={cn("ml-1.5 text-[11px]", marginCls)}>
                      (4×RTT 占 {marginPct}%)
                    </span>
                  </>
                ) : (
                  "-"
                )}
              </span>
            </StatRow>
            <StatRow label="累计收包 / 流量">
              <span className="tabular text-[#E6E9EF]">
                {winSrcPackets > 0 ? `${winSrcPackets.toLocaleString()} 包` : "-"}
                {winSrcBytes > 0 && <span className="ml-1.5 text-[#757E8F]">· {formatBytes(winSrcBytes)}</span>}
              </span>
            </StatRow>
            <StatRow label="网络丢包 / 重传救回">
              <span className="tabular text-[#E6E9EF]">
                {winSrcLost.toLocaleString()} ({formatPct(winSrcLost, winSrcProtocolPackets + winSrcLost)}) /{" "}
                {winSrcRetrans.toLocaleString()} ({formatPct(winSrcRetrans, winSrcProtocolPackets + winSrcLost)})
              </span>
            </StatRow>
            <StatRow label={ingestBonding ? "组未恢复弃包 / 迟到包" : "未恢复弃包 / 迟到包"}>
              <span
                className={cn(
                  "tabular font-medium",
                  winSrcDropped > 0 ? "text-[#F87171]" : srcFlowing ? "text-[#4ADE80]" : "text-[#98A1B0]"
                )}
              >
                {winSrcDropped.toLocaleString()}
                <span className="ml-1.5 font-normal text-[#757E8F]">
                  / 迟到 {winSrcBelated.toLocaleString()}
                </span>
              </span>
            </StatRow>
            <StatRow label="推流重连次数">
              <span className={cn("tabular", winSrcReconnects > 0 ? "text-[#FBBF24]" : "text-[#E6E9EF]")}>
                {winSrcReconnects} 次
              </span>
            </StatRow>
            {hasSrcBuf && (
              <StatRow label="Socket 接收缓冲">
                <span className={cn("tabular", srcBufCapped ? "text-[#FBBF24]" : "text-[#4ADE80]")}>
                  {formatBufBytes(s.src_buf_eff_bytes)} / {formatBufBytes(s.src_buf_req_bytes)}
                  {srcBufCapped ? "（内核受限）" : " ✓"}
                </span>
              </StatRow>
            )}
            {(ingestBonding || s.bonding_mode || bondingMembers.length > 0) && (
              <StatRow label="SRT Bonding（入站）">
                <span className="tabular text-[#2DD4BF]">
                  {bondingModeLabel(ingestBonding?.mode ?? s.bonding_mode) || "已启用"}
                  {bondingMembers.length > 0 && (
                    <span className="ml-1.5 text-[#98A1B0]">
                      · {bondingMembers.filter((m) => m.status.toLowerCase() === "running").length}/
                      {bondingMembers.length} 成员在线
                    </span>
                  )}
                  {ingestBonding && ingestBonding.path_total_dropped > 0 && (
                    <span className="ml-1.5 text-[#FBBF24]">
                      · 路径弃 {ingestBonding.path_total_dropped}
                    </span>
                  )}
                </span>
              </StatRow>
            )}
            {(s.ingest_ts || winInTSPackets > 0) && (
              <StatRow label="MPEG-TS 连续性（入站）">
                <span className="tabular text-[#E6E9EF]" title="CC 错误仅表示检测到 TS 连续性异常，不等于精确丢包或丢帧数">
                  <span className={winInTSCC > 0 || winInTSSync > 0 || winInTSTEI > 0 ? "text-[#FBBF24] font-medium" : "text-[#4ADE80]"}>
                    CC错 {winInTSCC}
                  </span>
                  <span className="text-[#757E8F]">
                    {" "}
                    · Sync {winInTSSync} · TEI {winInTSTEI} · 重复 {winInTSDup} · 不连续 {winInTSDiscont} ·{" "}
                    {s.ingest_ts?.has_ts_lock ? `${s.ingest_ts.active_pids} PID 已锁` : "未锁 TS"}
                  </span>
                </span>
              </StatRow>
            )}
            <StatRow label="遥测新鲜度 / 实例">
              <span className={cn("tabular", s.stats_stale ? "text-[#FBBF24]" : "text-[#98A1B0]")}>
                {s.stats_stale
                  ? `已过期 (${((s.stats_age_ms ?? 0) / 1000).toFixed(1)}s)`
                  : s.stats_status === "unavailable"
                  ? "不可用"
                  : `正常 (${s.stats_age_ms ?? 0} ms)`}
                {s.instance_id && <span className="ml-1.5 text-[#6F7889]">· #{s.instance_id.slice(0, 8)}</span>}
              </span>
            </StatRow>
          </div>
        </div>

        {/* Destination / Egress & Server */}
        <div className="rounded-lg border border-[#232730] bg-[#111316] p-4">
          <div className="mb-2.5 flex items-center justify-between">
            <h3 className="text-[12.5px] font-medium text-[#E6E9EF]">
              拉流端与服务器（出站 · {winLabel}）
            </h3>
            <span className={cn("text-[12px] font-medium", dstSt.cls)}>{dstSt.label}</span>
          </div>
          <div className="divide-y divide-[#1C2028] text-[12px]">
            <StatRow label="收端连接 IP">
              <span className="tabular text-[#E6E9EF]">{s.dst_peer_ip || "-"}</span>
            </StatRow>
            <StatRow label="出站码率（逻辑）">
              <span className="tabular text-[#F1F3F6] font-medium">
                {s.dst_mbps.toFixed(2)} Mb/s
                {showEgressPathRate && (
                  <span className="ml-1.5 text-[11px] font-normal text-[#757E8F]">
                    · 物理路径合计 {(s.egress_path_mbps ?? 0).toFixed(2)} Mb/s
                  </span>
                )}
              </span>
            </StatRow>
            <StatRow label="出站时延 RTT">
              <span className="tabular text-[#E6E9EF]">
                {s.dst_rtt_ms > 0 ? `${s.dst_rtt_ms.toFixed(0)} ms` : "-"}
                {dstRttRange && (
                  <span className="ml-1.5 text-[11px] text-[#757E8F]">
                    ({dstRttRange[0].toFixed(0)}–{dstRttRange[1].toFixed(0)})
                  </span>
                )}
              </span>
            </StatRow>
            <StatRow label="发送缓冲深度">
              <span className="tabular text-[#E6E9EF]">
                {s.dst_connected ? `${(s.dst_buf_ms ?? 0).toFixed(0)} ms` : "-"}
              </span>
            </StatRow>
            <StatRow label="累计发包 / 流量">
              <span className="tabular text-[#E6E9EF]">
                {winDstPackets > 0 ? `${winDstPackets.toLocaleString()} 包` : "-"}
                {winDstBytes > 0 && <span className="ml-1.5 text-[#757E8F]">· {formatBytes(winDstBytes)}</span>}
              </span>
            </StatRow>
            <StatRow label="应用层收发守恒闭环">
              <span
                className={cn("tabular", (consKnown && !consOK) || hasAppIssues ? "text-[#F87171] font-medium" : "text-[#E6E9EF]")}
                title="RX = TX_OK + TX_FAILED + QUEUE_DROP + RECONNECT_FLUSH + QUEUE_PENDING + INFLIGHT（tx_ok 仅表示本机 libsrt 已接受发送）"
              >
                收 {winAppRxOK.toLocaleString()} · 发 {winAppSent.toLocaleString()} · 失败 {winAppSendErrs} · 溢出{" "}
                {winAppQueueDrops}
                <span className="ml-1.5 font-normal text-[#757E8F]">
                  · 队列 {s.queue_depth ?? 0}/{s.queue_cap ?? 512} (峰 {winPeakQueue})
                </span>
                <span className={cn("ml-1.5 text-[11px]", !consKnown ? "text-[#8B94A5]" : consOK ? "text-[#4ADE80]" : "text-[#F87171]")}>
                  {!consKnown ? "守恒 N/A" : consOK ? "守恒 ✓" : `失衡 ${s.app_pkt_imbalance ?? 0}`}
                </span>
              </span>
            </StatRow>
            <StatRow label="重连清空 / 连接与接收错">
              <span className="tabular text-[#98A1B0]">
                追直播清空 {winAppReconnectFlush.toLocaleString()} 包
                <span className={cn("ml-1.5", winAppConnectErrors > 0 || winAppRxErrors > 0 ? "text-[#F87171]" : "text-[#757E8F]")}>
                  · 连接错 {winAppConnectErrors} · 接收错 {winAppRxErrors}
                </span>
              </span>
            </StatRow>
            {(s.last_send_error || s.last_connect_error) && (
              <StatRow label="最近应用层错误">
                <span
                  className="tabular text-[#FCA5A5]"
                  title={s.last_send_error || s.last_connect_error}
                >
                  {s.last_send_error || s.last_connect_error}
                </span>
              </StatRow>
            )}
            <StatRow label="发端报告丢包 / 重传救回">
              <span className="tabular text-[#E6E9EF]">
                {winDstLost.toLocaleString()} ({formatPct(winDstLost, winDstProtocolPackets)}) /{" "}
                {winDstRetrans.toLocaleString()}
              </span>
            </StatRow>
            <StatRow label="发端未恢复弃包">
              <span
                className={cn(
                  "tabular font-medium",
                  winDstDropped > 0 ? "text-[#F87171]" : dstFlowing ? "text-[#4ADE80]" : "text-[#98A1B0]"
                )}
              >
                {winDstDropped.toLocaleString()}
              </span>
            </StatRow>
            <StatRow label="远端解码器接收统计">
              <span className="tabular text-[#757E8F]">
                不支持（发端仅可见本地提交与 NAK 反馈）
              </span>
            </StatRow>
            {egressBonding && (
              <StatRow label="SRT Bonding（出站）">
                <span className="tabular text-[#38BDF8]">
                  {bondingModeLabel(egressBonding.mode) || "已启用"}
                  {(egressBonding.members?.length ?? 0) > 0 && (
                    <span className="ml-1.5 text-[#98A1B0]">
                      · {egressBonding.members!.filter((m) => m.status.toLowerCase() === "running").length}/
                      {egressBonding.members!.length} 成员在线
                    </span>
                  )}
                </span>
              </StatRow>
            )}
            {(s.egress_ts || winOutTSPackets > 0) && (
              <StatRow label="MPEG-TS 连续性（出站提交）">
                <span className="tabular text-[#E6E9EF]" title="仅统计本地提交至 libsrt 的 MPEG-TS 载荷，不代表远端解码器已解码">
                  <span className={winOutTSCC > 0 || winOutTSSync > 0 || winOutTSTEI > 0 ? "text-[#FBBF24] font-medium" : "text-[#4ADE80]"}>
                    CC错 {winOutTSCC}
                  </span>
                  <span className="text-[#757E8F]">
                    {" "}
                    · Sync {winOutTSSync} · TEI {winOutTSTEI} ·{" "}
                    {s.egress_ts?.has_ts_lock ? `${s.egress_ts.active_pids} PID 已锁` : "未锁 TS"}
                  </span>
                </span>
              </StatRow>
            )}
            <StatRow label="拉流重连次数">
              <span className={cn("tabular", winDstReconnects > 0 ? "text-[#FBBF24]" : "text-[#E6E9EF]")}>
                {winDstReconnects} 次
              </span>
            </StatRow>
            {hasDstBuf && (
              <StatRow label="Socket 发送缓冲">
                <span className={cn("tabular", dstBufCapped ? "text-[#FBBF24]" : "text-[#4ADE80]")}>
                  {formatBufBytes(s.dst_buf_eff_bytes)} / {formatBufBytes(s.dst_buf_req_bytes)}
                  {dstBufCapped ? "（内核受限）" : " ✓"}
                </span>
              </StatRow>
            )}
            <StatRow label="中转服务器">
              <span
                className={cn(
                  "tabular",
                  maxRestarts === 0 && udpDrops === 0 ? "text-[#4ADE80]" : "text-[#F87171]"
                )}
              >
                {activeLeg.node_id} · 运行 {formatUptime(s.uptime_sec)} · 重启 {maxRestarts} · 系统 UDP 溢出 {udpDrops}
              </span>
            </StatRow>
          </div>
        </div>
      </div>

      {/* V4.0.1 Engine-Internal Processing Latency Distribution (Strictly non-E2E) */}
      {lat && (
        <div className="rounded-lg border border-[#232730] bg-[#111316] px-4 py-3">
          <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-[12px] font-medium text-[#E6E9EF]">
              引擎内部处理耗时分布（ms）
            </h3>
            <span className="text-[11px] text-[#6F7889]">
              仅统计本机引擎内部排队与发送调用，非端到端网络/画面延迟 · 队列峰值 {lat.queue_peak}
            </span>
          </div>
          <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5 text-[11.5px]">
            {[
              { title: "队列等待 (Queue Wait)", m: lat.queue_wait },
              { title: "SRT 发送调用 (SRT Send)", m: lat.srt_send },
              { title: "入站到出站提交 (Ingest→Egress)", m: lat.ingest_to_egress },
            ].map(({ title, m }) => (
              <div key={title} className="rounded border border-[#1E222B] bg-[#0D1014] px-3 py-2">
                <div className="flex items-center justify-between text-[11px] text-[#8B94A5] mb-1">
                  <span>{title}</span>
                  <span className="tabular text-[10px] text-[#6F7889]" title={m.last_sample_age_ms != null ? `距最近样本 ${m.last_sample_age_ms} ms` : undefined}>
                    {m.window_samples > 0 ? `${m.window_samples.toLocaleString()} 样本` : "窗口无样本"}
                    {m.window_ms != null && ` · ${(m.window_ms / 1000).toFixed(1)}s`}
                  </span>
                </div>
                <div className="tabular grid grid-cols-5 gap-1 text-[11.5px]">
                  <div>
                    <div className="text-[10px] text-[#6F7889]">P50</div>
                    <div className="text-[#E6E9EF] font-medium">{formatLatVal(m.p50_ms)}</div>
                  </div>
                  <div>
                    <div className="text-[10px] text-[#6F7889]">P95</div>
                    <div className="text-[#E6E9EF] font-medium">{formatLatVal(m.p95_ms)}</div>
                  </div>
                  <div>
                    <div className="text-[10px] text-[#6F7889]">P99</div>
                    <div className="text-[#FBBF24] font-medium">{formatLatVal(m.p99_ms)}</div>
                  </div>
                  <div>
                    <div className="text-[10px] text-[#6F7889]">窗口峰值</div>
                    <div className="text-[#98A1B0]">{formatLatVal(m.interval_max_ms)}</div>
                  </div>
                  <div>
                    <div className="text-[10px] text-[#6F7889]">进程峰值</div>
                    <div className="text-[#98A1B0]">{formatLatVal(m.lifetime_max_ms ?? m.max_ms)}</div>
                  </div>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {showFaultNote && (
        <div
          className={cn(
            "rounded-md border px-3.5 py-2.5 text-[12px]",
            isCritNote
              ? "border-[#542228] bg-[#251316] text-[#FCA5A5]"
              : "border-[#463315] bg-[#211A0E] text-[#FCD34D]"
          )}
        >
          {s.fault_summary}
        </div>
      )}
    </div>
  );
}

function StatRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-4 py-2">
      <span className="text-[#8B94A5] shrink-0">{label}</span>
      <div className="text-right min-w-0 truncate">{children}</div>
    </div>
  );
}
