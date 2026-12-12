import type { GroupTimelineResponse, SignalGroupLiveView } from "../types";
import { isLiveSample } from "./broadcastTelemetry.ts";

function hasRollingSample(leg: SignalGroupLiveView["legs"][number]) {
  const sample = leg.sample;
  return isLiveSample(leg) && (!sample.stats_status || sample.stats_status === "ok") &&
    Math.abs(leg.clock_skew_ms ?? 0) < 2000 && sample.ts <= Math.floor(Date.now() / 1000) + 2;
}

export function retainFailedTimelineLegs(server: GroupTimelineResponse, prior: GroupTimelineResponse | null): GroupTimelineResponse {
  if (!prior || prior.group.id !== server.group.id) return server;
  const legs = server.legs.map(entry => {
    if (!entry.error) return entry;
    const previous = prior.legs.find(p => p.leg.node_id === entry.leg.node_id && p.leg.channel_id === entry.leg.channel_id);
    if (!previous || (previous.error && !previous.retained_range)) return entry;
    const retainedEvents = previous.retained_events ?? prior.events?.filter(event =>
      event.node_id === entry.leg.node_id && event.channel_id === entry.leg.channel_id) ?? [];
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
): GroupTimelineResponse {
  if (server.group.id !== live.id) return server;
  const matchingPrior = prior?.group.id === server.group.id ? prior : null;
  const liveTo = live.legs.reduce((to, leg) =>
    hasRollingSample(leg) ? Math.max(to, leg.sample.ts) : to, server.to_ts);
  const to = Math.max(liveTo, matchingPrior?.to_ts ?? server.to_ts);
  const from = to > server.to_ts ? Math.max(server.from_ts, to - windowSeconds) : server.from_ts;
  let changed = from !== server.from_ts || to !== server.to_ts;

  const legs = server.legs.map((entry) => {
    if (entry.error) return entry;
    const matches = (leg: { node_id: string; channel_id: string }) =>
      leg.node_id === entry.leg.node_id && leg.channel_id === entry.leg.channel_id;
    const current = live.legs.find(matches);
    const previous = matchingPrior?.legs.find(({ leg }) => matches(leg));
    const last = entry.samples.at(-1);
    const after = last?.timeline_bucket?.latest_ts ?? last?.ts ?? from - 1;
    const replay = previous?.error ? [] : previous?.samples.filter(p => !p.timeline_bucket && p.ts > after && p.ts >= from && p.ts <= to) ?? [];
    const newer = replay.at(-1)?.ts ?? after;
    if (current && hasRollingSample(current) && current.sample.ts > newer && current.sample.ts >= from && current.sample.ts <= to) {
      replay.push(current.sample);
    }
    // Once the rolling range moves, drop entire boundary buckets that would
    // contribute counts from before the new edge. The next SQL query clips it.
    const retained = from > server.from_ts ? entry.samples.filter(p => p.ts >= from) : entry.samples;
    if (!replay.length && retained.length === entry.samples.length) return entry;
    changed = true;
    return { ...entry, samples: [...retained, ...replay] };
  });

  return changed ? { ...server, from_ts: from, to_ts: to, live_group: live, legs } : server;
}
