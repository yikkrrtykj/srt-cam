import { useMemo, type ReactNode } from "react";
import { version as frontendVersion } from "../../package.json";
import { roleLabel } from "@/api";
import type { BondingGroupStatus, ChannelSample, FaultEvent, LegLiveView, SignalGroupLiveView } from "@/types";
import { currentAvailable, currentBitrate, currentRTT, directionAvailable, directionalRange, fieldFindings, selectedRangeCoverage, streamState, transportRange, type Range, type Tone } from "@/lib/broadcastTelemetry";
import { relayPercent, summarizeRelay } from "@/lib/relayDisposition";

const colors: Record<Tone, string> = { ok: "text-emerald-300", warn: "text-amber-300", bad: "text-red-400", unknown: "text-[#aab4c3]" };
const severityLabels: Record<Tone, string> = { ok: "Normal", warn: "Attention", bad: "Error", unknown: "Unknown" };
const numeric = new Intl.NumberFormat("en-US");
const timeFormatter = new Intl.DateTimeFormat("en-GB", {
  fractionalSecondDigits: 3,
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  day: "2-digit",
  month: "short",
});
const fixed = (n: number | null | undefined, decimals: number, unit: string) =>
  n == null || !Number.isFinite(n) ? "N/A" : `${n.toFixed(decimals)} ${unit}`;
export const count = (n: number | null | undefined) => n == null || !Number.isFinite(n) ? "N/A" : numeric.format(n);
export const rate = (n: number | null | undefined) => fixed(n, 2, "Mb/s");
const ms = (n: number | null | undefined) => fixed(n, 1, "ms");
const bytes = (n: number | null | undefined) => {
  if (n == null || !Number.isFinite(n)) return "N/A";
  if (n >= 1e9) return fixed(n / 1e9, 2, "GB");
  if (n >= 1e6) return fixed(n / 1e6, 2, "MB");
  if (n >= 1e3) return fixed(n / 1e3, 2, "KB");
  return count(n) + " B";
};
const time = (stamp?: number) => stamp == null || stamp <= 0 ? "N/A" : timeFormatter.format(stamp);
const positive = (n?: number) => n != null && n > 0 ? n : null;

function describeTransportCoverage(
  input: ReturnType<typeof transportRange>,
  output: ReturnType<typeof transportRange>,
  hasObservedMedia: boolean,
) {
  const tsPartial = hasObservedMedia && (input.partial || output.partial || input.observations === 0 || output.observations === 0);
  const noErrorsInObservedTS =
    (input.observations > 0 && input.partial && !input.errors) ||
    (output.observations > 0 && output.partial && !output.errors);
  return { tsPartial, noErrorsInObservedTS };
}

export function StreamOverview({ group, leg }: { group: SignalGroupLiveView; leg: LegLiveView }) {
  const input = streamState(group, leg, true);
  const output = streamState(group, leg, false);
  const inputAvailable = directionAvailable(leg, true);
  const fps = positive(leg.sample.video_fps);

  return <div aria-label="Stream Overview" className="flex flex-wrap gap-x-5 gap-y-2 text-xs tabular-nums">
    <OverviewValue label="Stream State"><span className={colors[input.tone]}>Input {input.label}</span><span className="text-[#7c8797]"> / </span><span className={colors[output.tone]}>Output {output.label}</span></OverviewValue>
    <OverviewValue label="Input Bitrate">{rate(currentBitrate(leg, true))}</OverviewValue>
    <OverviewValue label="Output Bitrate">{rate(currentBitrate(leg, false))}</OverviewValue>
    <OverviewValue label="Video Frame Rate">{fixed(inputAvailable ? fps : null, 2, "fps")}{inputAvailable && fps != null && <span className="ml-1 text-[#aab4c3]">估算</span>}</OverviewValue>
    <OverviewValue label="Route">{roleLabel(leg.role)} · {leg.node_name || leg.node_id}</OverviewValue>
    <OverviewValue label="Mode">{leg.sample.ingest_bonding?.enabled || leg.sample.egress_bonding?.enabled ? "SRT Bonding Relay" : "SRT Relay"}</OverviewValue>
  </div>;
}

function OverviewValue({ label, children }: { label: string; children: ReactNode }) {
  return <div><div className="text-[#aab4c3]">{label}</div><div className="mt-0.5 font-medium">{children}</div></div>;
}

function Section({ title, hint, scope, children, testId }: { title: string; hint?: string; scope?: string; children: ReactNode; testId?: string }) {
  return <section data-testid={testId} className="min-w-0 rounded-md border border-[#292e38] bg-[#111316]">
    <header className="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-1 border-b border-[#292e38] px-3 py-2">
      <div className="flex flex-wrap items-baseline gap-x-2"><h3 className="text-[13px] font-semibold text-[#edf1f6]">{title}</h3>{hint && <span className="text-xs text-[#aab4c3]">{hint}</span>}</div>
      {scope && <span className="text-xs text-[#aab4c3]">{scope}</span>}
    </header>
    {children}
  </section>;
}

type Row = { label: string; value: ReactNode; id?: string; tone?: Tone };
function Rows({ rows }: { rows: Row[] }) {
  return <dl className="px-3 text-xs leading-5 tabular-nums divide-y divide-[#222731]">
    {rows.map(({ label, value, id, tone }) => <div data-testid={id} key={label} className="grid grid-cols-[minmax(0,1fr)_minmax(0,auto)] gap-2 py-0.5">
      <dt className="text-[#bac4d1]">{label}</dt><dd className={`min-w-0 break-words text-right ${tone ? colors[tone] : "text-[#edf1f6]"}`}>{value}</dd>
    </div>)}
  </dl>;
}

function Counter({ value, denominator }: { value: number | null; denominator: number | null }) {
  return <span className="inline-flex flex-wrap justify-end gap-x-2">{count(value)}
    {value != null && <span className="text-[#aab4c3]">{denominator != null && denominator > 0 ? relayPercent(value, denominator) : "N/A"}</span>}
  </span>;
}

function LinkStats({ leg, input, data, sinceReset }: { leg: LegLiveView; input: boolean; data: ReturnType<typeof directionalRange>; sinceReset?: boolean }) {
  const s = leg.sample;
  const group = input ? s.ingest_bonding : s.egress_bonding;
  const fresh = directionAvailable(leg, input) && (input ? s.src_connected : s.dst_connected);
  const single = fresh && !group?.enabled;
  const bandwidth = positive(input ? s.src_link_bw_mbps : s.dst_max_bw_mbps);
  const counts = (value: number | null) => <Counter value={value} denominator={data.denominator} />;
  return <Section title={input ? "SRT Input" : "SRT Output"} hint={input ? "发送端 → VPS" : "VPS → 接收端"} testId={input ? "network-ingress" : "network-egress"}>
    <div className="px-3 pt-1 text-[11px] text-[#aab4c3]">Current</div>
    <Rows rows={[
      { label: input ? "Source Address" : "Destination Address", value: fresh ? (input ? s.src_peer_ip : s.dst_peer_ip) || "N/A" : "N/A" },
      { label: "RTT", value: ms(currentRTT(leg, input)) },
      { label: "Latency", value: ms(single ? positive(input ? s.src_tsbpd_ms : s.dst_tsbpd_ms) : null) },
      { label: input ? "Receive Buffer" : "Send Buffer", value: ms(single ? (input ? s.src_buf_ms : s.dst_buf_ms) ?? 0 : null) },
      { label: input ? "Link Bandwidth" : "Max Bandwidth", value: rate(single ? bandwidth : null) },
    ]} />
    <div className="border-t border-[#2a303b] px-3 pt-1 text-[11px] text-[#aab4c3]">{sinceReset ? "自清零累计 · SRT Protocol" : "Selected Range · SRT Protocol"}
      {data.observedSamples < data.totalSamples && <span className={colors.warn}> · 观测不全</span>}
    </div>
    <Rows rows={[
      { label: input ? "Received Packets" : "Sent Packets", value: count(data.packets) },
      { label: input ? "Received Unique Bytes" : "Sent Unique Bytes", value: bytes(data.bytes) },
      { label: "Lost Packets", value: counts(data.lost), tone: (data.lost ?? 0) > 0 ? "warn" : undefined },
      { label: input ? "Retransmitted Packets (RX)" : "Resent Packets", value: counts(data.retrans), tone: (data.retrans ?? 0) > 0 ? "warn" : undefined },
      { label: input ? "Skipped Packets" : "Dropped Packets", id: "srt-drop-value", value: counts(data.singleDropped), tone: (data.singleDropped ?? 0) > 0 ? "bad" : undefined },
      ...(input ? [{ label: "Late Packets", value: count(data.belated) }] : []),
      ...(!group?.enabled && data.groupDropped != null ? [{ label: "Historical Group Drops", value: count(data.groupDropped) }] : []),
      { label: "Reconnections", value: count(data.reconnects) },
    ]} />
  </Section>;
}

type Accounting = ReturnType<typeof summarizeRelay>;
const relayColors = { sent: "#5ba98b", failed: "#e1656b", queue: "#c1924b", flush: "#aaa175", shutdown: "#9165ac", closing: "#5e87ad" };

function RelayStats({ relay, relayBytes, leg, partial, sinceReset }: { relay: Accounting; relayBytes: Accounting; leg: LegLiveView; partial: boolean; sinceReset?: boolean }) {
  const s = leg.sample;
  const t = relay.totals;
  const available = relay.available;
  const bar = relay.state === "verified" && relayBytes.state !== "mismatch" && available != null && available > 0;
  const groups = [
    { key: "sent", label: "Forwarded (Local)", value: t.sent },
    { key: "failed", label: "Send Errors", value: t.failed },
    { key: "queue", label: "Queue Drops", value: relay.dropped },
    { key: "flush", label: "Reconnect Flush", value: t.flush },
    { key: "shutdown", label: "Shutdown Drops", value: t.shutdown },
    { key: "closing", label: "Pending", value: t.closing },
  ] as const;
  const classes: Row[] = [
    { label: "Waiting Drops", value: bar ? <Counter value={t.waiting} denominator={available}/> : count(t.waiting), tone: "warn", id: "relay-waiting" },
    { label: "Connected Drops", value: bar ? <Counter value={t.connected} denominator={available}/> : count(t.connected), tone: "bad", id: "relay-connected" },
    { label: "Unknown-state Drops", value: bar ? <Counter value={t.unknown} denominator={available}/> : count(t.unknown), tone: "warn", id: "relay-unknown" },
    { label: "Unclassified Drops", value: bar ? <Counter value={t.unclassified} denominator={available}/> : count(t.unclassified), tone: "warn", id: "relay-unclassified" },
  ].filter((_, i) => ([t.waiting, t.connected, t.unknown, t.unclassified][i] ?? 0) !== 0) as Row[];
  const fresh = currentAvailable(leg);
  const queue = fresh && s.queue_cap != null && s.queue_cap > 0;
  const forward = fresh ? s.engine_latency?.ingest_to_egress : undefined;
  const mismatch = relay.state === "mismatch" || relayBytes.state === "mismatch";
  const scope = partial
    ? (sinceReset ? "部分时段 · 自清零累计" : "部分时段 · Messages")
    : (sinceReset ? "自清零累计 · Messages" : "Selected Range · Messages");
  return <Section title="Relay Statistics" hint="本机媒体转发统计" scope={scope} testId="relay-disposition">
    <Rows rows={[{ label: "Received Messages", value: count(relay.received), id: "relay-received" }]} />
    {bar && <div data-testid="relay-bar" role="img" aria-label="Local relay disposition proportions" className="mx-3 my-1.5 flex h-2 overflow-hidden rounded-sm">
      {groups.map(({ key, value }) => value != null && value > 0 && <span key={key} style={{ width: (value / available) * 100 + "%", background: relayColors[key] }} />)}
    </div>}
    <Rows rows={groups.filter(x => !["flush", "shutdown"].includes(x.key) || (x.value ?? 0) > 0).flatMap(({ key, label, value }): Row[] => {
      const primary: Row = { label, id: "relay-" + key, value: bar ? <Counter value={value} denominator={available}/> : count(value),
        tone: (value ?? 0) > 0 && (key === "failed" || key === "shutdown") ? "bad" : undefined };
      return key === "queue" ? [primary, ...classes.map(x => ({ ...x, label: "↳ " + x.label }))] : [primary];
    })} />
    {mismatch && <p data-testid="relay-verdict" className="px-3 py-1 text-xs text-red-400">Accounting Mismatch</p>}
    <div className="border-t border-[#2a303b] px-3 pt-1 text-[11px] text-[#aab4c3]">Local Engine</div>
    <Rows rows={[
      { label: "Queue Level · Current", value: queue ? `${count(s.queue_depth ?? 0)} / ${count(s.queue_cap)}` : "N/A" },
      { label: "Peak Queue · Since Start", value: queue ? `${count(s.queue_peak ?? 0)} / ${count(s.queue_cap)}` : "N/A" },
      { label: "Forwarding P99 · Rolling Window", value: fixed(forward && forward.window_samples > 0 ? forward.p99_ms : null, 3, "ms") },
    ]} />
  </Section>;
}

function TransportStats({ leg, input, output, technical, hasObservedMedia }: { leg: LegLiveView; input: ReturnType<typeof transportRange>; output: ReturnType<typeof transportRange>; technical: boolean; hasObservedMedia?: boolean }) {
  const a = currentAvailable(leg) && leg.sample.src_connected ? leg.sample.ingest_ts : undefined;
  const b = currentAvailable(leg) && leg.sample.dst_connected ? leg.sample.egress_ts : undefined;
  const { tsPartial, noErrorsInObservedTS } = describeTransportCoverage(input, output, Boolean(technical && hasObservedMedia));
  const tsErrors = input.errors + output.errors;
  const rows = [
    ["TS Packets", input.sum("ts_packets"), output.sum("ts_packets")],
    ["Continuity Errors", input.sum("cc_errors"), output.sum("cc_errors")],
    ["Sync Errors", input.sum("sync_errors"), output.sum("sync_errors")],
    ["Transport Errors", input.sum("tei_errors"), output.sum("tei_errors")],
    ...(technical ? [
      ["Duplicate Packets", input.sum("duplicate_packets"), output.sum("duplicate_packets")],
      ["Discontinuity Indicators", input.sum("discontinuity_events"), output.sum("discontinuity_events")],
      ["Adaptation-only Packets", input.sum("adaptation_only_pkts"), output.sum("adaptation_only_pkts")],
      ["Null Packets", input.sum("null_packets"), output.sum("null_packets")],
      ["Non-TS Payloads", input.sum("non_ts_payloads"), output.sum("non_ts_payloads")],
      ["Partial TS Bytes", input.sum("partial_ts_bytes"), output.sum("partial_ts_bytes")],
    ] : []),
  ] as [string, number | null, number | null][];
  const tsLock = (s: typeof a) => s ? s.has_ts_lock ? "Locked" : "No Lock" : "N/A";
  return <Section title="MPEG-TS Statistics" scope="Selected Range · TS Packets" testId="mpeg-ts">
    {tsPartial && <p data-testid="ts-partial-data" className="px-3 pt-1.5 text-xs text-amber-300">
      Partial TS Data
      {!input.observations && " · Input MPEG-TS 暂无观测"}
      {!output.observations && " · Output MPEG-TS 暂无观测"}
      {noErrorsInObservedTS && " · MPEG-TS 已观测数据未见异常，部分时段缺少统计"}
    </p>}
    {technical && tsErrors > 0 && <p data-testid="ts-integrity-status" className="px-3 pt-1 text-xs text-red-400">
      Media Integrity Error · Input {count(input.errors)} / Output {count(output.errors)} TS errors
    </p>}
    <table className="workbench-table">
      <thead><tr><th scope="col">Metric</th>
        <th scope="col">Input{input.partial && input.observations > 0 && <span className={colors.warn}> · 部分</span>}</th>
        <th scope="col">Output{output.partial && output.observations > 0 && <span className={colors.warn}> · 部分</span>}</th>
      </tr></thead>
      <tbody>
        {rows.map(([label, left, right]) => <tr key={label}><th scope="row">{label}</th>
          <td data-testid={label === "Continuity Errors" ? "ingress-ts" : undefined} className={label.endsWith("Errors") && (left ?? 0) > 0 ? "text-red-400" : ""}>{count(left)}</td>
          <td data-testid={label === "Continuity Errors" ? "egress-ts" : undefined} className={label.endsWith("Errors") && (right ?? 0) > 0 ? "text-red-400" : ""}>{count(right)}</td></tr>)}
        <tr><th scope="row">Active PIDs · Current</th><td>{count(a?.active_pids)}</td><td>{count(b?.active_pids)}</td></tr>
        <tr><th scope="row">TS Lock · Current</th><td>{tsLock(a)}</td><td>{tsLock(b)}</td></tr>
      </tbody>
    </table>
  </Section>;
}

function BondingStats({ group, input, drops, available }: { group?: BondingGroupStatus; input: boolean; drops: number | null; available: boolean }) {
  if (!group?.enabled) return null;
  const live = available && group.valid;
  const g = group.native_group;
  const native = live && g?.supported && g.valid;
  return <div className="min-w-0">
    <p className="px-3 pt-1 text-[11px] text-[#aab4c3]">{input ? "Input" : "Output"} · Current</p>
    <Rows rows={[
      { label: "Bonding Mode", value: group.mode || "N/A" },
      { label: "Group State", value: available ? group.group_state || "N/A" : "N/A" },
      { label: "Group Bitrate", value: rate(native ? g.unique_mbps : null) },
      { label: "Group Unique Packets / Bytes · Latest Sample", value: native ? `${count(g.unique_pkts)} / ${bytes(g.unique_bytes)}` : "N/A" },
      { label: "Group Drops · Selected Range", value: count(drops), tone: (drops ?? 0) > 0 ? "bad" : undefined },
    ]} />
    {group.members?.length ? <table className="workbench-table">
      <thead><tr><th scope="col">Member Path</th>{group.members.map((m, i) => <th scope="col" key={String(m.socket_id) + "/" + m.token}>Path {i + 1}</th>)}</tr></thead>
      <tbody>{[
        { label: "State", value: (m: NonNullable<typeof group.members>[number]) => available ? m.status : "N/A" },
        { label: "Peer Endpoint", value: (m: NonNullable<typeof group.members>[number]) => available ? m.peer_ip || "N/A" : "N/A" },
        { label: "RTT", value: (m: NonNullable<typeof group.members>[number]) => ms(available && m.rtt_valid ? m.rtt_ms : null) },
        { label: "Bitrate", value: (m: NonNullable<typeof group.members>[number]) => rate(live && m.valid ? m.mbps : null) },
        ...(["lost", "retrans", "dropped"] as const).map((key, i) => ({
          label: ["Lost Packets", "Retransmissions", "Dropped Packets"][i],
          value: (m: NonNullable<typeof group.members>[number]) => count(live && m.valid ? m[key] : null),
        })),
      ].map(({ label, value }) => <tr key={label}><th scope="row">{label}</th>{group.members?.map(m => <td key={String(m.socket_id) + "/" + m.token}>{value(m)}</td>)}</tr>)}</tbody>
    </table> : null}
  </div>;
}

interface Props { group: SignalGroupLiveView; leg: LegLiveView; points: ChannelSample[]; relayPoints: ChannelSample[]; range?: Range; loadedRange?: Range; cadence?: number; events: FaultEvent[]; historical: boolean; technical: boolean; historyFailed: boolean; comparison?: boolean; sinceResetTs?: number; }

export function HistoryStatus({
  loadedRange,
  historyFailed,
  sinceResetTs,
  hasSamples = true,
}: Pick<Props, "loadedRange" | "historyFailed" | "sinceResetTs"> & { hasSamples?: boolean }) {
  const bounds = sinceResetTs != null && sinceResetTs > 0
    ? `自清零 · ${time(sinceResetTs * 1000)} – ${hasSamples && loadedRange && loadedRange.to > sinceResetTs ? time(loadedRange.to * 1000) : "等待新采样"}`
    : loadedRange ? `统计时段 · ${time(loadedRange.from * 1000)} – ${time(loadedRange.to * 1000)}` : "";
  return <span className="inline-flex flex-wrap items-baseline gap-x-3 gap-y-0.5 text-xs tabular-nums text-[#aab4c3]">
    {bounds && <span data-testid="selected-bounds">{bounds}</span>}
    {!bounds && !historyFailed && <span>等待历史统计</span>}
    {historyFailed && <strong data-testid="history-failed" className={colors.warn}>{bounds ? "历史读取失败 · 保留所示范围的上次成功数据" : "历史读取失败 · 无已保留数据"}</strong>}
  </span>;
}

export function BroadcastStatistics({ group, leg, points, relayPoints, range, loadedRange, cadence, events, historical, technical, historyFailed, comparison, sinceResetTs }: Props) {
  const input = useMemo(() => directionalRange(points, true), [points]);
  const output = useMemo(() => directionalRange(points, false), [points]);
  const a = useMemo(() => transportRange(points, true), [points]);
  const b = useMemo(() => transportRange(points, false), [points]);
  const relay = useMemo(() => summarizeRelay(relayPoints), [relayPoints]);
  const relayBytes = useMemo(() => summarizeRelay(relayPoints, true), [relayPoints]);
  const fresh = currentAvailable(leg);
  const evidenceRange = loadedRange ?? range;
  const sinceReset = sinceResetTs != null && sinceResetTs > 0;
  const coverage = useMemo(
    () => selectedRangeCoverage(evidenceRange, relay, input, output, cadence, historyFailed),
    [evidenceRange, relay, input, output, cadence, historyFailed],
  );
  const findings = useMemo(
    () => technical ? fieldFindings(group, leg, points, input, output, a, b, relay, relayBytes, historical, events, evidenceRange) : [],
    [technical, group, leg, points, input, output, a, b, relay, relayBytes, historical, events, evidenceRange],
  );
  const s = leg.sample;

  if (technical) {
    const hasObservedMedia = a.observations > 0 || b.observations > 0 || (relay.received ?? 0) > 0 || (input.packets ?? 0) > 0 || (output.packets ?? 0) > 0;
    const { tsPartial, noErrorsInObservedTS } = describeTransportCoverage(a, b, hasObservedMedia);
    const healthy = coverage.full && !tsPartial && hasObservedMedia && !findings.length;
    const idle = !historical && fresh && s.src_mbps === 0 && s.dst_mbps === 0;
    return <div className="grid min-w-0 gap-2 xl:grid-cols-2" data-testid="technical-diagnostics">
      <div className="min-w-0 xl:col-span-2">
        <Section title="Fault Diagnostics" scope={sinceReset ? "自清零累计" : historical ? "Selected Range" : "Current / Selected Range"} testId="fault-diagnostics">
          <div className="space-y-1 px-3 py-1.5 text-xs leading-relaxed">
            <div className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5">
              {healthy && <strong data-testid="full-health" className={colors.ok}>Observed media · No reported errors</strong>}
              {!findings.length && !healthy && <span className={colors.unknown}>{idle ? "No media at the observed points" :
                !coverage.hasData ? "Insufficient Telemetry" : "结论仅限已观测范围"}</span>}
              <HistoryStatus loadedRange={loadedRange} historyFailed={historyFailed} sinceResetTs={sinceResetTs} hasSamples={points.length > 0} />
            </div>
            {(coverage.edges || coverage.partial || tsPartial) && <p data-testid="partial-data" className={colors.warn}>
              {coverage.offset && !coverage.partial && !tsPartial ? "Boundary Offset" : "Partial Data"}
              {coverage.edges && <span data-testid="observed-edges"> · Observed Coverage {time(relay.from)} – {time(relay.to)}</span>}
              {coverage.partial && input.observedSamples < input.totalSamples && " · Input 观测不足"}
              {coverage.partial && output.observedSamples < output.totalSamples && " · Output 观测不足"}
              {tsPartial && !a.observations && " · Input MPEG-TS 暂无观测"}
              {tsPartial && !b.observations && " · Output MPEG-TS 暂无观测"}
              {noErrorsInObservedTS && " · MPEG-TS 已观测数据未见异常，部分时段缺少统计"}
            </p>}
            {findings.map(({ segment, name, tone, evidence, check, scope, first, last, timeSource, incidentId }) => <p key={[segment, name, scope, timeSource, incidentId].join("/")} className="break-words border-t border-[#252a33] pt-1 text-[#c7d0dd]">
              <strong className={colors[tone]}>{segment} · {name}</strong><span> · {severityLabels[tone]} ·{" "}
                {scope === "Current" ? "Current · " + time(s.sampled_at_ms || s.ts * 1000) : first != null ?
                  (timeSource === "incident" ? "Recorded incident" : timeSource === "legacy" ? "Legacy observation" : "Observed sample") +
                  " · " + time(first * 1000) + (last == null ? " · 无恢复记录" : last === first ? "" : " → " + time(last * 1000)) :
                  "Selected Range total"} · {evidence}</span> <span className="text-[#aab4c3]">{check}</span>
            </p>)}
          </div>
        </Section>
      </div>
      <TechnicalDetails leg={leg} relay={relay} relayBytes={relayBytes} />
      <TransportStats leg={leg} input={a} output={b} technical hasObservedMedia={hasObservedMedia} />
    </div>;
  }

  return <div className="broadcast-stats space-y-2" data-testid="broadcast-statistics">
    <div className={`broadcast-metrics grid min-w-0 gap-2 ${comparison ? "lg:grid-cols-2" : "lg:grid-cols-3"}`}>
      <LinkStats leg={leg} input data={input} sinceReset={sinceReset} />
      <LinkStats leg={leg} input={false} data={output} sinceReset={sinceReset} />
      <RelayStats leg={leg} relay={relay} relayBytes={relayBytes} partial={relay.state === "incomplete" || (coverage.edges && !coverage.offset)} sinceReset={sinceReset} />
      {comparison && <TransportStats leg={leg} input={a} output={b} technical={false} />}
    </div>
    {(s.ingest_bonding?.enabled || s.egress_bonding?.enabled) && <Section title="Bonding Statistics" scope="Native Group / Separate Member Paths" testId="bonding-statistics">
      <div className="grid min-w-0 gap-2 lg:grid-cols-2">
        <BondingStats group={s.ingest_bonding} input drops={input.groupDropped} available={fresh} />
        <BondingStats group={s.egress_bonding} input={false} drops={output.groupDropped} available={fresh} />
      </div>
    </Section>}
    <p className="px-1 text-xs text-[#aab4c3]">Remote playback must be verified at the decoder.</p>
  </div>;
}

function TechnicalDetails({ leg, relay, relayBytes }: { leg: LegLiveView; relay: Accounting; relayBytes: Accounting }) {
  const s = leg.sample;
  const host = leg.node_online && leg.host?.ts > 0 ? leg.host : undefined;
  const fresh = currentAvailable(leg);
  const latency = fresh ? s.engine_latency : undefined;
  return <>
    <Section title="Diagnostics" scope="Local Engine · Current">
      <Rows rows={[
        { label: "Product / Frontend Version", value: frontendVersion },
        { label: "Engine Version", value: s.engine_version || "N/A" }, { label: "Engine Instance ID", value: s.instance_id || "N/A" },
        { label: "Sample Time", value: time(s.sampled_at_ms) }, { label: "Fetch Time", value: time(s.fetched_at_ms) },
        { label: "Data Age", value: ms(s.stats_age_ms) },
        { label: "Sampling Status", value: [s.stats_status, s.ingest_stats?.status, s.egress_stats?.status].map(x => x ?? "N/A").join(" / ") },
        { label: "Protocol Counter Contract", value: count(s.protocol_counters_version) },
        { label: "VPS CPU", value: fixed(host?.cpu_percent, 1, "%") }, { label: "VPS Memory", value: fixed(host?.mem_percent, 1, "%") },
        { label: "UDP Receive Errors / Buffer Errors", value: `${count(host?.udp_in_errors)} / ${count(host?.udp_rcvbuf_errors)}` },
        { label: "UDP Send Errors", value: count(host?.udp_sndbuf_errors) },
        { label: "Input Socket Buffer Requested / Effective", value: fresh ? `${bytes(s.src_buf_req_bytes)} / ${bytes(s.src_buf_eff_bytes)}` : "N/A" },
        { label: "Output Socket Buffer Requested / Effective", value: fresh ? `${bytes(s.dst_buf_req_bytes)} / ${bytes(s.dst_buf_eff_bytes)}` : "N/A" },
        { label: "Buffer Capped", value: fresh && (s.src_buf_req_bytes || s.dst_buf_req_bytes) ? s.buf_capped ? "Yes" : "No" : "N/A" },
        { label: "In Flight · Messages / Bytes", value: fresh && s.app_conservation_known ? `${count(s.app_inflight_pkts ?? 0)} / ${bytes(s.app_inflight_bytes ?? 0)}` : "N/A" },
        { label: "Waiting in Queue · Bytes", value: bytes(fresh && s.app_conservation_known ? s.app_queue_pending_bytes ?? 0 : null) },
        { label: "Connections / Reconnections · Since Start (Input)", value: `${count(fresh ? s.connection_totals?.source_success : null)} / ${count(fresh ? s.connection_totals?.source_reconnect : null)}` },
        { label: "Connections / Reconnections · Since Start (Output)", value: `${count(fresh ? s.connection_totals?.destination_success : null)} / ${count(fresh ? s.connection_totals?.destination_reconnect : null)}` },
        { label: "Socket / Application Errors", value: fresh ? [s.last_connect_error, s.last_rx_error, s.last_send_error].filter(Boolean).join(" · ") || "N/A" : "N/A" },
      ]} />
    </Section>
    <Section title="Application Accounting" scope="Selected Range" testId="relay-accounting">
      <Rows rows={[
        { label: "Observed Coverage", id: "relay-coverage", value: relay.from != null && relay.to != null ? `${time(relay.from)} – ${time(relay.to)}` : "N/A" },
        { label: "Opening / Closing Messages", value: `${count(relay.beginning)} / ${count(relay.totals.closing)}` },
        { label: "Opening / Closing Bytes", value: `${count(relayBytes.beginning)} / ${count(relayBytes.totals.closing)}` },
        ...[[relay, "Messages"], [relayBytes, "Bytes"]].map(([data, label]) => {
          const x = data as Accounting;
          return { label: label + " · Opening + Received = Assigned", value: x.available == null ? "N/A" :
            `${count(x.beginning)} + ${count(x.received)} → ${Object.values(x.totals).map(count).join(" + ")} · ${x.state}` };
        }),
        { label: "Assignment Order", value: "Forwarded · Send Errors · Connected · Waiting · Unknown-state · Unclassified · Flush · Shutdown · Closing" },
        { label: "Instance Imbalance · Messages / Bytes", value: fresh && s.app_conservation_known ? `${count(s.app_pkt_imbalance ?? 0)} / ${count(s.app_byte_imbalance ?? 0)}` : "N/A" },
      ]} />
    </Section>
    <Section title="Local Forwarding Latency" scope="Rolling Window / Since Start">
      {(["queue_wait", "srt_send", "ingest_to_egress"] as const).map((key, i) => {
        const m = latency?.[key];
        return <div key={key}><p className="px-3 pt-1.5 text-xs font-medium text-[#edf1f6]">{["Queue Wait", "SRT Send", "Forwarding"][i]}</p>
          <Rows rows={[
            { label: "P50 / P95 / P99", value: m && m.window_samples > 0 ? `${ms(m.p50_ms)} / ${ms(m.p95_ms)} / ${ms(m.p99_ms)}` : "N/A" },
            { label: "Rolling Window Max", value: ms(m?.interval_max_ms) },
            { label: "Lifetime Max", value: ms(m?.lifetime_max_ms ?? m?.max_ms) },
            { label: "Sample Count · Window / Since Start", value: `${count(m?.window_samples)} / ${count(m?.samples_total)}` },
            { label: "Actual Rolling Window", value: ms(m?.window_ms) },
          ]} /></div>;
      })}
    </Section>
    <Section title="Raw SRT Counters" scope="Latest Sample · Local">
      <Rows rows={[
        { label: "Input · Packets / Lost / Retrans / Skipped / Late", value: fresh ? [s.src_packets, s.src_lost, s.src_retrans, s.src_dropped, s.src_belated].map(count).join(" / ") : "N/A" },
        { label: "Output · Packets / Lost / Resent / Dropped / NAK", value: fresh ? [s.dst_packets, s.dst_lost, s.dst_retrans, s.dst_dropped, s.dst_nak_count].map(count).join(" / ") : "N/A" },
        { label: "Reported Path Bitrate · Input / Output", value: fresh ? `${rate(s.ingest_path_mbps)} / ${rate(s.egress_path_mbps)}` : "N/A" },
      ]} />
    </Section>
  </>;
}
