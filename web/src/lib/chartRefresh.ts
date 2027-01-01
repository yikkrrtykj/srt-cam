/** Helpers for redrawing a live chart without losing state that belongs to the operator or the data. */

/**
 * Y-axis maximum for the delay chart. `null` hands scaling back to ECharts; leaving the key out
 * would keep the previous placeholder, because live refreshes merge axis options.
 */
export function delayAxisMax(hasPositiveValue: boolean): number | null {
  return hasPositiveValue ? null : 100;
}

/** Operator-selected zoom in epoch milliseconds. */
export interface ZoomWindow {
  startValue: number;
  endValue: number;
}

export interface TimelineSpan {
  groupId: string;
  from: number;
  to: number;
}

/** Current zoom of a chart, or null when the whole range is shown. */
export function readZoomWindow(chart: { getOption: () => unknown }): ZoomWindow | null {
  const option = chart.getOption() as { dataZoom?: Array<Partial<ZoomWindow> & { start?: number; end?: number }> } | undefined;
  const zoom = option?.dataZoom?.[0];
  if (!zoom || ((zoom.start ?? 0) <= 0 && (zoom.end ?? 100) >= 100)) return null;
  const { startValue, endValue } = zoom;
  return typeof startValue === "number" && typeof endValue === "number" && endValue > startValue
    ? { startValue, endValue }
    : null;
}

/** Keep the zoom when the same signal and span is redrawn; a newly chosen range starts unzoomed. */
export function carryZoomWindow(zoom: ZoomWindow | null, prev: TimelineSpan | null, next: TimelineSpan): ZoomWindow | null {
  if (!zoom || !prev || prev.groupId !== next.groupId) return null;
  const span = next.to - next.from;
  if (Math.abs(span - (prev.to - prev.from)) > Math.max(2, span * 0.02)) return null;
  const startValue = Math.max(zoom.startValue, next.from * 1000);
  const endValue = Math.min(zoom.endValue, next.to * 1000);
  return endValue > startValue ? { startValue, endValue } : null;
}

/**
 * Mouse zoom for one chart. A snapshot is not interactive, but it keeps the operator's window so the
 * picture shows what they zoomed to and leaving the snapshot returns to it.
 */
export function insideZoom(zoom: ZoomWindow | null, interactive: boolean) {
  if (!interactive && !zoom) return [];
  return [{ type: "inside" as const, xAxisIndex: 0, disabled: !interactive, ...zoom }];
}
