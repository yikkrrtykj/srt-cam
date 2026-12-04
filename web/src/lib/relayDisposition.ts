import type { ChannelSample } from "@/types";

type State = "verified" | "mismatch" | "incomplete" | "unavailable" | "unsupported";

export const relayRows = [
  { key: "sent", label: "本机发送提交成功", color: "#58846e", detail: "VPS 已将媒体消息交给本机 SRT 发送接口。远端实际收流由接收端确认。" },
  { key: "failed", label: "发送接口失败", color: "#ea7777" },
  { key: "connected", label: "已连接时队列丢弃", color: "#d96066", detail: "丢弃时引擎观测到拉流会话已连接。接收端的实际收流与画面需在接收端确认。" },
  { key: "waiting", label: "等待拉流时队列丢弃", color: "#ae9857" },
  { key: "unknown", label: "连接状态未知时丢弃", color: "#778496" },
  { key: "unclassified", label: "队列满导致丢弃（未分类）", color: "#687386", detail: "旧数据记录了队列丢弃总量，丢弃发生时的连接状态未知。" },
  { key: "flush", label: "连接时清除旧数据", color: "#bda55c" },
  { key: "shutdown", label: "引擎停止时丢弃", color: "#9b836d" },
  { key: "closing", label: "区间结束时积压", color: "#567a99", detail: "区间结束时仍在队列等待或正在提交发送的消息。" },
] as const;

type Key = typeof relayRows[number]["key"];
type Values = Record<Key, number | null>;
const validCount = (value: number | null): value is number =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 0;

export function summarizeRelay(samples: ChannelSample[], bytes = false) {
  const observed = samples.filter((s) => s.timeline_bucket ? s.timeline_bucket.native_samples > 0
    : s.has_native_stats && !s.stats_stale && (!s.stats_status || s.stats_status === "ok"));
  const known = observed.filter((s) => (s.timeline_bucket?.app_conservation_samples ?? 0) > 0 || s.app_conservation_known === true);
  const first = samples[0];
  const last = samples.at(-1);
  const open = first?.relay_interval_bounds;
  const close = last?.relay_interval_bounds;
  const sum = (f: (s: ChannelSample) => number | undefined) => {
    const values = observed.map(f).filter((n): n is number => typeof n === "number");
    return !values.length && !known.length ? null : values.reduce((a, b) => a + b, 0);
  };
  const classes = observed.filter((s) => s.queue_drop_classes != null);
  const classified = (f: (s: NonNullable<ChannelSample["queue_drop_classes"]>) => number) =>
    classes.length ? classes.reduce((a, s) => a + f(s.queue_drop_classes!), 0) : null;
  const beginning = open ? (bytes ? open.open_bytes : open.open_pkts) : null;
  const ending = close ? (bytes ? close.close_bytes : close.close_pkts) : null;
  const received = sum((s) => bytes ? s.app_rx_ok_bytes : s.app_rx_ok_pkts);
  const dropped = sum((s) => bytes ? s.app_queue_drop_bytes : s.app_queue_drops);
  const waiting = classified((x) => bytes ? x.waiting_bytes : x.waiting_pkts);
  const connected = classified((x) => bytes ? x.connected_bytes : x.connected_pkts);
  const unknown = classified((x) => bytes ? x.unknown_bytes : x.unknown_pkts);
  const totals: Values = {
    sent: sum((s) => bytes ? s.app_sent_bytes : s.app_sent_pkts),
    failed: sum((s) => bytes ? s.app_send_err_bytes : s.app_send_errs),
    connected, waiting, unknown,
    unclassified: dropped == null ? null : dropped - (waiting ?? 0) - (connected ?? 0) - (unknown ?? 0),
    flush: sum((s) => bytes ? s.app_reconnect_flush_bytes : s.app_reconnect_flush_pkts),
    shutdown: sum((s) => bytes ? s.app_shutdown_drop_bytes : s.app_shutdown_drop_pkts),
    closing: ending,
  };
  const assigned = Object.values(totals).reduce<number>((acc, value) => acc + (value ?? 0), 0);
  const available = received != null && beginning != null ? received + beginning : null;
  const contiguous = known.length === samples.length && samples.every((s, i) => {
    const b = s.relay_interval_bounds;
    const previous = samples[i - 1]?.relay_interval_bounds;
    if (!b || !s.app_interval_accounting || !s.instance_id || s.instance_id !== first.instance_id ||
        (s.timeline_bucket && (s.timeline_bucket.instance_changed ||
          s.timeline_bucket.native_samples !== s.timeline_bucket.samples)) ||
        b.to_ms <= b.from_ms) return false;
    return i === 0 || (previous?.to_ms === b.from_ms &&
      previous.close_pkts === b.open_pkts && previous.close_bytes === b.open_bytes);
  });

  let state: State = "unavailable";
  if (known.length || observed.some((s) => s.relay_interval_bounds || s.queue_drop_classes)) {
    const intervalMismatch = samples.some((s) => {
      const check = s.app_interval_accounting;
      return s.relay_interval_bounds?.any_mismatch === true ||
        (check != null && (check.pkt_imbalance !== 0 || check.byte_imbalance !== 0));
    });
    if (intervalMismatch) {
      state = "mismatch";
    } else if (!contiguous || !validCount(available) || !validCount(beginning) || !validCount(ending)) {
      state = "incomplete";
    } else if (!validCount(assigned) ||
        Object.values(totals).some((value) => value !== null && !validCount(value)) ||
        assigned !== available) {
      state = "mismatch";
    } else {
      state = "verified";
    }
  } else if (observed.length) {
    state = "unsupported";
  }

  return { state, totals, beginning, received, assigned, available, dropped, from: open?.from_ms, to: close?.to_ms };
}

export function relayPercent(value: number, total: number): string {
  const percent = (value / total) * 100;
  return percent > 0 && percent < 0.01 ? "<0.01%" : percent.toFixed(2) + "%";
}
