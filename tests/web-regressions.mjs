import assert from "node:assert/strict";
import test from "node:test";
import * as echarts from "../web/node_modules/echarts/dist/echarts.esm.mjs";
import { carryZoomWindow, delayAxisMax, insideZoom, readZoomWindow } from "../web/src/lib/chartRefresh.ts";
import { isHighRTT } from "../web/src/lib/broadcastTelemetry.ts";
import { mergeSavedPower } from "../web/src/lib/eventSheetDraft.ts";

const signal = (id, extra = {}) => ({
  id, name: id, direction: "venue_to_hub", redundancy_type: "single", enabled: true, expected_active: true,
  legs: [{ role: "single", node_id: "vps-1", channel_id: id, mode: "srt-relay", carrier: "", src_device: "",
    dst_device: "", in_port: 20001, out_port: 21001 }], ...extra,
});

// A real ECharts instance without a DOM; the same version the bundle uses.
const chart = (t) => {
  const c = echarts.init(null, null, { renderer: "svg", ssr: true, width: 600, height: 200 });
  t.after(() => c.dispose());
  return c;
};
const axisExtent = (c, name) => c.getModel().getComponent(name).axis.scale.getExtent();

test("an emergency stop keeps every unsaved edit and only applies the saved switch state", () => {
  const saved = { event_name: "Cup", sites: { venue: "A", hub: "B" }, signal_groups: [signal("cam1", { enabled: false }), signal("cam2")] };
  const draft = {
    event_name: "Cup final", sites: { venue: "Arena", hub: "B" },
    signal_groups: [signal("cam1", { name: "PGM" }), signal("cam2", { expected_active: false }), signal("new", { enabled: false })],
  };
  const merged = mergeSavedPower(draft, saved);
  assert.deepEqual(merged, { ...draft, signal_groups: [{ ...draft.signal_groups[0], enabled: false }, ...draft.signal_groups.slice(1)] });
  assert.equal(draft.signal_groups[0].enabled, true, "the draft must not be mutated");
});

test("the delay axis leaves its 100 ms placeholder once positive values arrive", (t) => {
  const c = chart(t);
  const draw = (points) => c.setOption({
    animation: false, xAxis: { type: "time" },
    yAxis: { type: "value", min: 0, max: delayAxisMax(points.some(([, v]) => v > 0)) },
    series: [{ type: "line", data: points }],
  }, { replaceMerge: ["series"] });
  draw([[1000, 0], [2000, 0]]);
  assert.deepEqual(axisExtent(c, "yAxis"), [0, 100]);
  draw([[1000, 0], [2000, 340]]);
  assert.ok(axisExtent(c, "yAxis")[1] >= 340, `340 ms is outside 0..${axisExtent(c, "yAxis")[1]}`);
  draw([[1000, 0], [2000, 0]]);
  assert.deepEqual(axisExtent(c, "yAxis"), [0, 100]);
});

test("timeline zoom survives a redraw of the same range and resets for a new one", (t) => {
  const c = chart(t);
  let drawn = null;
  const draw = (span, snapshot = false) => {
    const zoom = carryZoomWindow(readZoomWindow(c), drawn, span);
    drawn = span;
    c.setOption({
      animation: false,
      xAxis: { type: "time", min: span.from * 1000, max: span.to * 1000 }, yAxis: {},
      dataZoom: snapshot ? insideZoom(zoom, false) : [...insideZoom(zoom, true), { type: "slider", ...zoom }],
      series: [{ type: "line", data: Array.from({ length: 31 }, (_, i) => [(span.from + i * 10) * 1000, i]) }],
    }, { notMerge: true });
  };
  const span = { groupId: "cam1", from: 10_000, to: 10_300 };
  draw(span);
  assert.equal(readZoomWindow(c), null, "an untouched chart shows the whole range");
  assert.deepEqual(insideZoom(null, false), [], "an unzoomed snapshot needs no zoom component");
  c.dispatchAction({ type: "dataZoom", startValue: 10_100_000, endValue: 10_200_000 });
  assert.deepEqual(axisExtent(c, "xAxis"), [10_100_000, 10_200_000]);

  draw({ ...span });
  assert.deepEqual(axisExtent(c, "xAxis"), [10_100_000, 10_200_000]);
  draw(span, true);
  assert.deepEqual(axisExtent(c, "xAxis"), [10_100_000, 10_200_000], "a snapshot shows the zoomed window");
  draw(span);
  assert.deepEqual(axisExtent(c, "xAxis"), [10_100_000, 10_200_000], "leaving a snapshot keeps the window");
  draw({ ...span, from: 10_150, to: 10_450 });
  assert.deepEqual(axisExtent(c, "xAxis"), [10_150_000, 10_200_000], "a refreshed range keeps what is still visible");
  draw({ ...span, from: 9_000, to: 10_450 });
  assert.deepEqual(axisExtent(c, "xAxis"), [9_000_000, 10_450_000], "another preset starts unzoomed");
  c.dispatchAction({ type: "dataZoom", startValue: 9_100_000, endValue: 9_200_000 });
  draw({ groupId: "cam2", from: 9_000, to: 10_450 });
  assert.deepEqual(axisExtent(c, "xAxis"), [9_000_000, 10_450_000], "another signal starts unzoomed");
});

test("a zero RTT threshold disables the dashboard warning instead of meaning 250 ms", () => {
  assert.equal(isHighRTT(400, 250), true);
  assert.equal(isHighRTT(249, 250), false);
  assert.equal(isHighRTT(400, 0), false);
  assert.equal(isHighRTT(null, 250), false);
});
