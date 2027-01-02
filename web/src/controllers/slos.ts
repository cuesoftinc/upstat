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
    query_string: slo.id,
    thresholds: { warn: null, crit: w.crit, window: w.window },
    notify: {
      channel_ids: [],
      cooldown_minutes: 30,
      renotify_minutes: 0,
      mute_windows: [],
    },
  }));
}

/** A burn rule that failed to create. `created` lists the windows (labels
 *  from SRE_BURN_WINDOWS) that were made before it, so a retry can skip them. */
export class BurnRuleError extends Error {
  constructor(
    readonly failed: string,
    readonly created: string[],
    cause: unknown,
  ) {
    super(
      cause instanceof Error ? cause.message : `Could not create ${failed}`,
      { cause },
    );
    this.name = "BurnRuleError";
  }
}

/** Labels (from SRE_BURN_WINDOWS) of the burn-rate windows that already exist
 *  for this SLO. A rule counts for a window when it is an slo_burn rule on
 *  this SLO's id with the same thresholds.window. */
export function burnWindowsOf(
  slo: Slo,
  rules: Pick<AlertRule, "signal" | "query_string" | "thresholds">[],
): string[] {
  return SRE_BURN_WINDOWS.filter((w) =>
    rules.some(
      (r) =>
        r.signal === "slo_burn" &&
        r.query_string === slo.id &&
        r.thresholds?.window === w.window,
    ),
  ).map((w) => w.label);
}

/**
 * Creates the fast and slow burn rules for an SLO, one after the other.
 * Windows listed in `alreadyCreated` are skipped, so a retry after a partial
 * failure does not create a duplicate. Returns the labels created in total.
 * On failure it throws a BurnRuleError naming the window that failed.
 */
export async function createBurnRules(
  slo: Slo,
  create: (input: BurnRuleInput) => Promise<unknown> = alertsRepo.createRule,
  alreadyCreated: readonly string[] = [],
): Promise<string[]> {
  const created = [...alreadyCreated];
  const inputs = burnRuleInputs(slo);
  for (const [i, w] of SRE_BURN_WINDOWS.entries()) {
    if (created.includes(w.label)) continue;
    try {
      await create(inputs[i]);
    } catch (err) {
      throw new BurnRuleError(w.label, created, err);
    }
    created.push(w.label);
  }
  return created;
}

/** SLOs controller (pages.md B10, MI-15). */
export function useSlosController() {
  const state = useRequest(() => slosRepo.list(), []);
  const rules = useRequest(() => alertsRepo.rules(), []);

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

  const update = useCallback(
    async (
      id: string,
      patch: Partial<Pick<Slo, "name" | "sli_source" | "target" | "window">>,
    ) => {
      await slosRepo.update(id, patch);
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

  return { ...state, create, update, remove, createBurnRules, rules };
}
