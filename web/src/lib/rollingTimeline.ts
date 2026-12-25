import type { ChannelSample, GroupTimelineResponse, SignalGroupLiveView } from "../types";
import { CLOCK_SKEW_LIMIT_MS, isLiveSample, sameRoute } from "./broadcastTelemetry.ts";

function hasRollingSample(leg: SignalGroupLiveView["legs"][number]) {
  const sample = leg.sample;
  return isLiveSample(leg) && (!sample.stats_status || sample.stats_status === "ok") &&
    Math.abs(leg.clock_skew_ms ?? 0) < CLOCK_SKEW_LIMIT_MS && sample.ts <= Math.floor(Date.now() / 1000) + 2;
}

export function retainFailedTimelineLegs(server: GroupTimelineResponse, prior: GroupTimelineResponse | null): GroupTimelineResponse {
  if (!prior || prior.group.id !== server.group.id) return server;
  const legs = server.legs.map(entry => {
    if (!entry.error) return entry;
    const previous = prior.legs.find(p => sameRoute(p.leg, entry.leg));
    if (!previous || (previous.error && !previous.retained_range)) return entry;
    const retainedEvents = previous.retained_events ?? prior.events?.filter(event =>
      sameRoute(event, entry.leg)) ?? [];
    return { ...entry, samples: previous.samples, host: previous.host, sample_interval_sec: previous.sample_interval_sec,
      retained_range: previous.retained_range ?? { from: prior.from_ts, to: prior.to_ts }, retained_events: retainedEvents };
  });
  return { ...server, legs };
}

export function mergeLiveTimeline(
  server: GroupTimelineResponse,
  prior: GroupTimelineResponse | null,
  live: SignalGroupLiveView,
  windowSeconds: number,
  fixedFromTs?: number,
): GroupTimelineResponse {
  if (server.group.id !== live.id) return server;
  const matchingPrior = prior?.group.id === server.group.id ? prior : null;
  let liveTo = server.to_ts;
  for (let i = 0; i < live.legs.length; i++) {
    const leg = live.legs[i];
    // An omitted or failed route cannot contribute a point. Letting it
    // move the window would still discard history on the other route.
    if (hasRollingSample(leg) && leg.sample.ts > liveTo &&
        server.legs.some(entry => !entry.error && sameRoute(entry.leg, leg))) {
      liveTo = leg.sample.ts;
    }
  }
  const hasFixedFrom = fixedFromTs != null;
  const to = hasFixedFrom
    ? Math.max(liveTo, matchingPrior?.to_ts ?? server.to_ts, fixedFromTs)
    : Math.max(liveTo, matchingPrior?.to_ts ?? server.to_ts);
  const from = hasFixedFrom
    ? fixedFromTs
    : to > server.to_ts
      ? Math.max(server.from_ts, to - windowSeconds)
      : server.from_ts;
  let changed = from !== server.from_ts || to !== server.to_ts;

  const legs = server.legs.map((entry) => {
    if (entry.error) return entry;
    const current = live.legs.find(leg => sameRoute(leg, entry.leg));
    const previous = matchingPrior?.legs.find(({ leg }) => sameRoute(leg, entry.leg));
    const last = entry.samples.at(-1);
    const after = last?.timeline_bucket?.latest_ts ?? last?.ts ?? from - 1;
    const replay: ChannelSample[] = [];
    if (previous && !previous.error && previous.samples.length > 0) {
      // Samples are chronological; walk backwards from the tail to avoid rescanning the full window.
      let tail = previous.samples.length - 1;
      while (tail >= 0 && previous.samples[tail].ts > after) {
        tail--;
      }
      for (let i = tail + 1; i < previous.samples.length; i++) {
        const p = previous.samples[i];
        if (!p.timeline_bucket && p.ts >= from && p.ts <= to) {
          replay.push(p);
        }
      }
    }
    const newer = replay.at(-1)?.ts ?? after;
    if (current && hasRollingSample(current) && current.sample.ts > newer && current.sample.ts >= from && current.sample.ts <= to) {
      replay.push(current.sample);
    }
    // Once the rolling range moves (or fixedFromTs advances past server.from_ts), drop prefix samples < from.
    // When from === server.from_ts, keep floor-aligned downsampled SQLite buckets already filtered by WHERE ts >= from.
    let dropPrefix = 0;
    if (from > server.from_ts) {
      while (dropPrefix < entry.samples.length && entry.samples[dropPrefix].ts < from) {
        dropPrefix++;
      }
    }
    if (replay.length === 0 && dropPrefix === 0) return entry;
    changed = true;
    const base = dropPrefix > 0 ? entry.samples.slice(dropPrefix) : entry.samples;
    const samples = replay.length > 0 ? base.concat(replay) : base;
    return { ...entry, samples };
  });

  return changed ? { ...server, from_ts: from, to_ts: to, live_group: live, legs } : server;
}
