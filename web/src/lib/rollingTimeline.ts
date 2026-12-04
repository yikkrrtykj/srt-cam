import type { GroupTimelineResponse, SignalGroupLiveView } from "../types";

export function mergeLiveTimeline(
  server: GroupTimelineResponse,
  prior: GroupTimelineResponse | null,
  live: SignalGroupLiveView,
  windowSeconds: number,
): GroupTimelineResponse {
  if (server.group.id !== live.id) return server;
  const matchingPrior = prior?.group.id === server.group.id ? prior : null;
  const liveTo = live.legs.reduce((to, leg) =>
    leg.node_online ? Math.max(to, leg.sample.ts) : to, server.to_ts);
  const to = Math.max(liveTo, matchingPrior?.to_ts ?? server.to_ts);
  const from = to > server.to_ts ? Math.max(server.from_ts, to - windowSeconds) : server.from_ts;
  let changed = from !== server.from_ts || to !== server.to_ts;

  const legs = server.legs.map((entry) => {
    const matches = (leg: { node_id: string; channel_id: string }) =>
      leg.node_id === entry.leg.node_id && leg.channel_id === entry.leg.channel_id;
    const current = live.legs.find(matches);
    const previous = matchingPrior?.legs.find(({ leg }) => matches(leg));
    const last = entry.samples.at(-1);
    const after = last?.timeline_bucket?.latest_ts ?? last?.ts ?? from - 1;
    const replay = previous?.samples.filter(p => !p.timeline_bucket && p.ts > after && p.ts >= from && p.ts <= to) ?? [];
    const newer = replay.at(-1)?.ts ?? after;
    if (current?.node_online && current.sample.ts > newer && current.sample.ts >= from && current.sample.ts <= to) {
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
