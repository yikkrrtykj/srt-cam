import { useEffect, useRef, useState } from "react";
import type { LegLiveView } from "@/types";
import { cn } from "@/lib/utils";

interface Props {
  leg: LegLiveView;
  label: string;
  variant?: "mini" | "hero" | "wall";
  liveUnavailable?: boolean;
  className?: string;
}

// Cap concurrent thumbnail fetches at 2 so browser HTTP/1.1 (6 connections/host)
// always retains spare slots for SSE, overview, timeline charts, and controls.
const MAX_CONCURRENT_THUMBS = 2;
let activeThumbFetches = 0;
const thumbQueue: Array<() => void> = [];

interface SharedThumbEntry {
  url: string | null;
  fetchedAt: number;
  failures: number;
  ctrl: AbortController | null;
  inFlight: Promise<{ url: string | null; status: number } | null> | null;
  refs: number;
  listeners: Set<(state: { url: string | null; stale: boolean }) => void>;
}

const sharedThumbs = new Map<string, SharedThumbEntry>();

function getOrCreateEntry(key: string): SharedThumbEntry {
  let entry = sharedThumbs.get(key);
  if (!entry) {
    entry = { url: null, fetchedAt: 0, failures: 0, ctrl: null, inFlight: null, refs: 0, listeners: new Set() };
    sharedThumbs.set(key, entry);
  }
  return entry;
}

function notifyEntry(entry: SharedThumbEntry, stale: boolean) {
  const payload = { url: entry.url, stale };
  entry.listeners.forEach((fn) => fn(payload));
}

function acquireThumbSlot(signal: AbortSignal): Promise<boolean> {
  if (signal.aborted) return Promise.resolve(false);
  if (activeThumbFetches < MAX_CONCURRENT_THUMBS) {
    activeThumbFetches++;
    return Promise.resolve(true);
  }
  return new Promise<boolean>((resolve) => {
    const onReady = () => {
      signal.removeEventListener("abort", onAbort);
      if (signal.aborted) {
        resolve(false);
        return;
      }
      activeThumbFetches++;
      resolve(true);
    };
    const onAbort = () => {
      const idx = thumbQueue.indexOf(onReady);
      if (idx >= 0) thumbQueue.splice(idx, 1);
      resolve(false);
    };
    signal.addEventListener("abort", onAbort, { once: true });
    thumbQueue.push(onReady);
  });
}

function releaseThumbSlot() {
  activeThumbFetches = Math.max(0, activeThumbFetches - 1);
  while (activeThumbFetches < MAX_CONCURRENT_THUMBS && thumbQueue.length > 0) {
    const next = thumbQueue.shift();
    if (next) next();
  }
}

export function RouteThumbnail({ leg, label, variant = "mini", liveUnavailable = false, className }: Props) {
  const [imgSrc, setImgSrc] = useState<string | null>(null);
  const [stale, setStale] = useState(false);
  const fetchGenRef = useRef(0);

  const s = leg.sample;
  const flowing =
    !liveUnavailable &&
    leg.node_online &&
    s.fault_code !== "STREAM_STOPPED" &&
    s.src_connected &&
    s.src_mbps >= 0.1;

  useEffect(() => {
    const key = `${leg.node_id}\0${leg.channel_id}`;
    if (!flowing) {
      setImgSrc(null);
      setStale(false);
      return;
    }

    const entry = getOrCreateEntry(key);
    entry.refs++;
    const listener = (next: { url: string | null; stale: boolean }) => {
      setImgSrc(next.url);
      setStale(next.stale);
    };
    entry.listeners.add(listener);
    if (entry.url) {
      setImgSrc(entry.url);
      setStale(entry.failures >= 3);
    }

    let active = true;
    let nextTimer: number | null = null;
    let seq = 0;

    async function loadOnce(allowFastRetry: boolean) {
      if (!active) return;
      if (document.hidden) {
        nextTimer = window.setTimeout(() => void loadOnce(false), 5000);
        return;
      }

      const ageMs = Date.now() - entry.fetchedAt;
      if (entry.url && ageMs < 4000) {
        setImgSrc(entry.url);
        setStale(entry.failures >= 3);
        nextTimer = window.setTimeout(() => void loadOnce(false), Math.max(500, 5000 - ageMs));
        return;
      }

      if (entry.inFlight) {
        const res = await entry.inFlight;
        if (!active) return;
        const delayMs = res?.status === 204 && s.encrypted ? 30000 : res?.status === 204 && allowFastRetry ? 2000 : 5000;
        nextTimer = window.setTimeout(() => void loadOnce(false), delayMs);
        return;
      }

      const gen = ++fetchGenRef.current;
      const ctrl = new AbortController();
      entry.ctrl = ctrl;
      let acquired = false;
      let delayMs = 5000;

      const task = (async (): Promise<{ url: string | null; status: number } | null> => {
        try {
          acquired = await acquireThumbSlot(ctrl.signal);
          if (!acquired || ctrl.signal.aborted) return null;

          const url = `/api/v1/channels/${encodeURIComponent(leg.node_id)}/${encodeURIComponent(
            leg.channel_id
          )}/thumbnail?label=${encodeURIComponent(label)}&t=${seq++}`;
          const res = await fetch(url, {
            credentials: "same-origin",
            cache: "no-store",
            signal: ctrl.signal,
          });
          if (ctrl.signal.aborted) return null;

          if (res.status === 204) {
            if (entry.url) {
              URL.revokeObjectURL(entry.url);
              entry.url = null;
            }
            entry.fetchedAt = Date.now();
            entry.failures = 0;
            notifyEntry(entry, false);
            return { url: null, status: 204 };
          }
          if (!res.ok) {
            entry.failures++;
            if (entry.failures >= 3 && entry.url) {
              URL.revokeObjectURL(entry.url);
              entry.url = null;
            }
            notifyEntry(entry, entry.failures >= 3);
            return { url: entry.url, status: res.status };
          }
          const blob = await res.blob();
          if (ctrl.signal.aborted || entry.refs === 0 || blob.size === 0) return null;
          const objURL = URL.createObjectURL(blob);
          const prevUrl = entry.url;
          entry.url = objURL;
          entry.fetchedAt = Date.now();
          entry.failures = 0;
          notifyEntry(entry, false);
          if (prevUrl && prevUrl !== objURL) URL.revokeObjectURL(prevUrl);
          return { url: objURL, status: 200 };
        } catch {
          if (!ctrl.signal.aborted) {
            entry.failures++;
            if (entry.failures >= 3 && entry.url) {
              URL.revokeObjectURL(entry.url);
              entry.url = null;
            }
            notifyEntry(entry, entry.failures >= 3);
          }
          return null;
        } finally {
          if (acquired) releaseThumbSlot();
          if (entry.ctrl === ctrl) {
            entry.inFlight = null;
            entry.ctrl = null;
          }
        }
      })();

      entry.inFlight = task;
      const result = await task;
      if (!active || gen !== fetchGenRef.current) return;
      if (result?.status === 204) {
        if (s.encrypted) {
          delayMs = 30000;
        } else if (allowFastRetry) {
          delayMs = 2000;
        }
      }
      nextTimer = window.setTimeout(() => void loadOnce(false), delayMs);
    }

    const onVisibility = () => {
      if (!document.hidden && active) {
        if (nextTimer !== null) window.clearTimeout(nextTimer);
        void loadOnce(false);
      }
    };
    document.addEventListener("visibilitychange", onVisibility);
    void loadOnce(true);

    return () => {
      active = false;
      document.removeEventListener("visibilitychange", onVisibility);
      if (nextTimer !== null) window.clearTimeout(nextTimer);
      entry.listeners.delete(listener);
      entry.refs = Math.max(0, entry.refs - 1);
      if (entry.refs === 0) {
        if (entry.ctrl) {
          entry.ctrl.abort();
          entry.ctrl = null;
        }
        if (entry.url) {
          URL.revokeObjectURL(entry.url);
          entry.url = null;
        }
        sharedThumbs.delete(key);
      }
    };
  }, [leg.node_id, leg.channel_id, leg.mode, s.encrypted, flowing, label]);

  const sizeCls =
    variant === "mini"
      ? "w-[68px] h-[38px] rounded-[4px]"
      : variant === "hero"
      ? "w-[196px] h-[110px] rounded-md"
      : "w-full aspect-video md:aspect-auto md:h-full rounded-none";

  return (
    <div
      className={cn(
        "relative shrink-0 overflow-hidden flex items-center justify-center select-none",
        variant === "wall" ? "bg-[#0B0D11]" : "bg-[#14171D] border border-[#262B35]",
        sizeCls,
        className
      )}
    >
      {imgSrc ? (
        <img
          src={imgSrc}
          alt={`${label} 画面预览`}
          className={cn(
            "h-full w-full",
            variant === "wall" ? "object-contain" : "object-cover"
          )}
          loading="lazy"
        />
      ) : (
        <div className="flex flex-col items-center justify-center gap-1 text-center px-2">
          {!flowing ? (
            <span
              className={cn(
                "tabular font-medium tracking-wider text-[#5A6373]",
                variant === "mini" ? "text-[9px]" : variant === "wall" ? "text-[11px]" : "text-[10.5px]"
              )}
            >
              {liveUnavailable
                ? "OFFLINE"
                : s.fault_code === "STREAM_STOPPED"
                ? "STOPPED"
                : s.fault_code === "IDLE_EXPECTED_OFF"
                ? "STANDBY"
                : "NO SIGNAL"}
            </span>
          ) : stale ? (
            <span
              className={cn(
                "tabular font-medium tracking-wider text-amber-300",
                variant === "mini" ? "text-[9px]" : "text-[10.5px]"
              )}
            >
              预览断开
            </span>
          ) : s.encrypted ? (
            <span
              className={cn(
                "tabular font-medium tracking-wider text-[#98A1B0]",
                variant === "mini" ? "text-[9.5px]" : "text-[11px]"
              )}
            >
              AES · {s.src_mbps.toFixed(1)}M
            </span>
          ) : (
            <span
              className={cn(
                "tabular font-medium tracking-wider text-[#98A1B0]",
                variant === "mini" ? "text-[9.5px]" : "text-[11px]"
              )}
            >
              LIVE · {s.src_mbps.toFixed(1)}M
            </span>
          )}
        </div>
      )}
    </div>
  );
}
