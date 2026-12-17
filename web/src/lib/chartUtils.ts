import { formatTime, pad2 } from "@/api";

export const CHART_SPLIT_COLOR = "rgba(255,255,255,0.045)";
export const CHART_AXIS_COLOR = "#232730";
export const CHART_LABEL_COLOR = "#757E8F";

export function computeGapThresholdSec(spanSec: number): number {
  return Math.max(30, Math.ceil((spanSec / 600) * 3));
}

export function createTimeAxis(fromSec: number, toSec: number, spanSec: number, fontSize: number) {
  return {
    type: "time" as const,
    min: fromSec * 1000,
    max: toSec * 1000,
    axisLine: { lineStyle: { color: CHART_AXIS_COLOR } },
    axisTick: { show: false },
    axisLabel: {
      color: CHART_LABEL_COLOR,
      fontSize,
      formatter: (v: number) => {
        if (spanSec >= 12 * 3600) {
          const d = new Date(v);
          return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
        }
        return formatTime(Math.floor(v / 1000));
      },
    },
  };
}

export function createDarkTooltipBase(fontSize: number) {
  return {
    trigger: "axis" as const,
    confine: true,
    appendToBody: true,
    axisPointer: { type: "line" as const, lineStyle: { color: "#4E5768", type: "dashed" as const } },
    backgroundColor: "rgba(17, 19, 24, 0.96)",
    borderColor: "#2C3240",
    textStyle: { color: "#F1F3F6", fontSize },
  };
}
