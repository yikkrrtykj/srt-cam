import { useEffect, useImperativeHandle, useRef, forwardRef } from "react";
import { DataZoomInsideComponent, DataZoomSliderComponent } from "echarts/components";
import { echarts, type ECharts, type EChartsOption, type SeriesOption } from "@/lib/echarts";
import type { ChannelSample, GroupTimelineResponse, LegLiveView, LegTimeline } from "@/types";
import { formatTime } from "@/api";
import { CLOCK_SKEW_LIMIT_MS, observedBitrate, observedRTT, sameRoute } from "@/lib/broadcastTelemetry";
import { srtDropCount, srtRetransCount, usableNative } from "@/lib/historicalTelemetry";
import {
  CHART_AXIS_COLOR,
  CHART_LABEL_COLOR,
  CHART_SPLIT_COLOR,
  computeGapThresholdSec,
  createDarkTooltipBase,
  createTimeAxis,
} from "@/lib/chartUtils";
import { carryZoomWindow, readZoomWindow, type TimelineSpan, type ZoomWindow } from "@/lib/chartRefresh";

echarts.use([DataZoomInsideComponent, DataZoomSliderComponent]);

export interface SyncedTimelineHandle {
  exportReportPNG: (headerLines: string[]) => void;
}

interface Props {
  data: GroupTimelineResponse;
  liveLegs?: LegLiveView[];
  showBackupOverlay: boolean;
  cleanView: boolean;
}

const SYNC_GROUP = "srt-cam-4layer-sync";
const LEGEND_COLOR = "#98A1B0";
const BASE_GRID = { left: 50, right: 92, top: 56, bottom: 24 };
const TOOLTIP_COMMON = createDarkTooltipBase(12);

type SeriesPoint = [number, number | null];

function escapeHtml(text: string): string {
  return text
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

function faultSeverityScore(code: string): number | null {
  switch (code) {
    case "HEALTHY":
    case "IDLE_EXPECTED_OFF":
    case "STREAM_STOPPED":
      return 0;
    case "NO_NATIVE_STATS":
    case "STATS_STALE":
    case "NODE_UNREACHABLE":
      return null;
    case "CLOUD_PROCESS_RESTARTED":
    case "TUNNEL_LO_WARNING":
    case "UPSTREAM_DEGRADED":
    case "DOWNSTREAM_DEGRADED":
    case "DOWNSTREAM_OFFLINE":
    case "PATH_MEMBER_DEGRADED":
    case "APP_EGRESS_ERROR":
    case "TS_CONTINUITY_ERROR":
      return 1;
    default:
      return 2;
  }
}

function legLabel(lt: LegTimeline): string {
  const role = lt.leg.role === "primary" ? "主" : lt.leg.role === "backup" ? "备" : "单";
  const carrier = lt.leg.carrier ? `·${lt.leg.carrier}` : "";
  return `${role}(${lt.leg.node_id}${carrier})`;
}

function fpsSeriesPoint(s: ChannelSample): number | null {
  if (!usableNative(s)) return null;
  const fps = s.video_fps ?? 0;
  if (fps > 0) return Number(fps.toFixed(2));
  if (s.src_connected && s.src_mbps >= 0.1) return null;
  return 0;
}

interface PrimarySeriesBundle {
  srcMbps: SeriesPoint[];
  srcRtt: SeriesPoint[];
  srcRetrans: SeriesPoint[];
  srcDrop: SeriesPoint[];
  fps: SeriesPoint[];
  dstMbps: SeriesPoint[];
  dstRtt: SeriesPoint[];
  dstRetrans: SeriesPoint[];
  dstDrop: SeriesPoint[];
  severity: SeriesPoint[];
  minFps: number;
  maxFps: number;
  hasZeroFps: boolean;
}

interface BackupSeriesBundle {
  srcMbps: SeriesPoint[];
  fps: SeriesPoint[];
  dstMbps: SeriesPoint[];
  severity: SeriesPoint[];
  minFps: number;
  maxFps: number;
  hasZeroFps: boolean;
}

function extractPrimarySeries(samples: ChannelSample[], gapThresholdSec: number): PrimarySeriesBundle {
  const srcMbps: SeriesPoint[] = [];
  const srcRtt: SeriesPoint[] = [];
  const srcRetrans: SeriesPoint[] = [];
  const srcDrop: SeriesPoint[] = [];
  const fps: SeriesPoint[] = [];
  const dstMbps: SeriesPoint[] = [];
  const dstRtt: SeriesPoint[] = [];
  const dstRetrans: SeriesPoint[] = [];
  const dstDrop: SeriesPoint[] = [];
  const severity: SeriesPoint[] = [];
  let minFps = Infinity;
  let maxFps = 0;
  let hasZeroFps = false;

  for (let i = 0; i < samples.length; i++) {
    const s = samples[i];
    if (i > 0 && s.ts - samples[i - 1].ts > gapThresholdSec) {
      const gapMs = (samples[i - 1].ts + 1) * 1000;
      srcMbps.push([gapMs, null]);
      srcRtt.push([gapMs, null]);
      srcRetrans.push([gapMs, null]);
      srcDrop.push([gapMs, null]);
      fps.push([gapMs, null]);
      dstMbps.push([gapMs, null]);
      dstRtt.push([gapMs, null]);
      dstRetrans.push([gapMs, null]);
      dstDrop.push([gapMs, null]);
      severity.push([gapMs, null]);
    }
    const tsMs = s.ts * 1000;
    const fpsVal = fpsSeriesPoint(s);
    if (fpsVal === 0) {
      hasZeroFps = true;
    } else if (fpsVal !== null) {
      if (fpsVal < minFps) minFps = fpsVal;
      if (fpsVal > maxFps) maxFps = fpsVal;
    }
    const inRate = usableNative(s) ? observedBitrate(s, true) : null;
    const outRate = usableNative(s) ? observedBitrate(s, false) : null;
    const inRtt = usableNative(s) ? observedRTT(s, true) : null;
    const outRtt = usableNative(s) ? observedRTT(s, false) : null;
    srcMbps.push([tsMs, inRate != null ? Number(inRate.toFixed(2)) : null]);
    srcRtt.push([tsMs, inRtt != null ? Number(inRtt.toFixed(1)) : null]);
    srcRetrans.push([tsMs, srtRetransCount(s, true)]);
    srcDrop.push([tsMs, srtDropCount(s, true)]);
    fps.push([tsMs, fpsVal]);
    dstMbps.push([tsMs, outRate != null ? Number(outRate.toFixed(2)) : null]);
    dstRtt.push([tsMs, outRtt != null ? Number(outRtt.toFixed(1)) : null]);
    dstRetrans.push([tsMs, srtRetransCount(s, false)]);
    dstDrop.push([tsMs, srtDropCount(s, false)]);
    severity.push([tsMs, faultSeverityScore(s.fault_code)]);
  }
  return { srcMbps, srcRtt, srcRetrans, srcDrop, fps, dstMbps, dstRtt, dstRetrans, dstDrop, severity, minFps, maxFps, hasZeroFps };
}

function extractBackupSeries(samples: ChannelSample[], gapThresholdSec: number): BackupSeriesBundle {
  const srcMbps: SeriesPoint[] = [];
  const fps: SeriesPoint[] = [];
  const dstMbps: SeriesPoint[] = [];
  const severity: SeriesPoint[] = [];
  let minFps = Infinity;
  let maxFps = 0;
  let hasZeroFps = false;

  for (let i = 0; i < samples.length; i++) {
    const s = samples[i];
    if (i > 0 && s.ts - samples[i - 1].ts > gapThresholdSec) {
      const gapMs = (samples[i - 1].ts + 1) * 1000;
      srcMbps.push([gapMs, null]);
      fps.push([gapMs, null]);
      dstMbps.push([gapMs, null]);
      severity.push([gapMs, null]);
    }
    const tsMs = s.ts * 1000;
    const fpsVal = fpsSeriesPoint(s);
    if (fpsVal === 0) {
      hasZeroFps = true;
    } else if (fpsVal !== null) {
      if (fpsVal < minFps) minFps = fpsVal;
      if (fpsVal > maxFps) maxFps = fpsVal;
    }
    const inRate = usableNative(s) ? observedBitrate(s, true) : null;
    const outRate = usableNative(s) ? observedBitrate(s, false) : null;
    srcMbps.push([tsMs, inRate != null ? Number(inRate.toFixed(2)) : null]);
    fps.push([tsMs, fpsVal]);
    dstMbps.push([tsMs, outRate != null ? Number(outRate.toFixed(2)) : null]);
    severity.push([tsMs, faultSeverityScore(s.fault_code)]);
  }
  return { srcMbps, fps, dstMbps, severity, minFps, maxFps, hasZeroFps };
}

function finalizeFpsBounds(minV: number, maxV: number, hasZero: boolean): { min: number; max: number } {
  if (!Number.isFinite(minV) || maxV <= 0) {
    return { min: 0, max: 60 };
  }
  if (hasZero || maxV - minV >= 12) {
    return { min: 0, max: Math.ceil((maxV + 6) / 15) * 15 };
  }
  const pad = maxV - minV < 3 ? 3 : 4;
  return {
    min: Math.max(0, Math.floor(minV - pad)),
    max: Math.ceil(maxV + pad),
  };
}

function buildDirectionLayerOption(
  commonTimeAxis: ReturnType<typeof createTimeAxis>,
  primaryLabel: string | undefined,
  backupLabel: string | undefined,
  cleanView: boolean,
  zoom: ZoomWindow | null,
  opts: {
    rateSuffix: string;
    retransSuffix: string;
    dropSuffix: string;
    rateColor: string;
    rateArea: string;
    rttColor: string;
    retransColor: string;
    primaryRate?: SeriesPoint[];
    primaryRtt?: SeriesPoint[];
    primaryRetrans?: SeriesPoint[];
    primaryDrop?: SeriesPoint[];
    backupRate?: SeriesPoint[];
  },
): EChartsOption {
  const series: SeriesOption[] = [];
  if (primaryLabel && opts.primaryRate && opts.primaryRtt && opts.primaryRetrans && opts.primaryDrop) {
    series.push(
      {
        name: `${primaryLabel} ${opts.rateSuffix}`,
        type: "line",
        showSymbol: false,
        itemStyle: { color: opts.rateColor },
        lineStyle: { width: 1.8, color: opts.rateColor },
        areaStyle: { color: opts.rateArea },
        data: opts.primaryRate,
      },
      {
        name: `${primaryLabel} 时延 ms`,
        type: "line",
        yAxisIndex: 1,
        showSymbol: false,
        itemStyle: { color: opts.rttColor },
        lineStyle: { width: 1.4, type: "dashed", color: opts.rttColor },
        data: opts.primaryRtt,
      },
      {
        name: `${primaryLabel} ${opts.retransSuffix}`,
        type: "bar",
        yAxisIndex: 2,
        barMaxWidth: 5,
        itemStyle: { color: opts.retransColor },
        data: opts.primaryRetrans,
      },
      {
        name: `${primaryLabel} ${opts.dropSuffix}`,
        type: "bar",
        yAxisIndex: 2,
        barMaxWidth: 5,
        itemStyle: { color: "#EF4444" },
        data: opts.primaryDrop,
      }
    );
  }
  if (backupLabel && opts.backupRate) {
    series.push({
      name: `${backupLabel} ${opts.rateSuffix}`,
      type: "line",
      showSymbol: false,
      itemStyle: { color: "#22C55E" },
      lineStyle: { width: 1.8, color: "#22C55E" },
      data: opts.backupRate,
    });
  }
  return {
    animation: false,
    tooltip: TOOLTIP_COMMON,
    legend: { top: 2, left: 6, textStyle: { fontSize: 11, color: LEGEND_COLOR } },
    grid: BASE_GRID,
    xAxis: commonTimeAxis,
    dataZoom: cleanView ? [] : [{ type: "inside", xAxisIndex: 0, ...zoom }],
    yAxis: [
      { type: "value", name: "Mb/s", min: 0, minInterval: 1, splitLine: { lineStyle: { color: CHART_SPLIT_COLOR } }, axisLabel: { fontSize: 10.5, color: CHART_LABEL_COLOR }, nameTextStyle: { color: CHART_LABEL_COLOR } },
      { type: "value", name: "ms", position: "right", min: 0, minInterval: 1, max: (v: { max: number }) => Math.max(v.max, 10), splitLine: { show: false }, axisLabel: { fontSize: 10.5, color: CHART_LABEL_COLOR }, nameTextStyle: { color: CHART_LABEL_COLOR } },
      { type: "value", name: "包", position: "right", offset: 46, min: 0, minInterval: 1, max: (v: { max: number }) => Math.max(v.max, 5), splitLine: { show: false }, axisLabel: { fontSize: 10.5, color: CHART_LABEL_COLOR }, nameTextStyle: { color: CHART_LABEL_COLOR } },
    ],
    series,
  };
}

function nearestSample(samples: ChannelSample[], targetSec: number): ChannelSample | undefined {
  if (samples.length === 0) return undefined;
  let lo = 0;
  let hi = samples.length - 1;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (samples[mid].ts < targetSec) lo = mid + 1;
    else hi = mid;
  }
  const cand = samples[lo];
  if (lo > 0 && Math.abs(samples[lo - 1].ts - targetSec) < Math.abs(cand.ts - targetSec)) {
    return samples[lo - 1];
  }
  return cand;
}

export const SyncedTimeline = forwardRef<SyncedTimelineHandle, Props>(function SyncedTimeline(
  { data, liveLegs, showBackupOverlay, cleanView },
  ref
) {
  const layer1Ref = useRef<HTMLDivElement>(null);
  const layer2Ref = useRef<HTMLDivElement>(null);
  const layer3Ref = useRef<HTMLDivElement>(null);
  const layer4Ref = useRef<HTMLDivElement>(null);
  const chartsRef = useRef<ECharts[]>([]);
  const drawnSpanRef = useRef<TimelineSpan | null>(null);

  // Live updates replace `liveLegs` every few seconds. Only the resulting clock-alignment verdict
  // matters here, so the charts are not rebuilt (and a drag not interrupted) unless it changes.
  const skewSource = liveLegs ?? data.live_group?.legs ?? [];
  const alignedLegs = data.legs.map(({ leg }) =>
    Math.abs(skewSource.find((live) => sameRoute(live, leg))?.clock_skew_ms ?? 0) < CLOCK_SKEW_LIMIT_MS ? "1" : "0"
  ).join("");

  useImperativeHandle(ref, () => ({
    exportReportPNG(headerLines: string[]) {
      const charts = chartsRef.current;
      if (charts.length === 0) return;
      const imgs = charts.map((c) => {
        const img = new Image();
        img.src = c.getDataURL({ type: "png", pixelRatio: 2, backgroundColor: "#111316" });
        return img;
      });
      Promise.all(
        imgs.map(
          (img) =>
            new Promise<void>((resolve) => {
              if (img.complete) {
                resolve();
                return;
              }
              img.onload = () => resolve();
              img.onerror = () => resolve();
            })
        )
      ).then(() => {
        const validImgs = imgs.filter((i) => i.naturalWidth > 0 && i.naturalHeight > 0);
        if (validImgs.length === 0) return;
        const width = Math.max(...validImgs.map((i) => i.width), 1600);
        const headerH = 44 + headerLines.length * 32;
        const pad = 24;
        const gap = 14;
        const totalH = headerH + pad + validImgs.reduce((acc, i) => acc + i.height + gap, 0) + pad;

        const canvas = document.createElement("canvas");
        canvas.width = width;
        canvas.height = totalH;
        const ctx = canvas.getContext("2d");
        if (!ctx) return;

        ctx.fillStyle = "#0A0B0D";
        ctx.fillRect(0, 0, width, totalH);

        ctx.fillStyle = "#111316";
        ctx.fillRect(0, 0, width, headerH);
        headerLines.forEach((line, idx) => {
          ctx.font = idx === 0 ? "bold 26px sans-serif" : "19px sans-serif";
          ctx.fillStyle = idx === 0 ? "#F1F3F6" : "#98A1B0";
          ctx.fillText(line, 28, 40 + idx * 32);
        });

        let y = headerH + pad;
        for (const img of validImgs) {
          ctx.drawImage(img, 0, y);
          y += img.height + gap;
        }

        const link = document.createElement("a");
        link.download = `SRT-${data.group.name}-${data.from_ts}.png`;
        link.href = canvas.toDataURL("image/png");
        link.click();
      });
    },
  }));

  // Mount ECharts instances and ResizeObserver once; prop changes only call setOption.
  useEffect(() => {
    const els = [layer1Ref.current, layer2Ref.current, layer3Ref.current, layer4Ref.current];
    if (els.some((el) => !el)) return;

    const instances = els.map((el) => echarts.init(el!));
    instances.forEach((c) => {
      c.group = SYNC_GROUP;
    });
    echarts.connect(SYNC_GROUP);
    chartsRef.current = instances;

    const ro = new ResizeObserver(() => instances.forEach((c) => c.resize()));
    els.forEach((el) => el && ro.observe(el));
    return () => {
      ro.disconnect();
      echarts.disconnect(SYNC_GROUP);
      instances.forEach((c) => c.dispose());
      chartsRef.current = [];
    };
  }, []);

  useEffect(() => {
    const instances = chartsRef.current;
    if (instances.length !== 4) return;

    const visibleLegs = data.legs.filter(({ error }, i) => !error && alignedLegs[i] === "1");
    const primaryLeg = data.legs.length === 1 ? visibleLegs[0]
      : visibleLegs.find(({ leg }) => leg.role === "primary");
    const backupLeg = data.legs.length > 1 && showBackupOverlay
      ? visibleLegs.find(({ leg }) => leg.role === "backup") : undefined;

    const spanSec = Math.max(data.to_ts - data.from_ts, 300);
    const gapThresholdSec = computeGapThresholdSec(spanSec);
    const commonTimeAxis = createTimeAxis(data.from_ts, data.to_ts, spanSec, 10.5);
    const span = { groupId: data.group.id, from: data.from_ts, to: data.to_ts };
    const zoom = carryZoomWindow(readZoomWindow(instances[3]), drawnSpanRef.current, span);
    drawnSpanRef.current = span;

    const pLabel = primaryLeg ? legLabel(primaryLeg) : undefined;
    const bLabel = backupLeg ? legLabel(backupLeg) : undefined;
    const primary = primaryLeg ? extractPrimarySeries(primaryLeg.samples, gapThresholdSec) : undefined;
    const backup = backupLeg ? extractBackupSeries(backupLeg.samples, gapThresholdSec) : undefined;

    // Layer 1: Ingest
    instances[0].setOption(
      buildDirectionLayerOption(commonTimeAxis, pLabel, bLabel, cleanView, zoom, {
        rateSuffix: "推流 Mb/s",
        retransSuffix: "重传接收",
        dropSuffix: "SRT 接收丢弃",
        rateColor: "#38BDF8",
        rateArea: "rgba(56, 189, 248, 0.08)",
        rttColor: "#E2E8F0",
        retransColor: "rgba(245, 158, 11, 0.65)",
        primaryRate: primary?.srcMbps,
        primaryRtt: primary?.srcRtt,
        primaryRetrans: primary?.srcRetrans,
        primaryDrop: primary?.srcDrop,
        backupRate: backup?.srcMbps,
      }),
      { notMerge: true }
    );

    // Layer 2: Live Video FPS & Bitrate Correlation
    const l2Series: SeriesOption[] = [];
    if (pLabel && primary) {
      l2Series.push(
        {
          name: `${pLabel} 推流 Mb/s`,
          type: "line",
          yAxisIndex: 1,
          showSymbol: false,
          itemStyle: { color: "#2DD4BF" },
          lineStyle: { width: 1.8, color: "#2DD4BF" },
          areaStyle: { color: "rgba(45, 212, 191, 0.08)" },
          data: primary.srcMbps,
        },
        {
          name: `${pLabel} 帧率 fps`,
          type: "line",
          showSymbol: false,
          itemStyle: { color: "#F1F3F6" },
          lineStyle: { width: 1.5, color: "#F1F3F6" },
          data: primary.fps,
        }
      );
    }
    if (bLabel && backup) {
      l2Series.push(
        {
          name: `${bLabel} 推流 Mb/s`,
          type: "line",
          yAxisIndex: 1,
          showSymbol: false,
          itemStyle: { color: "#4ADE80" },
          lineStyle: { width: 1.6, color: "#4ADE80" },
          data: backup.srcMbps,
        },
        {
          name: `${bLabel} 帧率 fps`,
          type: "line",
          showSymbol: false,
          itemStyle: { color: "#F59E0B" },
          lineStyle: { width: 1.4, color: "#F59E0B" },
          data: backup.fps,
        }
      );
    }
    const fpsBounds = finalizeFpsBounds(
      Math.min(primary?.minFps ?? Infinity, backup?.minFps ?? Infinity),
      Math.max(primary?.maxFps ?? 0, backup?.maxFps ?? 0),
      Boolean(primary?.hasZeroFps || backup?.hasZeroFps),
    );

    instances[1].setOption(
      {
        animation: false,
        tooltip: TOOLTIP_COMMON,
        legend: { top: 2, left: 6, textStyle: { fontSize: 11, color: LEGEND_COLOR } },
        grid: BASE_GRID,
        xAxis: commonTimeAxis,
        dataZoom: cleanView ? [] : [{ type: "inside", xAxisIndex: 0, ...zoom }],
        yAxis: [
          {
            type: "value",
            name: "fps",
            min: fpsBounds.min,
            max: fpsBounds.max,
            splitLine: { lineStyle: { color: CHART_SPLIT_COLOR } },
            axisLabel: { fontSize: 10.5, color: "#E6E9EF" },
            nameTextStyle: { color: "#E6E9EF" },
          },
          {
            type: "value",
            name: "Mb/s",
            min: 0,
            splitLine: { show: false },
            axisLabel: { fontSize: 10.5, color: "#2DD4BF" },
            nameTextStyle: { color: "#2DD4BF" },
          },
        ],
        series: l2Series,
      },
      { notMerge: true }
    );

    // Layer 3: Egress
    instances[2].setOption(
      buildDirectionLayerOption(commonTimeAxis, pLabel, bLabel, cleanView, zoom, {
        rateSuffix: "拉流 Mb/s",
        retransSuffix: "重传发送",
        dropSuffix: "SRT 发送丢弃",
        rateColor: "#2DD4BF",
        rateArea: "rgba(45, 212, 191, 0.08)",
        rttColor: "#F59E0B",
        retransColor: "rgba(245, 158, 11, 0.55)",
        primaryRate: primary?.dstMbps,
        primaryRtt: primary?.dstRtt,
        primaryRetrans: primary?.dstRetrans,
        primaryDrop: primary?.dstDrop,
        backupRate: backup?.dstMbps,
      }),
      { notMerge: true }
    );

    // Layer 4: Overall Status Band
    const l4Series: SeriesOption[] = [];
    if (pLabel && primary) {
      l4Series.push({
        name: pLabel,
        type: "line",
        step: "end",
        showSymbol: false,
        itemStyle: { color: "#EF4444" },
        lineStyle: { width: 2, color: "#EF4444" },
        areaStyle: { color: "rgba(239, 68, 68, 0.14)" },
        data: primary.severity,
      });
    }
    if (bLabel && backup) {
      l4Series.push({
        name: bLabel,
        type: "line",
        step: "end",
        showSymbol: false,
        itemStyle: { color: "#22C55E" },
        lineStyle: { width: 1.8, color: "#22C55E" },
        data: backup.severity,
      });
    }

    instances[3].setOption(
      {
        animation: false,
        tooltip: {
          ...TOOLTIP_COMMON,
          formatter: (params: unknown) => {
            const list = Array.isArray(params) ? params : [];
            if (list.length === 0) return "";
            const first = list[0] as { value?: [number, number] };
            const ms = first.value?.[0];
            if (!ms) return "";
            const tsSec = Math.floor(ms / 1000);
            const lines = [`<strong>${escapeHtml(formatTime(tsSec))}</strong>`];
            if (primaryLeg && pLabel) {
              const pSample = nearestSample(primaryLeg.samples, tsSec);
              if (pSample && Math.abs(pSample.ts - tsSec) <= gapThresholdSec) {
                const extras: string[] = [];
                if ((pSample.peak_src_dropped ?? 0) > 0 || (pSample.peak_dst_dropped ?? 0) > 0) {
                  const inPeak = pSample.peak_src_dropped ?? (srtDropCount(pSample, true) != null ? 0 : "N/A");
                  const outPeak = pSample.peak_dst_dropped ?? (srtDropCount(pSample, false) != null ? 0 : "N/A");
                  extras.push(`单窗峰值 SRT 丢弃 入${inPeak}/出${outPeak}`);
                }
                if ((pSample.peak_ts_cc_errors ?? 0) > 0) {
                  extras.push(`TS CC 峰值 ${pSample.peak_ts_cc_errors}`);
                }
                const suffix = extras.length > 0 ? ` [${extras.join(" · ")}]` : "";
                lines.push(`${escapeHtml(pLabel)}: ${escapeHtml(pSample.fault_summary || "")}${escapeHtml(suffix)}`);
              }
            }
            if (backupLeg && bLabel) {
              const bSample = nearestSample(backupLeg.samples, tsSec);
              if (bSample && Math.abs(bSample.ts - tsSec) <= gapThresholdSec) {
                lines.push(`${escapeHtml(bLabel)}: ${escapeHtml(bSample.fault_summary || "")}`);
              }
            }
            return lines.join("<br/>");
          },
        },
        legend: { top: 4, left: 6, textStyle: { fontSize: 11, color: LEGEND_COLOR } },
        grid: { left: 50, right: 92, top: 40, bottom: cleanView ? 24 : 46 },
        xAxis: commonTimeAxis,
        yAxis: {
          type: "value",
          min: 0,
          max: 2,
          interval: 1,
          minInterval: 1,
          axisLabel: {
            fontSize: 10.5,
            color: CHART_LABEL_COLOR,
            formatter: (v: number) => (v === 0 ? "正常" : v === 1 ? "波动" : "中断"),
          },
          splitLine: { lineStyle: { color: CHART_SPLIT_COLOR } },
        },
        dataZoom: cleanView
          ? []
          : [
              { type: "inside", xAxisIndex: 0, ...zoom },
              {
                type: "slider",
                ...zoom,
                height: 16,
                bottom: 6,
                borderColor: CHART_AXIS_COLOR,
                backgroundColor: "#0D0F12",
                fillerColor: "rgba(255, 255, 255, 0.12)",
                handleStyle: { color: "#98A1B0", borderColor: "#4E5768" },
                textStyle: { color: CHART_LABEL_COLOR },
              },
            ],
        series: l4Series,
      },
      { notMerge: true }
    );
    instances[3].resize();
  }, [data, alignedLegs, showBackupOverlay, cleanView]);

  const layers = [
    { ref: layer1Ref, name: "推流段 · 发端 → 中转服务器", meta: "码率 / 往返时延 / 重传与 SRT 丢弃", h: 156 },
    {
      ref: layer2Ref,
      name: "帧率与码率联动",
      meta: "实时帧率 fps / 推流码率 Mb/s",
      h: 148,
    },
    { ref: layer3Ref, name: "拉流段 · 中转服务器 → 收端", meta: "码率 / 往返时延 / 重传与 SRT 丢弃", h: 156 },
    { ref: layer4Ref, name: "整路信号状态", meta: "正常 / 波动 / 中断 · 遥测未知处留空", h: cleanView ? 124 : 156 },
  ];

  return (
    <div className="space-y-2.5">
      {layers.map((layer) => (
        <div
          key={layer.name}
          className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden"
        >
          <div className="flex items-center justify-between border-b border-[#1D212A] bg-[#14171C] px-3.5 py-1.5">
            <span className="text-[12px] font-medium text-[#E6E9EF]">{layer.name}</span>
            <span className="text-[11px] text-[#757E8F]">{layer.meta}</span>
          </div>
          <div ref={layer.ref} style={{ width: "100%", height: layer.h }} />
        </div>
      ))}
    </div>
  );
});
