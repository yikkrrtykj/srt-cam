import type { ChannelSample } from "../types";
import { usableNative } from "./historicalTelemetry.ts";

type State = "verified" | "mismatch" | "incomplete" | "unavailable" | "unsupported";
type Key = "sent" | "failed" | "connected" | "waiting" | "unknown" | "unclassified" | "flush" | "shutdown" | "closing";
type Values = Record<Key, number | null>;

const validCount = (value: number | null): value is number =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 0;

export function summarizeRelay(samples: ChannelSample[], bytes = false) {
  const first = samples[0];
  const last = samples.at(-1);
  const open = first?.relay_interval_bounds;
  const close = last?.relay_interval_bounds;

  let observedCount = 0;
  let knownCount = 0;
  let hasAccountingEvidence = false;
  let intervalMismatch = false;
  let contiguous = Boolean(first?.instance_id);
  const firstInstance = first?.instance_id;

  let hasRx = false, rxSum = 0;
  let hasDropped = false, droppedSum = 0;
  let hasSent = false, sentSum = 0;
  let hasFailed = false, failedSum = 0;
  let hasFlush = false, flushSum = 0;
  let hasShutdown = false, shutdownSum = 0;
  let classesCount = 0, waitingSum = 0, connectedSum = 0, unknownSum = 0;

  for (let i = 0; i < samples.length; i++) {
    const s = samples[i];
    const bucket = s.timeline_bucket;
    const isObserved = bucket ? bucket.native_samples > 0 : usableNative(s);
    if (isObserved) {
      observedCount++;
      if ((bucket?.app_conservation_samples ?? 0) > 0 || s.app_conservation_known === true) {
        knownCount++;
      }
      if (s.relay_interval_bounds || s.queue_drop_classes) {
        hasAccountingEvidence = true;
      }
      const rx = bytes ? s.app_rx_ok_bytes : s.app_rx_ok_pkts;
      if (typeof rx === "number") { hasRx = true; rxSum += rx; }
      const dr = bytes ? s.app_queue_drop_bytes : s.app_queue_drops;
      if (typeof dr === "number") { hasDropped = true; droppedSum += dr; }
      const se = bytes ? s.app_sent_bytes : s.app_sent_pkts;
      if (typeof se === "number") { hasSent = true; sentSum += se; }
      const fe = bytes ? s.app_send_err_bytes : s.app_send_errs;
      if (typeof fe === "number") { hasFailed = true; failedSum += fe; }
      const fl = bytes ? s.app_reconnect_flush_bytes : s.app_reconnect_flush_pkts;
      if (typeof fl === "number") { hasFlush = true; flushSum += fl; }
      const sh = bytes ? s.app_shutdown_drop_bytes : s.app_shutdown_drop_pkts;
      if (typeof sh === "number") { hasShutdown = true; shutdownSum += sh; }
      const qdc = s.queue_drop_classes;
      if (qdc != null) {
        classesCount++;
        waitingSum += bytes ? qdc.waiting_bytes : qdc.waiting_pkts;
        connectedSum += bytes ? qdc.connected_bytes : qdc.connected_pkts;
        unknownSum += bytes ? qdc.unknown_bytes : qdc.unknown_pkts;
      }
    }

    const check = s.app_interval_accounting;
    if (
      s.relay_interval_bounds?.any_mismatch === true ||
      (check != null && (check.pkt_imbalance !== 0 || check.byte_imbalance !== 0))
    ) {
      intervalMismatch = true;
    }

    if (contiguous) {
      const b = s.relay_interval_bounds;
      if (
        !b || !check || !s.instance_id || s.instance_id !== firstInstance ||
        // The top-level flag only describes the last sample of a bucket.
        (bucket && (bucket.instance_changed || bucket.native_samples !== bucket.samples ||
          bucket.app_conservation_samples !== bucket.samples)) ||
        b.to_ms <= b.from_ms
      ) {
        contiguous = false;
      } else if (i > 0) {
        const previous = samples[i - 1].relay_interval_bounds;
        if (
          previous?.to_ms !== b.from_ms ||
          previous.close_pkts !== b.open_pkts ||
          previous.close_bytes !== b.open_bytes
        ) {
          contiguous = false;
        }
      }
    }
  }

  contiguous = contiguous && knownCount === samples.length;

  const resolveSum = (hasValue: boolean, total: number) =>
    !hasValue && knownCount === 0 ? null : total;

  const beginning = open ? (bytes ? open.open_bytes : open.open_pkts) : null;
  const ending = close ? (bytes ? close.close_bytes : close.close_pkts) : null;
  const received = resolveSum(hasRx, rxSum);
  const dropped = resolveSum(hasDropped, droppedSum);
  const waiting = classesCount > 0 ? waitingSum : null;
  const connected = classesCount > 0 ? connectedSum : null;
  const unknown = classesCount > 0 ? unknownSum : null;
  const sent = resolveSum(hasSent, sentSum);
  const failed = resolveSum(hasFailed, failedSum);
  const flush = resolveSum(hasFlush, flushSum);
  const shutdown = resolveSum(hasShutdown, shutdownSum);
  const unclassified = dropped == null ? null : dropped - (waiting ?? 0) - (connected ?? 0) - (unknown ?? 0);

  const totals: Values = {
    sent, failed, connected, waiting, unknown, unclassified, flush, shutdown, closing: ending,
  };
  const assigned =
    (sent ?? 0) + (failed ?? 0) + (connected ?? 0) + (waiting ?? 0) +
    (unknown ?? 0) + (unclassified ?? 0) + (flush ?? 0) + (shutdown ?? 0) + (ending ?? 0);
  const available = received != null && beginning != null ? received + beginning : null;

  let state: State = "unavailable";
  if (knownCount > 0 || hasAccountingEvidence) {
    if (intervalMismatch) {
      state = "mismatch";
    } else if (!contiguous || !validCount(available) || !validCount(beginning) || !validCount(ending)) {
      state = "incomplete";
    } else if (
      !validCount(assigned) ||
      (sent !== null && !validCount(sent)) ||
      (failed !== null && !validCount(failed)) ||
      (connected !== null && !validCount(connected)) ||
      (waiting !== null && !validCount(waiting)) ||
      (unknown !== null && !validCount(unknown)) ||
      (unclassified !== null && !validCount(unclassified)) ||
      (flush !== null && !validCount(flush)) ||
      (shutdown !== null && !validCount(shutdown)) ||
      assigned !== available
    ) {
      state = "mismatch";
    } else {
      state = "verified";
    }
  } else if (observedCount > 0) {
    state = "unsupported";
  }

  return { state, totals, beginning, received, assigned, available, dropped, from: open?.from_ms, to: close?.to_ms };
}

export function relayPercent(value: number, total: number): string {
  const percent = (value / total) * 100;
  return percent > 0 && percent < 0.01 ? "<0.01%" : percent.toFixed(2) + "%";
}
