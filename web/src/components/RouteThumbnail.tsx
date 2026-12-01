import { useEffect, useRef, useState } from "react";
import type { LegLiveView } from "@/types";
import { cn } from "@/lib/utils";

interface Props {
  leg: LegLiveView;
  label: string;
  variant?: "mini" | "hero" | "wall";
  className?: string;
}

// Cap concurrent thumbnail fetches at 2 so browser HTTP/1.1 (6 connections/host)
// always retains spare slots for SSE, overview, timeline charts, and controls.
const MAX_CONCURRENT_THUMBS = 2;
let activeThumbFetches = 0;
const thumbQueue: Array<() => void> = [];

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

export function RouteThumbnail({ leg, label, variant = "mini", className }: Props) {
  const [imgSrc, setImgSrc] = useState<string | null>(null);
  const inFlightRef = useRef(false);
  const objUrlRef = useRef<string | null>(null);

  const replaceImgSrc = (next: string | null) => {
    if (objUrlRef.current && objUrlRef.current !== next) {
      URL.revokeObjectURL(objUrlRef.current);
    }
    objUrlRef.current = next;
    setImgSrc(next);
  };

  useEffect(() => {
    return () => {
      if (objUrlRef.current) {
        URL.revokeObjectURL(objUrlRef.current);
        objUrlRef.current = null;
      }
    };
  }, []);

  const s = leg.sample;
  const flowing =
    leg.node_online &&
    s.fault_code !== "STREAM_STOPPED" &&
    s.src_connected &&
    s.src_mbps >= 0.1;

  useEffect(() => {
    if (!flowing) {
      replaceImgSrc(null);
      return;
    }

    let active = true;
    let nextTimer: number | null = null;
    let currentCtrl: AbortController | null = null;
    let seq = 0;

    async function loadOnce(allowFastRetry: boolean) {
      if (!active || inFlightRef.current) return;
      inFlightRef.current = true;
      const ctrl = new AbortController();
      currentCtrl = ctrl;
      let acquired = false;
      let delayMs = 5000;

      try {
        acquired = await acquireThumbSlot(ctrl.signal);
        if (!acquired || !active) return;

        const url = `/api/v1/channels/${encodeURIComponent(leg.node_id)}/${encodeURIComponent(
          leg.channel_id
        )}/thumbnail?label=${encodeURIComponent(label)}&t=${seq++}`;
        const res = await fetch(url, {
          credentials: "same-origin",
          cache: "no-store",
          signal: ctrl.signal,
        });
        if (!active) return;

        if (res.status === 204) {
          replaceImgSrc(null);
          if (leg.mode === "udp-passthrough" || s.encrypted) {
            delayMs = 30000;
          } else if (allowFastRetry) {
            delayMs = 2000;
          }
          return;
        }
        if (!res.ok) {
          replaceImgSrc(null);
          return;
        }
        const blob = await res.blob();
        if (!active || blob.size === 0) return;
        const objURL = URL.createObjectURL(blob);
        replaceImgSrc(objURL);
      } catch {
        // Ignore aborts / transient network errors; retain previous frame until next tick
      } finally {
        if (acquired) releaseThumbSlot();
        inFlightRef.current = false;
        if (currentCtrl === ctrl) currentCtrl = null;
        if (active) {
          nextTimer = window.setTimeout(() => void loadOnce(false), delayMs);
        }
      }
    }

    void loadOnce(true);
    return () => {
      active = false;
      if (nextTimer !== null) window.clearTimeout(nextTimer);
      if (currentCtrl) currentCtrl.abort();
      inFlightRef.current = false;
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
              {s.fault_code === "STREAM_STOPPED"
                ? "STOPPED"
                : s.fault_code === "IDLE_EXPECTED_OFF"
                ? "STANDBY"
                : "NO SIGNAL"}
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
