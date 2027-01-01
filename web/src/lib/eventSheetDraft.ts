import type { EventSheet } from "../types";

/**
 * A stream switch only changes `enabled` on the server. Carry that into an edited draft and leave
 * every unsaved edit, including signals the server has not seen yet, exactly as the operator left it.
 */
export function mergeSavedPower(draft: EventSheet, saved: EventSheet): EventSheet {
  const savedById = new Map(saved.signal_groups.map((g) => [g.id, g]));
  return {
    ...draft,
    signal_groups: draft.signal_groups.map((g) => {
      const current = savedById.get(g.id);
      return current ? { ...g, enabled: current.enabled } : g;
    }),
  };
}
