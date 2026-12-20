import assert from "node:assert/strict";
import { test } from "node:test";
import { summarizeRelay, relayPercent } from "../web/src/lib/relayDisposition.ts";

const amount = (n) => n * 1316;
function point(from, to, open, close, received, sent, extra = {}) {
  return {
    has_native_stats: true, app_conservation_known: true, instance_id: "process-a",
    app_rx_ok_pkts: received, app_rx_ok_bytes: amount(received),
    app_sent_pkts: sent, app_sent_bytes: amount(sent),
    app_interval_accounting: { pkt_imbalance: 0, byte_imbalance: 0 },
    relay_interval_bounds: {
      from_ms: from, to_ms: to, open_pkts: open, close_pkts: close,
      open_bytes: amount(open), close_bytes: amount(close),
    },
    ...extra,
  };
}

test("backlog can allow submitting more messages than arrived in the selected interval", () => {
  const rows = [point(1000, 2000, 10, 5, 0, 5), point(2000, 3000, 5, 1, 10, 14)];
  const actual = summarizeRelay(rows);
  assert.deepEqual([actual.state, actual.received, actual.assigned, actual.available], ["verified", 10, 20, 20]);
  assert.equal(actual.totals.closing, 1);
  const bytes = summarizeRelay(rows, true);
  assert.equal(bytes.state, "verified");
  assert.equal(bytes.assigned, amount(20));
});

test("missing, shifted or cross-instance boundaries cannot qualify a bar", () => {
  const first = point(1000, 2000, 10, 5, 0, 5);
  for (const second of [
    point(2001, 3000, 5, 1, 10, 14),
    point(2000, 3000, 6, 2, 10, 14),
    point(2000, 3000, 5, 1, 10, 14, { instance_id: "process-b" }),
    point(2000, 3000, 5, 1, 10, 14, { relay_interval_bounds: undefined }),
    point(2000, 3000, 5, 1, 10, 14, { timeline_bucket: { samples: 5, native_samples: 4 } }),
  ]) {
    assert.equal(summarizeRelay([first, second]).state, "incomplete");
  }
});

test("a balanced bucket needs conservation evidence for every sample", () => {
  const bucket = { samples: 3, native_samples: 3 };
  const row = point(1000, 4000, 0, 0, 12, 12);
  for (const bytes of [false, true]) {
    for (const count of [undefined, 0, 1, 2, 3]) {
      const timeline_bucket = { ...bucket, app_conservation_samples: count };
      const result = summarizeRelay([{ ...row, timeline_bucket }], bytes);
      assert.equal(result.state, count === 3 ? "verified" : "incomplete");
      assert.equal(result.received, bytes ? amount(12) : 12);
    }
  }
});

test("legacy drop totals and available portions of a partial bucket are retained", () => {
  const old = { has_native_stats: true, app_queue_drops: 7, app_sent_pkts: 3 };
  const v402 = point(1000, 2000, 0, 0, 10, 7, {
    app_queue_drops: 3,
    queue_drop_classes: { waiting_pkts: 2, connected_pkts: 1, unknown_pkts: 0 },
  });
  assert.equal(summarizeRelay([old]).state, "unsupported");
  assert.equal(summarizeRelay([old]).totals.unclassified, 7);
  const mixed = summarizeRelay([old, v402]);
  assert.equal(mixed.state, "incomplete");
  assert.equal(mixed.totals.unclassified, 7);
  assert.equal(mixed.totals.waiting, 2);
  assert.equal(mixed.totals.sent, 10);
  const partial = summarizeRelay([{ ...v402, has_native_stats: false, timeline_bucket: { samples: 2, native_samples: 1 } }]);
  assert.equal(partial.state, "incomplete");
  assert.equal(partial.totals.waiting, 2);
});

test("a bad classification, conserved sum or earlier mismatch will not normalize to 100%", () => {
  const classifiedTooMany = point(1000, 2000, 0, 0, 10, 9, {
    app_queue_drops: 1, queue_drop_classes: { waiting_pkts: 2, connected_pkts: 1, unknown_pkts: 0 },
  });
  const measuredMismatch = point(1000, 2000, 0, 0, 10, 10);
  measuredMismatch.relay_interval_bounds.any_mismatch = true;
  assert.equal(summarizeRelay([classifiedTooMany]).state, "mismatch");
  assert.equal(summarizeRelay([point(1000, 2000, 0, 0, 10, 9)]).state, "mismatch");
  assert.equal(summarizeRelay([measuredMismatch]).state, "mismatch");
});

test("small nonzero proportions never read as zero", () => {
  assert.equal(relayPercent(0, 1e9), "0.00%");
  assert.equal(relayPercent(1, 1e9), "<0.01%");
  assert.equal(relayPercent(138938, 143075), "97.11%");
});
