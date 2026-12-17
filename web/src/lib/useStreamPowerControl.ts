import { useState } from "react";
import { toast } from "sonner";
import type { EventSheet } from "@/types";
import { api } from "@/api";

export interface StopConfirmState {
  groupId: string;
  signalName: string;
  activeMbps: number;
}

interface Options {
  getActiveMbps: (groupId: string) => number;
  onChanged: (eventSheet: EventSheet) => void;
}

export function useStreamPowerControl({ getActiveMbps, onChanged }: Options) {
  const [powerBusyId, setPowerBusyId] = useState<string | null>(null);
  const [stopConfirm, setStopConfirm] = useState<StopConfirmState | null>(null);

  async function executePowerChange(groupId: string, signalName: string, enable: boolean, force = false) {
    setPowerBusyId(groupId);
    try {
      const res = await api.setSignalGroupEnabled(groupId, enable, force);
      setStopConfirm(null);
      toast.success(enable ? `已启动「${signalName}」` : `已停止「${signalName}」`);
      onChanged(res.event_sheet);
    } catch (err) {
      const msg = err instanceof Error ? err.message : "切换流开关失败";
      if (!enable && !force && msg.includes("二次确认")) {
        setStopConfirm({
          groupId,
          signalName,
          activeMbps: Math.max(getActiveMbps(groupId), 0.1),
        });
      } else {
        toast.error(msg);
      }
    } finally {
      setPowerBusyId(null);
    }
  }

  function requestPowerToggle(groupId: string, signalName: string, nextEnable: boolean, activeMbps: number) {
    if (!nextEnable && activeMbps >= 0.1) {
      setStopConfirm({ groupId, signalName, activeMbps });
      return;
    }
    void executePowerChange(groupId, signalName, nextEnable, false);
  }

  function confirmStop() {
    if (stopConfirm) {
      void executePowerChange(stopConfirm.groupId, stopConfirm.signalName, false, true);
    }
  }

  return {
    powerBusyId,
    stopConfirm,
    clearStopConfirm: () => setStopConfirm(null),
    requestPowerToggle,
    confirmStop,
  };
}
