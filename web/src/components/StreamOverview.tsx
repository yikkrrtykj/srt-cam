import type { ReactNode } from "react";
import { roleLabel } from "@/api";
import type { LegLiveView, SignalGroupLiveView } from "@/types";
import { currentBitrate, directionAvailable, streamState, type Tone } from "@/lib/broadcastTelemetry";

const colors: Record<Tone, string> = {
  ok: "text-emerald-300",
  warn: "text-amber-300",
  bad: "text-red-400",
  unknown: "text-[#aab4c3]",
};

function fixed(n: number | null | undefined, decimals: number, unit: string) {
  return n == null || !Number.isFinite(n) ? "N/A" : `${n.toFixed(decimals)} ${unit}`;
}

export function StreamOverview({ group, leg }: { group: SignalGroupLiveView; leg: LegLiveView }) {
  const input = streamState(group, leg, true);
  const output = streamState(group, leg, false);
  const inputAvailable = directionAvailable(leg, true);
  const fps = leg.sample.video_fps != null && leg.sample.video_fps > 0 ? leg.sample.video_fps : null;

  return (
    <div aria-label="Stream Overview" className="flex flex-wrap gap-x-5 gap-y-2 text-xs tabular-nums">
      <OverviewValue label="Stream State">
        <span className={colors[input.tone]}>Input {input.label}</span>
        <span className="text-[#7c8797]"> / </span>
        <span className={colors[output.tone]}>Output {output.label}</span>
      </OverviewValue>
      <OverviewValue label="Input Bitrate">{fixed(currentBitrate(leg, true), 2, "Mb/s")}</OverviewValue>
      <OverviewValue label="Output Bitrate">{fixed(currentBitrate(leg, false), 2, "Mb/s")}</OverviewValue>
      <OverviewValue label="Video Frame Rate">
        {fixed(inputAvailable ? fps : null, 2, "fps")}
        {inputAvailable && fps != null && <span className="ml-1 text-[#aab4c3]">估算</span>}
      </OverviewValue>
      <OverviewValue label="Route">{roleLabel(leg.role)} · {leg.node_name || leg.node_id}</OverviewValue>
      <OverviewValue label="Mode">
        {leg.sample.ingest_bonding?.enabled || leg.sample.egress_bonding?.enabled ? "SRT Bonding Relay" : "SRT Relay"}
      </OverviewValue>
    </div>
  );
}

function OverviewValue({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <div className="text-[#aab4c3]">{label}</div>
      <div className="mt-0.5 font-medium">{children}</div>
    </div>
  );
}
