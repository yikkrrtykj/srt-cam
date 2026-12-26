import { useEffect, useMemo, useState } from "react";
import { Check, Copy, Pencil, Plus, RefreshCw, Server, Terminal, Trash2 } from "lucide-react";
import { toast } from "sonner";
import type { AuditEntry, NodeLiveStatus, NodesConfigView, PeerNodeView } from "@/types";
import { api, auditActionText, formatDateTime, formatTime } from "@/api";
import { StatusBadge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { cn } from "@/lib/utils";
import { useCopyFeedback } from "@/lib/clipboard";

interface Props {
  nodes: NodeLiveStatus[];
  onNodesChanged: () => void;
}

const peerConfigCheck = "srt-camd check-config --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json";

export function NodesPage({ nodes, onNodesChanged }: Props) {
  const [audits, setAudits] = useState<AuditEntry[]>([]);
  const [nodesCfg, setNodesCfg] = useState<NodesConfigView | null>(null);
  const [loading, setLoading] = useState(false);
  const { copiedKey, copy: copyText } = useCopyFeedback(1600);

  // Edit local node dialog state
  const [localDialogOpen, setLocalDialogOpen] = useState(false);
  const [localName, setLocalName] = useState("");
  const [localRegion, setLocalRegion] = useState("");
  const [localIP, setLocalIP] = useState("");
  const [savingLocal, setSavingLocal] = useState(false);

  // Add / Edit peer server dialog state
  const [peerDialogOpen, setPeerDialogOpen] = useState(false);
  const [editingPeerId, setEditingPeerId] = useState<string | null>(null);
  const [peerNodeId, setPeerNodeId] = useState("");
  const [peerName, setPeerName] = useState("");
  const [peerRegion, setPeerRegion] = useState("");
  const [peerIP, setPeerIP] = useState("");
  const [peerURL, setPeerURL] = useState("");
  const [peerToken, setPeerToken] = useState("");
  const [savingPeer, setSavingPeer] = useState(false);

  async function loadAll() {
    setLoading(true);
    try {
      const [auditRes, cfgRes] = await Promise.all([api.auditLogs(), api.getNodesConfig()]);
      setAudits(auditRes.entries);
      setNodesCfg(cfgRes);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "加载服务器配置失败");
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void loadAll();
  }, []);

  function openEditLocal() {
    if (!nodesCfg) return;
    setLocalName(nodesCfg.local.display_name || nodesCfg.local.node_id);
    setLocalRegion(nodesCfg.local.region || "");
    setLocalIP(nodesCfg.local.public_ip || "");
    setLocalDialogOpen(true);
  }

  async function saveLocalNode() {
    setSavingLocal(true);
    try {
      const updated = await api.updateLocalNode({
        display_name: localName.trim(),
        region: localRegion.trim(),
        public_ip: localIP.trim(),
      });
      setNodesCfg(updated);
      setLocalDialogOpen(false);
      toast.success("本机服务器信息已更新");
      onNodesChanged();
      void loadAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "保存失败");
    } finally {
      setSavingLocal(false);
    }
  }

  function openAddPeer() {
    const usedIds = new Set<string>(nodes.map((n) => n.node_id));
    if (nodesCfg?.local.node_id) usedIds.add(nodesCfg.local.node_id);
    for (const p of nodesCfg?.peers ?? []) usedIds.add(p.node_id);
    let nextIdx = 2;
    while (usedIds.has(`vps-${nextIdx}`)) nextIdx++;
    setEditingPeerId(null);
    setPeerNodeId(`vps-${nextIdx}`);
    setPeerName(`VPS-${nextIdx} (备节点)`);
    setPeerRegion("");
    setPeerIP("");
    setPeerURL("");
    setPeerToken("");
    setPeerDialogOpen(true);
  }

  function openEditPeer(peer: PeerNodeView) {
    setEditingPeerId(peer.node_id);
    setPeerNodeId(peer.node_id);
    setPeerName(peer.display_name);
    setPeerRegion(peer.region);
    setPeerIP(peer.public_ip);
    setPeerURL(peer.api_url);
    setPeerToken("");
    setPeerDialogOpen(true);
  }

  async function savePeer() {
    setSavingPeer(true);
    try {
      const updated = await api.upsertPeerNode({
        node_id: peerNodeId.trim(),
        display_name: peerName.trim(),
        region: peerRegion.trim(),
        public_ip: peerIP.trim(),
        api_url: peerURL.trim(),
        api_token: peerToken.trim(),
      });
      setNodesCfg(updated);
      setPeerDialogOpen(false);
      toast.success(`已保存远端服务器 ${peerNodeId.trim()}`);
      onNodesChanged();
      void loadAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "添加服务器失败");
    } finally {
      setSavingPeer(false);
    }
  }

  async function removePeer(nodeId: string) {
    if (!window.confirm(`确认移除远端服务器 ${nodeId}？移除后将不再采集该节点遥测。`)) return;
    try {
      const updated = await api.deletePeerNode(nodeId);
      setNodesCfg(updated);
      toast.success(`已移除远端服务器 ${nodeId}`);
      onNodesChanged();
      void loadAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "移除失败");
    }
  }

  const localId = nodesCfg?.local.node_id;
  const peerById = useMemo(
    () => new Map((nodesCfg?.peers ?? []).map((p) => [p.node_id, p])),
    [nodesCfg?.peers],
  );

  return (
    <div className="mx-auto max-w-[1280px] p-4 lg:p-6 space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-[16px] font-semibold text-[#F1F3F6]">中转服务器与播控记录</h1>
          <p className="mt-0.5 text-[12px] text-[#8B94A5]">
            添加已运行的远端控制面，随后在通道配置中分配主备路由。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" onClick={openEditLocal} disabled={!nodesCfg}>
            <Pencil className="h-3.5 w-3.5" />
            编辑本机信息
          </Button>
          <Button variant="primary" size="sm" onClick={openAddPeer}>
            <Plus className="h-3.5 w-3.5" />
            添加服务器
          </Button>
        </div>
      </div>

      {/* Relay Servers Table */}
      <section className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden">
        <div className="flex items-center justify-between border-b border-[#1E222B] bg-[#14171C] px-4 py-2.5">
          <div className="flex items-center gap-2">
            <Server className="h-4 w-4 text-[#98A1B0]" />
            <h2 className="text-[13px] font-medium text-[#F1F3F6]">
              中转服务器 ({nodes.length})
            </h2>
          </div>
        </div>
        <div className="overflow-x-auto">
          <table className="w-full text-left text-[12px]">
            <thead className="border-b border-[#1E222B] text-[11px] text-[#757E8F]">
              <tr>
                <th className="px-4 py-2 font-medium">服务器</th>
                <th className="px-3 py-2 font-medium">机房 / 公网 IP</th>
                <th className="px-3 py-2 font-medium">状态</th>
                <th className="px-3 py-2 font-medium">CPU / 内存</th>
                <th className="px-3 py-2 font-medium">实时带宽 (收 / 发)</th>
                <th className="px-3 py-2 font-medium">系统 UDP 丢包</th>
                <th className="px-3 py-2 font-medium">最近刷新</th>
                <th className="px-4 py-2 font-medium text-right">操作</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#1A1E26]">
              {nodes.map((n) => {
                const isLocal = n.node_id === localId;
                const peerMeta = peerById.get(n.node_id);
                const rowCmdKey = `cmd-${n.node_id}`;
                return (
                  <tr key={n.node_id} className="hover:bg-white/[0.02]">
                    <td className="px-4 py-2.5">
                      <div className="flex items-center gap-1.5 font-medium text-[#F1F3F6]">
                        <span>{n.node_id}</span>
                        {isLocal && (
                          <span className="rounded border border-[#2A2F3A] bg-[#191C22] px-1.5 py-0.2 text-[10px] font-normal text-[#98A1B0]">
                            本机
                          </span>
                        )}
                      </div>
                      <div className="text-[11px] text-[#757E8F]">{n.display_name}</div>
                    </td>
                    <td className="tabular px-3 py-2.5">
                      <div className="text-[#D3D8E0]">{n.region || "-"}</div>
                      <div className="text-[11px] text-[#757E8F]">{n.public_ip || "-"}</div>
                    </td>
                    <td className="px-3 py-2.5">
                      <StatusBadge tone={n.online ? "ok" : "crit"} showDot>
                        {n.online ? "在线" : n.error || "离线"}
                      </StatusBadge>
                    </td>
                    <td className="tabular px-3 py-2.5 text-[#D3D8E0]">
                      {n.online ? `${n.host.cpu_percent.toFixed(1)}% / ${n.host.mem_percent.toFixed(1)}%` : "N/A"}
                    </td>
                    <td className="tabular px-3 py-2.5 text-[#D3D8E0]">
                      {n.online ? `${n.host.net_rx_mbps.toFixed(1)} / ${n.host.net_tx_mbps.toFixed(1)} Mb/s` : "N/A"}
                    </td>
                    <td className="tabular px-3 py-2.5">
                      {n.online ? (
                        <span
                          className={n.host.udp_rcvbuf_errors > 0 ? "text-[#F87171]" : "text-[#4ADE80]"}
                        >
                          {n.host.udp_rcvbuf_errors} / {n.host.udp_in_errors}
                        </span>
                      ) : (
                        <span className="text-[#8B94A5]">N/A</span>
                      )}
                    </td>
                    <td className="tabular px-3 py-2.5 text-[#8B94A5]">{formatTime(n.updated_at)}</td>
                    <td className="px-4 py-2.5 text-right whitespace-nowrap">
                      {isLocal ? (
                        <Button variant="ghost" size="xs" onClick={openEditLocal}>
                          编辑
                        </Button>
                      ) : peerMeta ? (
                        <div className="inline-flex items-center gap-1">
                          <Button
                            variant="outline"
                            size="xs"
                            onClick={() =>
                              void copyText(
                                rowCmdKey,
                                "配置核验命令",
                                peerConfigCheck
                              )
                            }
                          >
                            {copiedKey === rowCmdKey ? (
                              <Check className="h-3 w-3 text-[#4ADE80]" />
                            ) : (
                              <Terminal className="h-3 w-3" />
                            )}
                            核验命令
                          </Button>
                          <Button variant="ghost" size="xs" onClick={() => openEditPeer(peerMeta)}>
                            编辑
                          </Button>
                          <Button
                            variant="ghost"
                            size="xs"
                            className="text-[#F87171] hover:text-[#FCA5A5]"
                            onClick={() => void removePeer(peerMeta.node_id)}
                          >
                            <Trash2 className="h-3 w-3" />
                          </Button>
                        </div>
                      ) : null}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>

      {/* Broadcast Operation Audit Logs */}
      <section className="rounded-lg border border-[#232730] bg-[#111316] overflow-hidden">
        <div className="flex items-center justify-between border-b border-[#1E222B] bg-[#14171C] px-4 py-2.5">
          <h2 className="text-[13px] font-medium text-[#F1F3F6]">
            播控操作记录 ({audits.length})
          </h2>
          <Button variant="ghost" size="xs" onClick={() => void loadAll()} disabled={loading}>
            <RefreshCw className={cn("h-3 w-3", loading && "animate-spin")} />
            刷新
          </Button>
        </div>
        {audits.length === 0 ? (
          <div className="px-4 py-6 text-center text-[12px] text-[#6B7485]">暂无操作记录</div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-[12px]">
              <thead className="border-b border-[#1E222B] text-[11px] text-[#757E8F]">
                <tr>
                  <th className="px-4 py-2 font-medium">时间</th>
                  <th className="px-3 py-2 font-medium">操作员</th>
                  <th className="px-3 py-2 font-medium">服务器</th>
                  <th className="px-3 py-2 font-medium">操作类型</th>
                  <th className="px-3 py-2 font-medium">目标</th>
                  <th className="px-4 py-2 font-medium">说明</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[#1A1E26]">
                {audits.map((a) => (
                  <tr key={a.id} className="hover:bg-white/[0.02]">
                    <td className="tabular px-4 py-2 text-[#C8CFD9] whitespace-nowrap">
                      {formatDateTime(a.ts)}
                    </td>
                    <td className="px-3 py-2 text-[#D3D8E0] whitespace-nowrap">{a.username}</td>
                    <td className="tabular px-3 py-2 text-[#98A1B0] whitespace-nowrap">
                      {a.node_id}
                    </td>
                    <td className="px-3 py-2">
                      <StatusBadge tone="idle">{auditActionText(a.action)}</StatusBadge>
                    </td>
                    <td className="tabular px-3 py-2 text-[#C8CFD9] whitespace-nowrap">
                      {a.target}
                    </td>
                    <td className="px-4 py-2 text-[#D3D8E0]">{a.detail}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {/* Dialog: Edit Local Node */}
      <Dialog open={localDialogOpen} onOpenChange={(open) => { if (!savingLocal) setLocalDialogOpen(open); }}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>编辑本机服务器信息 ({localId})</DialogTitle>
            <DialogDescription>
              填写公网 IP 后，通道配置和监看页面将自动生成对应推流/拉流地址。
            </DialogDescription>
          </DialogHeader>
          <div className="mt-4 space-y-3">
            <div className="space-y-1">
              <label className="text-[12px] text-[#98A1B0]">显示名称</label>
              <Input
                value={localName}
                onChange={(e) => setLocalName(e.target.value)}
                placeholder="例如：VPS-1 (洛杉矶主节点)"
              />
            </div>
            <div className="space-y-1">
              <label className="text-[12px] text-[#98A1B0]">所在机房 / 区域</label>
              <Input
                value={localRegion}
                onChange={(e) => setLocalRegion(e.target.value)}
                placeholder="例如：LosAngeles / Singapore / HongKong"
              />
            </div>
            <div className="space-y-1">
              <label className="text-[12px] text-[#98A1B0]">公网 IP</label>
              <Input
                className="tabular"
                value={localIP}
                onChange={(e) => setLocalIP(e.target.value)}
                placeholder="例如：198.51.100.11"
              />
            </div>
          </div>
          <div className="mt-5 flex justify-end gap-2">
            <Button variant="ghost" onClick={() => setLocalDialogOpen(false)} disabled={savingLocal}>
              取消
            </Button>
            <Button variant="primary" onClick={saveLocalNode} disabled={savingLocal}>
              {savingLocal ? "保存中..." : "保存"}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      {/* Dialog: Add / Edit Remote Peer Server */}
      <Dialog open={peerDialogOpen} onOpenChange={(open) => { if (!savingPeer) setPeerDialogOpen(open); }}>
        <DialogContent className="max-w-[580px]">
          <DialogHeader>
            <DialogTitle>{editingPeerId ? `编辑服务器 (${editingPeerId})` : "添加中转服务器"}</DialogTitle>
            <DialogDescription>
              填入远端节点标识、管理地址及该节点的 Cluster Token。公网管理地址使用 HTTPS。
            </DialogDescription>
          </DialogHeader>

          <div className="mt-4 space-y-3">
            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1">
                <label className="text-[12px] text-[#98A1B0]">服务器标识</label>
                <Input
                  className="tabular"
                  value={peerNodeId}
                  disabled={!!editingPeerId}
                  onChange={(e) => setPeerNodeId(e.target.value)}
                  placeholder="例如：vps-2"
                />
              </div>
              <div className="space-y-1">
                <label className="text-[12px] text-[#98A1B0]">显示名称</label>
                <Input
                  value={peerName}
                  onChange={(e) => setPeerName(e.target.value)}
                  placeholder="例如：香港备节点"
                />
              </div>
            </div>

            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1">
                <label className="text-[12px] text-[#98A1B0]">机房 / 区域</label>
                <Input
                  value={peerRegion}
                  onChange={(e) => setPeerRegion(e.target.value)}
                  placeholder="例如：HongKong"
                />
              </div>
              <div className="space-y-1">
                <label className="text-[12px] text-[#98A1B0]">公网 IP</label>
                <Input
                  className="tabular"
                  value={peerIP}
                  onChange={(e) => setPeerIP(e.target.value)}
                  placeholder="例如：198.51.100.12"
                />
              </div>
            </div>

            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1">
                <label className="text-[12px] text-[#98A1B0]">远端控制面地址</label>
                <Input
                  className="tabular"
                  value={peerURL}
                  onChange={(e) => setPeerURL(e.target.value)}
                  placeholder="https://vps2.example.com"
                />
              </div>
              <div className="space-y-1">
                <label className="text-[12px] text-[#98A1B0]">
                  远端 Cluster Token
                </label>
                <Input
                  type="password"
                  className="tabular"
                  value={peerToken}
                  onChange={(e) => setPeerToken(e.target.value)}
                  placeholder={editingPeerId ? "留空保留现有令牌" : "输入远端令牌"}
                />
              </div>
            </div>

            {/* Live Copyable One-Click Install Command for the New VPS */}
            <div className="rounded-md border border-[#232730] bg-[#0B0D10] overflow-hidden">
              <div className="flex items-center justify-between border-b border-[#1B1F27] bg-[#13161B] px-3 py-1.5">
                <span className="inline-flex items-center gap-1.5 text-[11.5px] font-medium text-[#D3D8E0]">
                  <Terminal className="h-3.5 w-3.5 text-[#8B94A5]" />
                  VPS 配置核验
                </span>
                <Button
                  variant="secondary"
                  size="xs"
                  onClick={() => void copyText("modal-cmd", "配置核验命令", peerConfigCheck)}
                >
                  {copiedKey === "modal-cmd" ? (
                    <Check className="h-3 w-3 text-[#4ADE80]" />
                  ) : (
                    <Copy className="h-3 w-3" />
                  )}
                  {copiedKey === "modal-cmd" ? "已复制" : "复制命令"}
                </Button>
              </div>
              <pre className="p-3 font-mono text-[11px] leading-relaxed text-[#B8C0CE] whitespace-pre-wrap break-all select-all m-0">
                {peerConfigCheck}
              </pre>
            </div>
          </div>

          <div className="mt-5 flex justify-end gap-2">
            <Button variant="ghost" onClick={() => setPeerDialogOpen(false)} disabled={savingPeer}>
              取消
            </Button>
            <Button
              variant="primary"
              onClick={savePeer}
              disabled={savingPeer || !peerNodeId.trim() || !peerURL.trim()}
            >
              {savingPeer ? "保存中..." : "保存服务器"}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </div>
  );
}
