import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { LogOut, Pencil, Radio } from "lucide-react";
import { Toaster, toast } from "sonner";
import type { AuthStatus, OverviewResponse } from "@/types";
import { api } from "@/api";
import { LoginPage } from "@/pages/LoginPage";
import { MonitorPage } from "@/pages/MonitorPage";
import { wallGroupStatus, wallRouteTelemetry, wallRoutes } from "@/components/WallDualTelemetry";
const EventSheetPage = lazy(() => import("@/pages/EventSheetPage").then((m) => ({ default: m.EventSheetPage })));
const AlertsPage = lazy(() => import("@/pages/AlertsPage").then((m) => ({ default: m.AlertsPage })));
const NodesPage = lazy(() => import("@/pages/NodesPage").then((m) => ({ default: m.NodesPage })));
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { TallyDot } from "@/components/ui/badge";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { cn } from "@/lib/utils";

type NavTab = "monitor" | "sheet" | "alerts" | "nodes";

function safeDecode(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

function parseHash(): { tab: NavTab; groupId: string; openDiagnosis: boolean } {
  const hash = window.location.hash.replace(/^#\/?/, "");
  if (hash.startsWith("timeline/")) {
    return {
      tab: "monitor",
      groupId: safeDecode(hash.slice("timeline/".length)),
      openDiagnosis: true,
    };
  }
  if (hash === "timeline") return { tab: "monitor", groupId: "", openDiagnosis: true };
  if (hash === "sheet") return { tab: "sheet", groupId: "", openDiagnosis: false };
  if (hash === "alerts") return { tab: "alerts", groupId: "", openDiagnosis: false };
  if (hash === "nodes") return { tab: "nodes", groupId: "", openDiagnosis: false };
  return { tab: "monitor", groupId: "", openDiagnosis: false };
}

interface BootData {
  auth?: AuthStatus;
  overview?: OverviewResponse;
}

function readBootData(): BootData | null {
  try {
    const el = document.getElementById("__srt_cam_boot__");
    if (!el || !el.textContent) return null;
    const parsed = JSON.parse(el.textContent) as BootData;
    el.remove();
    return parsed;
  } catch {
    return null;
  }
}

const INITIAL_BOOT = readBootData();

export function App() {
  const initial = parseHash();
  const [auth, setAuth] = useState<AuthStatus | null>(() => INITIAL_BOOT?.auth ?? null);
  const [authError, setAuthError] = useState("");
  const [overview, setOverview] = useState<OverviewResponse | null>(
    () => INITIAL_BOOT?.overview ?? null
  );
  const [sseLive, setSseLive] = useState(false);
  const [liveUnavailable, setLiveUnavailable] = useState(false);
  const [sseEpoch, setSseEpoch] = useState(0);
  const [tab, setTab] = useState<NavTab>(initial.tab);
  const [selectedGroupId, setSelectedGroupId] = useState<string>(initial.groupId);
  const [monitorSubTab, setMonitorSubTab] = useState<"realtime" | "diagnosis">(
    initial.openDiagnosis ? "diagnosis" : "realtime"
  );
  const [deepLinkSeq, setDeepLinkSeq] = useState(() => (initial.openDiagnosis ? 1 : 0));
  const [cleanView, setCleanView] = useState(false);
  const [wallFullscreen, setWallFullscreen] = useState(false);

  // Quick project & site names popover state
  const [sitePopoverOpen, setSitePopoverOpen] = useState(false);
  const [editEventName, setEditEventName] = useState("");
  const [editVenue, setEditVenue] = useState("");
  const [editHub, setEditHub] = useState("");
  const [savingSites, setSavingSites] = useState(false);

  const overviewLoadedRef = useRef(Boolean(INITIAL_BOOT?.overview));

  const loadBootstrap = useCallback(async () => {
    setAuthError("");
    try {
      const st = await api.authStatus();
      setAuth(st);
    } catch (err) {
      setAuthError(err instanceof Error ? err.message : "无法连接播控服务");
    }
  }, []);

  const loadOverview = useCallback(async (reviveSse = false) => {
    try {
      const ov = await api.overview();
      overviewLoadedRef.current = true;
      setOverview(ov);
      setLiveUnavailable(false);
      if (reviveSse) setSseEpoch((n) => n + 1);
    } catch {
      // handled via SSE/auth
    }
  }, []);

  useEffect(() => {
    let active = true;
    if (!INITIAL_BOOT?.auth) {
      api.authStatus().then((st) => {
        if (active) {
          setAuth(st);
          setAuthError("");
        }
      }).catch((err) => {
        if (active) setAuthError(err instanceof Error ? err.message : "无法连接播控服务");
      });
      // Speculatively fetch overview in parallel when not hydrated via server bootstrap
      api.overview().then((ov) => {
        if (active) {
          overviewLoadedRef.current = true;
          setOverview(ov);
        }
      }).catch(() => {
        // Expected 401 before login; ignored until authenticated
      });
    }
    const onHash = () => {
      const parsed = parseHash();
      setTab(parsed.tab);
      if (parsed.groupId) setSelectedGroupId(parsed.groupId);
      if (parsed.openDiagnosis) {
        setMonitorSubTab("diagnosis");
        setDeepLinkSeq((n) => n + 1);
      }
    };
    window.addEventListener("hashchange", onHash);
    return () => {
      active = false;
      window.removeEventListener("hashchange", onHash);
    };
  }, []);

  useEffect(() => {
    function onFsChange() {
      if (!document.fullscreenElement) {
        setWallFullscreen(false);
      }
    }
    function onKeyDown(e: KeyboardEvent) {
      if (e.key === "Escape" && wallFullscreen) {
        setWallFullscreen(false);
      }
    }
    document.addEventListener("fullscreenchange", onFsChange);
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("fullscreenchange", onFsChange);
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [wallFullscreen]);

  async function toggleWallFullscreen(next?: boolean) {
    const target = typeof next === "boolean" ? next : !wallFullscreen;
    setWallFullscreen(target);
    try {
      if (target && !document.fullscreenElement) {
        await document.documentElement.requestFullscreen();
      } else if (!target && document.fullscreenElement) {
        await document.exitFullscreen();
      }
    } catch {
      // Keep clean TV viewport mode even if browser blocks native Fullscreen API
    }
  }

  useEffect(() => {
    if (!auth?.authenticated) return;
    if (!overviewLoadedRef.current) {
      void loadOverview();
    }

    let disposed = false;
    let staleTimer: number | undefined;
    let retryTimer: number | undefined;
    let retryDelayMs = 2000;
    let es: EventSource | null = null;
    let probingAuth = false;

    const markPending = () => {
      if (staleTimer !== undefined) window.clearTimeout(staleTimer);
      staleTimer = window.setTimeout(() => {
        if (!disposed) setLiveUnavailable(true);
      }, 12000);
    };

    const scheduleReconnect = () => {
      if (disposed || retryTimer !== undefined) return;
      const delay = retryDelayMs;
      retryDelayMs = Math.min(15000, Math.round(retryDelayMs * 1.8));
      retryTimer = window.setTimeout(() => {
        retryTimer = undefined;
        connect();
      }, delay);
    };

    const probeAuthAndReconnect = () => {
      if (disposed || probingAuth) return;
      probingAuth = true;
      api.authStatus()
        .then((st) => {
          if (disposed) return;
          if (st.auth_enabled && !st.authenticated) {
            setAuth(st);
            return;
          }
          scheduleReconnect();
        })
        .catch(() => {
          if (!disposed) scheduleReconnect();
        })
        .finally(() => {
          probingAuth = false;
        });
    };

    const connect = () => {
      if (disposed) return;
      if (es) {
        es.close();
        es = null;
      }
      markPending();
      const source = new EventSource("/api/v1/stream", { withCredentials: true });
      es = source;
      source.addEventListener("overview", (ev) => {
        if (disposed || es !== source) return;
        try {
          const parsed = JSON.parse((ev as MessageEvent).data) as OverviewResponse;
          overviewLoadedRef.current = true;
          retryDelayMs = 2000;
          setOverview(parsed);
          setSseLive(true);
          setLiveUnavailable(false);
          markPending();
        } catch {
          // ignore
        }
      });
      source.onerror = () => {
        if (disposed || es !== source) return;
        setSseLive(false);
        if (source.readyState === EventSource.CLOSED) {
          source.close();
          es = null;
          setLiveUnavailable(true);
          probeAuthAndReconnect();
        }
      };
    };

    const reviveIfStale = () => {
      if (disposed || document.hidden) return;
      if (!es || es.readyState === EventSource.CLOSED) {
        if (retryTimer !== undefined) {
          window.clearTimeout(retryTimer);
          retryTimer = undefined;
        }
        retryDelayMs = 2000;
        connect();
      }
    };

    connect();
    window.addEventListener("online", reviveIfStale);
    document.addEventListener("visibilitychange", reviveIfStale);
    return () => {
      disposed = true;
      window.removeEventListener("online", reviveIfStale);
      document.removeEventListener("visibilitychange", reviveIfStale);
      if (es) es.close();
      if (staleTimer !== undefined) window.clearTimeout(staleTimer);
      if (retryTimer !== undefined) window.clearTimeout(retryTimer);
      setLiveUnavailable(false);
      setSseLive(false);
    };
  }, [auth?.authenticated, loadOverview, sseEpoch]);

  function navigate(nextTab: NavTab) {
    setCleanView(false);
    if (nextTab !== "monitor" && wallFullscreen) {
      void toggleWallFullscreen(false);
    }
    setTab(nextTab);
    window.location.hash = `#/${nextTab}`;
  }

  function openSiteQuickEdit(open: boolean) {
    setSitePopoverOpen(open);
    if (open && overview) {
      setEditEventName(overview.event_name || "");
      setEditVenue(overview.sites.venue || "");
      setEditHub(overview.sites.hub || "");
    }
  }

  async function saveQuickSites() {
    setSavingSites(true);
    try {
      const sheet = await api.getEventSheet();
      await api.saveEventSheet({
        ...sheet,
        event_name: editEventName.trim() || sheet.event_name,
        sites: {
          venue: editVenue.trim(),
          hub: editHub.trim(),
        },
      });
      setSitePopoverOpen(false);
      toast.success("项目与站点名称已更新");
      void loadOverview();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "保存失败");
    } finally {
      setSavingSites(false);
    }
  }

  async function handleLogout() {
    await api.logout();
    overviewLoadedRef.current = false;
    setOverview(null);
    setAuth((prev) => (prev ? { ...prev, authenticated: false, username: "" } : prev));
  }

  const alertCount = useMemo(() => {
    if (!overview) return 0;
    const highRttMs = overview.high_rtt_ms && overview.high_rtt_ms > 0 ? overview.high_rtt_ms : 250;
    return overview.groups.filter((g) => {
      if (!g.enabled) return false;
      const routes = wallRoutes(g);
      const primary = routes && wallRouteTelemetry(routes.primary, g, liveUnavailable, highRttMs);
      const backup = routes && wallRouteTelemetry(routes.backup, g, liveUnavailable, highRttMs);
      const single = !routes && (g.legs.find((l) => l.node_online && l.sample.src_mbps >= 0.1) ?? g.legs[0]);
      const readings = primary && backup ? [primary, backup] : single ?
        [wallRouteTelemetry(single, g, liveUnavailable, highRttMs)] : [];
      const st = wallGroupStatus(g, readings[0], readings[1]);
      return st.tone === "warn" || st.tone === "crit";
    }).length;
  }, [overview, liveUnavailable]);

  if (!auth) {
    return (
      <main className="min-h-screen flex items-center justify-center bg-[#0A0B0D] p-6 text-[12.5px] text-[#7C8596]">
        {authError ? (
          <div className="max-w-sm space-y-3 rounded-lg border border-[#2C3240] bg-[#111316] p-5 text-center">
            <div className="text-[13.5px] font-medium text-[#F1F3F6]">连接播控服务失败</div>
            <div className="text-[12px] text-[#98A1B0] break-words">{authError}</div>
            <Button variant="secondary" size="sm" onClick={() => void loadBootstrap()}>
              重试连接
            </Button>
          </div>
        ) : (
          "正在连接播控服务..."
        )}
      </main>
    );
  }

  if (auth.auth_enabled && !auth.authenticated) {
    return (
      <LoginPage
        nodeName={auth.display_name}
        onLoggedIn={(username) => setAuth({ ...auth, authenticated: true, username })}
      />
    );
  }

  const isTvWallMode = wallFullscreen && tab === "monitor";
  const isFixedMonitorViewport = tab === "monitor" && !cleanView;
  const hideTopHeader = cleanView || isTvWallMode;

  return (
    <TooltipProvider delayDuration={150}>
      <div
        className={cn(
          "flex flex-col bg-[#0A0B0D] text-[#F1F3F6]",
          isFixedMonitorViewport ? "h-screen overflow-hidden" : "min-h-screen"
        )}
      >
        {/* Thin 48px Hardware Top Navigation Bar (Hidden in TV Wall Fullscreen & Evidence Clean Mode) */}
        {!hideTopHeader && (
          <header className="sticky top-0 z-40 flex min-h-12 shrink-0 flex-wrap items-center justify-between gap-x-2 border-b border-[#1E222B] bg-[#111316] px-2 sm:flex-nowrap sm:px-4">
            {/* Left: Brand + 4 Clean Underline Nav Tabs */}
            <div className="flex min-w-0 flex-wrap items-center gap-2 sm:h-12 sm:flex-nowrap sm:gap-7">
              <button
                type="button"
                onClick={() => navigate("monitor")}
                className="flex items-center gap-2 text-[#F1F3F6] cursor-pointer"
              >
                <span className="flex h-6 w-6 items-center justify-center rounded border border-[#2C3240] bg-[#181B22]">
                  <Radio className="h-3.5 w-3.5 text-[#E6E9EF]" />
                </span>
                <span className="text-[13.5px] font-semibold tracking-wide">SRT-CAM</span>
              </button>

              <nav className="flex min-h-9 items-center gap-3 sm:h-full sm:gap-6" aria-label="主导航">
                {(
                  [
                    { id: "monitor", label: "信号监看", badge: alertCount },
                    { id: "sheet", label: "通道配置", badge: 0 },
                    { id: "alerts", label: "告警设置", badge: 0 },
                    { id: "nodes", label: "服务器", badge: 0 },
                  ] as const
                ).map((item) => (
                  <button
                    key={item.id}
                    type="button"
                    onClick={() => navigate(item.id)}
                    className={cn(
                      "relative h-full inline-flex items-center gap-1.5 text-[12.5px] font-medium transition-colors cursor-pointer",
                      tab === item.id
                        ? "text-[#F1F3F6] after:absolute after:inset-x-0 after:bottom-0 after:h-[2px] after:bg-[#F1F3F6]"
                        : "text-[#8B94A5] hover:text-[#D7DCE4]"
                    )}
                  >
                    {item.label}
                    {item.badge > 0 && (
                      <span className="tabular rounded bg-[#463315] px-1.5 py-0.2 text-[10px] font-medium text-[#FBBF24]">
                        {item.badge}
                      </span>
                    )}
                  </button>
                ))}
              </nav>
            </div>

            {/* Right: Editable Project/Sites Pill + Live SSE Dot + Logout */}
            <div className="flex min-w-0 items-center gap-2.5">
              {overview?.demo_mode && (
                <span className="rounded border border-[#2C3240] bg-[#181B22] px-2 py-0.5 text-[11px] text-[#98A1B0]">
                  演示模式
                </span>
              )}

              {overview && (
                <Popover open={sitePopoverOpen} onOpenChange={openSiteQuickEdit}>
                  <PopoverTrigger asChild>
                    <button
                      type="button"
                      className="group inline-flex items-center gap-2 rounded-md border border-[#232730] bg-[#16181D] px-2.5 py-1 text-[12px] text-[#D7DCE4] transition-colors hover:border-[#363D4C] hover:text-white cursor-pointer"
                    >
                      <span className="max-w-[180px] truncate">
                        {overview.event_name || "默认项目"}
                      </span>
                      <Pencil className="h-3 w-3 text-[#656E7E] group-hover:text-[#CBD2DE]" />
                      <span className="h-3 w-px bg-[#282D38]" />
                      <span className="inline-flex items-center gap-1.5 text-[11.5px]">
                        <TallyDot tone={sseLive ? "ok" : "warn"} className="h-1.5 w-1.5" />
                        <span className={sseLive ? "text-[#4ADE80]" : "text-[#FBBF24]"}>
                          {sseLive ? "Live" : "重连"}
                        </span>
                      </span>
                    </button>
                  </PopoverTrigger>
                  <PopoverContent align="end" className="w-[320px] space-y-3">
                    <div>
                      <div className="text-[13px] font-medium text-[#F1F3F6]">
                        自定义项目与站点名称
                      </div>
                      <div className="text-[11.5px] text-[#7C8596] mt-0.5">
                        修改后实时同步到播控台与飞书告警卡片
                      </div>
                    </div>
                    <div className="space-y-2.5">
                      <div className="space-y-1">
                        <label className="text-[11.5px] text-[#98A1B0]">项目 / 场次名称</label>
                        <Input
                          value={editEventName}
                          onChange={(e) => setEditEventName(e.target.value)}
                          placeholder="例如：赛事直播回传"
                        />
                      </div>
                      <div className="space-y-1">
                        <label className="text-[11.5px] text-[#98A1B0]">站点 A（现场端）</label>
                        <Input
                          value={editVenue}
                          onChange={(e) => setEditVenue(e.target.value)}
                          placeholder="例如：前方现场"
                        />
                      </div>
                      <div className="space-y-1">
                        <label className="text-[11.5px] text-[#98A1B0]">站点 B（制作中心端）</label>
                        <Input
                          value={editHub}
                          onChange={(e) => setEditHub(e.target.value)}
                          placeholder="例如：演播室"
                        />
                      </div>
                    </div>
                    <div className="flex justify-end gap-2 pt-1">
                      <Button
                        variant="ghost"
                        size="xs"
                        onClick={() => setSitePopoverOpen(false)}
                        disabled={savingSites}
                      >
                        取消
                      </Button>
                      <Button
                        variant="primary"
                        size="xs"
                        onClick={saveQuickSites}
                        disabled={savingSites}
                      >
                        {savingSites ? "保存中..." : "保存"}
                      </Button>
                    </div>
                  </PopoverContent>
                </Popover>
              )}

              {auth.auth_enabled && (
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Button
                      variant="ghost"
                      size="icon"
                      className="h-8 w-8"
                      onClick={handleLogout}
                      aria-label="退出登录"
                    >
                      <LogOut className="h-3.5 w-3.5" />
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent>退出登录 ({auth.username})</TooltipContent>
                </Tooltip>
              )}
            </div>
          </header>
        )}

        {/* Main Workspace */}
        <main className={cn("flex-1 min-h-0", isFixedMonitorViewport && "flex flex-col overflow-hidden")}>
          {!overview ? (
            <div className="p-6 text-[12.5px] text-[#7C8596]">正在连接中转服务器...</div>
          ) : tab === "monitor" ? (
            <MonitorPage
              overview={overview}
              liveUnavailable={liveUnavailable}
              selectedGroupId={selectedGroupId}
              onSelectGroupId={setSelectedGroupId}
              initialSubTab={monitorSubTab}
              deepLinkSeq={deepLinkSeq}
              cleanView={cleanView}
              onToggleCleanView={setCleanView}
              wallFullscreen={wallFullscreen}
              onToggleWallFullscreen={(next) => void toggleWallFullscreen(next)}
              onRefresh={() => void loadOverview(true)}
            />
          ) : (
            <Suspense fallback={<div className="p-6 text-[12.5px] text-[#7C8596]">正在加载页面...</div>}>
              {tab === "sheet" ? (
                <EventSheetPage nodes={overview.nodes} onSaved={() => void loadOverview()} />
              ) : tab === "alerts" ? (
                <AlertsPage overview={overview} onRefreshOverview={() => void loadOverview()} />
              ) : (
                <NodesPage nodes={overview.nodes} onNodesChanged={() => void loadOverview()} />
              )}
            </Suspense>
          )}
        </main>
      </div>

      <Toaster
        theme="dark"
        position="bottom-right"
        toastOptions={{
          classNames: {
            toast: "!bg-[#161920] !border-[#2C3240] !text-[#F1F3F6] !text-[12.5px]",
            description: "!text-[#98A1B0]",
          },
        }}
      />
    </TooltipProvider>
  );
}
