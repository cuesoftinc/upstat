"use client";

import { useCallback } from "react";
import { alertsRepo, slosRepo } from "@/models/repositories";
import type { AlertRule, Slo } from "@/models";
import { useRequest } from "./use-request";

/** SRE defaults for burn-rate monitors (docs/features.md U7-3): fast burn
 *  pages at 14.4× over 2h, slow burn alerts at 6× over 24h. */
export const SRE_BURN_WINDOWS = [
  { label: "fast burn", window: "2h", crit: 14.4 },
  { label: "slow burn", window: "24h", crit: 6 },
] as const;

export type BurnRuleInput = Omit<
  AlertRule,
  "id" | "org_id" | "state" | "last_triggered_at"
>;

/** The fast and slow burn-rate rule inputs for one SLO. */
export function burnRuleInputs(slo: Slo): BurnRuleInput[] {
  return SRE_BURN_WINDOWS.map((w) => ({
    name: `${slo.name} ${w.label}`,
    signal: "slo_burn",
    query: { v: 1, filters: { op: "and", terms: [] }, agg: [], step: "auto" },
    query_string: `slo:${slo.id} | burn_rate()`,
    thresholds: { warn: null, crit: w.crit, window: w.window },
    notify: {
      channel_ids: [],
      cooldown_minutes: 30,
      renotify_minutes: 0,
      mute_windows: [],
    },
  }));
}

/** Creates the fast and slow burn rules for an SLO, one after the other. */
export async function createBurnRules(
  slo: Slo,
  create: (input: BurnRuleInput) => Promise<unknown> = alertsRepo.createRule,
): Promise<void> {
  for (const input of burnRuleInputs(slo)) {
    await create(input);
  }
}

/** SLOs controller (pages.md B10, MI-15). */
export function useSlosController() {
  const state = useRequest(() => slosRepo.list(), []);

  const create = useCallback(
    async (
      input: Omit<
        Slo,
        | "id"
        | "org_id"
        | "current"
        | "budget_remaining_pct"
        | "burn_rate"
        | "state"
      >,
    ) => {
      await slosRepo.create(input);
      await state.reload();
    },
    [state],
  );

  const remove = useCallback(
    async (id: string) => {
      await slosRepo.remove(id);
      await state.reload();
    },
    [state],
  );

  return { ...state, create, remove, createBurnRules };
}
