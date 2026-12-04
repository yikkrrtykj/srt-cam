import { useState, type ReactNode } from "react";
import { formatBytes, formatDateTime } from "@/api";
import { relayRows, relayPercent, summarizeRelay } from "@/lib/relayDisposition";
import type { ChannelSample, LegLiveView } from "@/types";

const labels = {
  verified: "收发数据校验通过",
  mismatch: "收发数据存在差异",
  incomplete: "区间数据不完整",
  unavailable: "暂无有效数据",
  unsupported: "当前引擎版本不支持",
};

export function MetricInfo({ label, children }: { label: string; children: ReactNode }) {
  return (
    <details className="relative inline-block shrink-0 align-middle">
      <summary aria-label={label + "说明"} className="cursor-pointer list-none rounded-full border border-[#343b48] px-1.5 text-[10px] text-[#9da8b9] focus-visible:outline focus-visible:outline-[#7baacc]">?</summary>
      <div className="absolute z-10 right-0 top-5 w-[min(15rem,72vw)] rounded border border-[#343b48] bg-[#181c22] p-2 text-[11px] leading-relaxed text-[#d3d9e3] shadow-lg">{children}</div>
    </details>
  );
}

export function RelayDispositionCard({ samples, live, label, selected }: {
  samples: ChannelSample[];
  live: LegLiveView;
  label: string;
  selected?: { from: number; to: number };
}) {
  const [bytes, setBytes] = useState(false);
  const { state, totals, beginning, received, available, assigned, from, to } = summarizeRelay(samples, bytes);
  const partial = selected != null && from != null && to != null &&
    (from > selected.from * 1000 || to < selected.to * 1000);
  const showBar = state === "verified" && available != null && available > 0;
  const showFormula = state === "verified" && available != null && received != null && beginning != null;
  const display = (n: number | null) => n == null ? "N/A" : n.toLocaleString("en-US");
  const s = live.sample;
  const fresh = live.node_online && !s.stats_stale && (s.stats_status ? s.stats_status === "ok" : s.has_native_stats);
  const processCheck = fresh && s.app_conservation_known
    ? s.app_conservation_ok ? "收发数据校验通过" : "收发数据存在差异"
    : fresh ? "当前引擎版本不支持" : "暂无有效数据";

  return (
    <section data-testid="relay-disposition" className="min-w-0 rounded-lg border border-[#282c35] bg-[#111316] p-3 sm:p-4">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-1">
        <h3 className="text-[13px] font-semibold text-[#e4e9f1]">VPS 中转去向</h3>
        <span className="text-[11px] text-[#9da8b9]" data-testid="relay-range">{label}</span>
      </div>
      <div className="text-[11px] text-[#9da8b9]">{bytes ? "收到的媒体字节数" : "收到的媒体消息总数"}</div>
      <div className="tabular break-all text-lg font-semibold text-[#e4e9f1]" data-testid="relay-received">{display(received)}</div>
      {state === "verified" && available === 0 && <div className="text-[11px] text-[#9da8b9]">暂无媒体数据</div>}
      {beginning != null && beginning > 0 && (
        <div className="tabular mb-1 text-[11px] text-[#9da8b9]">区间开始时积压 {display(beginning)} · 可分配总量 {display(available)}</div>
      )}
      {showBar && (
        <div data-testid="relay-bar" role="img" aria-label="区间媒体中转去向比例"
          className="my-2 flex h-2 overflow-hidden rounded-sm bg-[#303642]">
          {relayRows.map((row) => {
            const n = totals[row.key];
            return n != null && n > 0 ? (
              <span key={row.key} style={{ backgroundColor: row.color, width: (n / available) * 100 + "%" }} />
            ) : null;
          })}
        </div>
      )}
      <dl className="divide-y divide-[#232730] text-[11.5px]">
        {relayRows.map((row) => {
          const n = totals[row.key];
          if ((n == null || n === 0) && !["sent", "failed", "unclassified"].includes(row.key)) return null;
          const accent = (n ?? 0) > 0 && ["failed", "connected", "waiting", "flush"].includes(row.key);
          return (
            <div key={row.key} data-testid={"relay-" + row.key} className="grid grid-cols-[minmax(0,1fr)_minmax(0,auto)] items-baseline gap-2 py-1">
              <dt className="min-w-0 text-[#c1cad8]">
                <span className="mr-1.5 inline-block h-1.5 w-1.5 rounded-full align-middle" style={{ backgroundColor: row.color }} />
                {row.label} {"detail" in row && <MetricInfo label={row.label}>{row.detail}</MetricInfo>}
              </dt>
              <dd className="tabular flex max-w-full flex-wrap items-baseline justify-end gap-x-1 text-right">
                <span className="break-all" style={{ color: accent ? row.color : "#e4e9f1" }}>{display(n)}</span>
                {showBar && n != null && <span className="text-[10px] text-[#8f99a9]">{relayPercent(n, available)}</span>}
              </dd>
            </div>
          );
        })}
      </dl>
      <div className="mt-2 border-t border-[#282c35] pt-2 text-[11px] leading-relaxed">
        {showFormula && (
          <div className="tabular break-words text-[#c1cad8]" data-testid="relay-formula">
            {display(available)} = {relayRows.map(({ key }) => totals[key] ?? 0).filter((n) => n > 0).map(display).join(" + ") || display(assigned)}
          </div>
        )}
        <span data-testid="relay-verdict" className={state === "mismatch" ? "text-[#f87171]" : state === "verified" ? "text-[#83ad94]" : "text-[#9da8b9]"}>
          {partial && state === "verified" ? "已覆盖区间" : "区间"} · {labels[state]}
        </span>
        {from != null && to != null && (
          <div data-testid="relay-coverage" className="tabular text-[#9da8b9]">
            {partial && <span className="mr-2 text-[#d5b978]">所选范围仅部分覆盖</span>}
            实际采样边界 {formatDateTime(from / 1000)} – {formatDateTime(to / 1000)}
          </div>
        )}
      </div>
      <div className="mt-2 flex flex-wrap gap-x-3 gap-y-1 text-[11px] text-[#aeb8c7]" data-testid="relay-queue">
        <span>当前队列（快照）· {fresh && s.queue_cap != null ? (s.queue_depth ?? 0) + "/" + s.queue_cap : "N/A"}</span>
        <span>队列峰值（启动以来）· {fresh && s.queue_cap != null ? s.queue_peak ?? 0 : "N/A"}</span>
      </div>
      <details className="mt-2 text-[11px] text-[#aeb8c7]">
        <summary className="cursor-pointer">高级详情</summary>
        <div className="mt-1 flex flex-wrap items-baseline gap-x-2">
          <button type="button" onClick={() => setBytes(!bytes)} className="rounded border border-[#343b48] px-2 py-0.5 focus-visible:outline" aria-pressed={bytes}>
            {bytes ? "显示消息数" : "显示字节数"}
          </button>
          {bytes && received != null && <span>收到流量 {formatBytes(received)}</span>}
        </div>
        <div className="mt-1 flex flex-wrap gap-x-3">
          <span>在途消息 · {fresh && s.app_conservation_known ? s.app_inflight_pkts ?? 0 : "N/A"}</span>
          <span>队列等待字节 · {fresh && s.app_conservation_known ? formatBytes(s.app_queue_pending_bytes ?? 0) : "N/A"}</span>
          <span>在途字节 · {fresh && s.app_conservation_known ? formatBytes(s.app_inflight_bytes ?? 0) : "N/A"}</span>
          <span>引擎实例 ID · {s.instance_id || "N/A"}</span>
          <span>进程累计 · {processCheck}</span>
          {fresh && s.app_conservation_known && !s.app_conservation_ok &&
            <span>差异 · {s.app_pkt_imbalance ?? "N/A"} 消息 / {s.app_byte_imbalance ?? "N/A"} 字节</span>}
        </div>
      </details>
    </section>
  );
}
