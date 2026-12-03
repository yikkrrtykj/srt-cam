import type { ChannelSample, EngineLatencySample, LatencyMetricSample, LegLiveView, TSContinuitySample } from "@/types";
import { faultLayerLabel } from "@/api";
import { MetricInfo } from "@/components/RelayDispositionCard";
import { relayPercent } from "@/lib/relayDisposition";

const frame = "min-w-0 rounded-lg border border-[#282c35] bg-[#111316] p-3";
const count = (value: number) => value.toLocaleString("en-US");
const ms = (value?: number) => value == null || !Number.isFinite(value) ? "N/A" : value.toFixed(0) + " ms";

function Continuity({ points, ingress }: { points: ChannelSample[]; ingress: boolean }) {
  const side = ingress ? "ingest_ts" : "egress_ts";
  const samples = points.flatMap((s) => {
    const metrics = s.timeline_bucket ? s.timeline_bucket[side] : s[side];
    return metrics ? [metrics] : [];
  });
  const latest = points.at(-1)?.[side];
  const sum = (key: keyof Omit<TSContinuitySample, "active_pids" | "has_ts_lock">) => samples.reduce((n, s) => {
    const v = s[key];
    return n + (typeof v === "number" ? v : 0);
  }, 0);
  const errors = sum("cc_errors") > 0 || sum("sync_errors") > 0 || sum("tei_errors") > 0;
  const hadTS = Boolean(latest?.has_ts_lock && samples.length && sum("ts_packets") > 0);
  const details = [
    ["ts_packets", "TS 包"], ["cc_errors", "连续性错误"], ["sync_errors", "格式同步错误"],
    ["tei_errors", "传输错误标记"], ["duplicate_packets", "重复媒体包"],
    ["discontinuity_events", "不连续标记"], ["adaptation_only_pkts", "仅适配字段包"],
    ["null_packets", "空 TS 包"], ["non_ts_payloads", "非 TS 数据"], ["partial_ts_bytes", "不完整 TS 字节"],
  ] as const;
  return (
    <div className="mt-2 border-t border-[#232730] pt-1.5 text-[11px]" data-testid={ingress ? "ingress-ts" : "egress-ts"}>
      <span className="text-[#a4afbf]">{ingress ? "入站媒体连续性" : "发送前媒体连续性"} · </span>
      <span className={errors ? "text-[#f87171]" : "text-[#d2d8e1]"}>{errors ? "检测到异常" : hadTS ? "未发现异常" : "暂无有效 TS 观测"}</span>{" "}
      <MetricInfo label="媒体连续性">TS 连续性反映观测点的媒体结构。CC 错误用于排查，实际丢帧和解码画面由接收端确认。</MetricInfo>
      {errors && <p className="mt-1 text-[#a4afbf]">连续性错误 {count(sum("cc_errors"))} · 格式同步错误 {count(sum("sync_errors"))} · 传输错误标记 {count(sum("tei_errors"))}</p>}
      {!!samples.length && <details className="mt-1 text-[#a4afbf]">
        <summary className="cursor-pointer">TS 详细统计</summary>
        <dl className="mt-1 grid grid-cols-2 gap-x-2 gap-y-1">
          {details.map(([key, label]) => (
            <div key={key} className="tabular flex min-w-0 flex-wrap justify-between gap-x-1" title={key}>
              <dt>{label}</dt><dd>{count(sum(key))}</dd>
            </div>
          ))}
          <div className="tabular flex flex-wrap justify-between gap-x-1"><dt>活跃 PID 数量</dt><dd>{latest?.active_pids ?? "N/A"}</dd></div>
          <div className="flex flex-wrap justify-between gap-x-1"><dt>TS 格式识别状态</dt><dd>{latest ? latest.has_ts_lock ? "已识别" : "暂未识别" : "N/A"}</dd></div>
        </dl>
      </details>}
    </div>
  );
}

type Status = { label: string; cls: string };

export function srtDropCount(sample: ChannelSample, ingress: boolean): number | null {
  if (!sample.has_native_stats && !sample.timeline_bucket?.native_samples) return null;
  const group = ingress ? sample.ingest_bonding : sample.egress_bonding;
  if (group?.enabled) return group.native_group.group_drop_pkts ?? null;
  const leg = ingress ? sample.ingest_stats : sample.egress_stats;
  const drops = ingress ? sample.src_dropped : sample.dst_dropped;
  return leg?.status === "ok" || drops > 0 ? drops : null;
}

export function NetworkDiagnostics({ samples, live, scope, sourceStatus, destinationStatus }: {
  samples: ChannelSample[];
  live: LegLiveView;
  scope: string;
  sourceStatus: Status;
  destinationStatus: Status;
}) {
  const s = live.sample;
  const fresh = live.node_online && !s.stats_stale && (s.stats_status ? s.stats_status === "ok" : s.has_native_stats);
  const points = (samples.length ? samples : fresh ? [s] : []).filter((p) => p.has_native_stats);
  const fault = s.fault_summary && !["HEALTHY", "IDLE_EXPECTED_OFF"].includes(s.fault_code);
  return (
    <div className="space-y-2">
      {fault && <div className={frame + " text-[11.5px] text-[#c9d2df]"}>
        <span className="mr-2 font-semibold text-[#e4e9f1]">{fresh ? faultLayerLabel(s.fault_layer) || "来源待确认" : "数据状态"}</span>
        {s.fault_summary}
      </div>}
      <div className="grid min-w-0 gap-2 lg:grid-cols-2">
        {[true, false].map((ingress) => {
          const status = ingress ? sourceStatus : destinationStatus;
          const lost = points.reduce((n, p) => n + (ingress ? p.src_lost : p.dst_lost), 0);
          const retransmitted = points.reduce((n, p) => n + (ingress ? p.src_retrans : p.dst_retrans), 0);
          const drops = points.map((p) => srtDropCount(p, ingress));
          const dropped = drops.length && drops.every((n): n is number => n !== null) ? drops.reduce((a, b) => a + b, 0) : null;
          const late = points.reduce((n, p) => n + (p.src_belated ?? 0), 0);
          const singleObserved = points.length > 0 && points.every((p) =>
            (ingress ? p.ingest_stats?.status : p.egress_stats?.status) === "ok" &&
            !(ingress ? p.ingest_bonding : p.egress_bonding)?.enabled);
          const comparable = singleObserved && points.length === (samples.length || 1) && points.every((p) =>
            p.protocol_counters_version === 1 &&
            (!p.timeline_bucket || p.timeline_bucket.native_samples === p.timeline_bucket.samples));
          const denominator = points.reduce((n, p) => n + (ingress ? (p.src_protocol_packets ?? 0) + p.src_lost : p.dst_protocol_packets ?? 0), 0);
          const measured = (n: number) => singleObserved ? count(n) : "N/A";
          const percentage = (n: number) => comparable && denominator > 0 ? relayPercent(n, denominator) : "N/A";
          const rtt = ingress ? s.src_rtt_ms : s.dst_rtt_ms;
          const rate = ingress ? s.src_mbps : s.dst_mbps;
          return <section key={String(ingress)} className={frame} data-testid={ingress ? "network-ingress" : "network-egress"}>
            <header className="flex flex-wrap items-center justify-between gap-1 text-[12px]">
              <h3 className="font-semibold text-[#e4e9f1]">{ingress ? "推流端 → VPS" : "VPS → 拉流端"}</h3>
              <span className={status.cls}>{status.label}</span>
            </header>
            <p className="mt-1 text-[11px] text-[#a4afbf]">
              当前 · {ingress ? "入站码率" : "出站码率"} {fresh ? rate.toFixed(2) + " Mb/s" : "N/A"} · RTT {ms(fresh && rtt > 0 ? rtt : undefined)}
            </p>
            <dl className="tabular mt-1 grid grid-cols-2 gap-x-2 gap-y-1 text-[11px] text-[#d2d8e1]">
              <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-1"><dt>{ingress ? "检测丢包" : "出站检测丢包"}</dt><dd>{measured(lost)} <small className="text-[#a4afbf]">({percentage(lost)})</small></dd></div>
              <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-1"><dt>{ingress ? "重传接收" : "重传发送"}</dt><dd>{measured(retransmitted)} <small className="text-[#a4afbf]">({percentage(retransmitted)})</small></dd></div>
              <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-1"><dt>{ingress ? "SRT 接收丢弃" : "SRT 发送丢弃"}</dt><dd data-testid="srt-drop-value" className={dropped != null && dropped > 0 ? "text-[#f87171]" : ""}>{dropped == null ? "N/A" : count(dropped)}</dd></div>
              {ingress && <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-1"><dt>迟到包</dt><dd>{measured(late)}</dd></div>}
            </dl>
            <div className="mt-1 text-[10px] text-[#a4afbf]">{scope}{" "}
              <MetricInfo label="检测丢包与重传">丢包、重传、丢弃是各自的协议事件。普通 SRT 显示同区间的检测计数。Bonding 仅显示可用的组级丢弃，成员路径数据见高级统计。</MetricInfo>
            </div>
            <div className="mt-1 text-[11px] text-[#a4afbf]">
              {ingress ? <>SRT 接收延迟设置 {ms(fresh && s.src_tsbpd_ms > 0 ? s.src_tsbpd_ms : undefined)} · 当前接收缓存时长 {ms(fresh ? s.src_buf_ms : undefined)} · 建议延迟参考 {ms(fresh && rtt > 0 ? rtt * 4 : undefined)}{" "}
                <MetricInfo label="建议延迟参考">4×RTT 是延迟配置的经验参考，实际恢复能力随链路变化。</MetricInfo></>
                : <>当前发送缓存 {ms(fresh ? s.dst_buf_ms : undefined)} · 实际收流待接收端确认{" "}
                <MetricInfo label="接收端实际收流">VPS 可观察本机发送及 SRT 协议反馈。远端解码画面由接收端确认。</MetricInfo></>}
            </div>
            <Continuity points={points} ingress={ingress} />
          </section>;
        })}
      </div>
    </div>
  );
}

function LatencyMetric({ label, metric }: { label: string; metric: LatencyMetricSample }) {
  const n = (value?: number | null) => metric.window_samples > 0 && typeof value === "number" && Number.isFinite(value)
    ? value.toFixed(2) + " ms" : "N/A";
  const maximum = metric.lifetime_max_ms ?? metric.max_ms;
  return <div className="mt-1.5 text-[11px] text-[#a4afbf]">
    <div className="flex flex-wrap gap-x-2"><span>{label}</span>
      <span className="tabular">{metric.window_ms != null ? (metric.window_ms / 1000).toFixed(1) + " 秒窗口" : "窗口时长 N/A"} · {count(metric.window_samples)} 个样本</span>
      <MetricInfo label={label + "百分位"}>例如 P99 表示这个窗口约 99% 的样本耗时不超过该值。</MetricInfo>
    </div>
    <dl className="tabular mt-1 grid grid-cols-2 gap-x-2 gap-y-1 sm:grid-cols-4">
      {[["P50", metric.p50_ms], ["P95", metric.p95_ms], ["P99", metric.p99_ms], ["窗口最大值", metric.interval_max_ms]].map(([key, value]) => (
        <div key={key}><dt>{key}</dt><dd className="text-[#e4e9f1]">{n(typeof value === "number" ? value : undefined)}</dd></div>
      ))}
    </dl>
    <div className="mt-1">启动以来最大值 · {typeof maximum === "number" && metric.samples_total > 0 ? maximum.toFixed(2) + " ms" : "N/A"}</div>
  </div>;
}

export function EngineLatencyCard({ telemetry }: { telemetry?: EngineLatencySample }) {
  return <section className={frame} data-testid="engine-latency">
    <h3 className="text-[12px] font-semibold text-[#e4e9f1]">VPS 内部转发耗时</h3>
    {telemetry ? <>
      <LatencyMetric label="本机转发总耗时" metric={telemetry.ingest_to_egress} />
      <details className="mt-2 text-[11px] text-[#a4afbf]"><summary className="cursor-pointer">排队与发送接口耗时</summary>
        <LatencyMetric label="排队耗时" metric={telemetry.queue_wait} />
        <LatencyMetric label="SRT 发送接口耗时" metric={telemetry.srt_send} />
      </details>
    </> : <p className="mt-1 text-[11px] text-[#a4afbf]">N/A</p>}
  </section>;
}
