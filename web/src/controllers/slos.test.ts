import { describe, expect, it, vi } from "vitest";
import type { AlertSignal, Slo } from "@/models";
import {
  BurnRuleError,
  burnRuleInputs,
  burnWindowsOf,
  createBurnRules,
} from "./slos";

const slo: Slo = {
  id: "slo_1",
  org_id: "org_1",
  name: "Checkout availability",
  sli_source: "check",
  target: 99.9,
  window: "30d",
  current: 99.93,
  budget_remaining_pct: 80,
  burn_rate: 0.4,
  state: "healthy",
};

describe("#386 SLO card burn-rate monitors (SRE defaults)", () => {
  it("builds a fast burn rule (2h @ 14.4×) and a slow burn rule (24h @ 6×)", () => {
    const [fast, slow] = burnRuleInputs(slo);
    expect(fast.name).toBe("Checkout availability fast burn");
    expect(fast.signal).toBe("slo_burn");
    expect(fast.thresholds).toEqual({ warn: null, crit: 14.4, window: "2h" });
    expect(slow.name).toBe("Checkout availability slow burn");
    expect(slow.signal).toBe("slo_burn");
    expect(slow.thresholds).toEqual({ warn: null, crit: 6, window: "24h" });
    expect(fast.query_string).toBe("slo_1");
    expect(slow.query_string).toBe("slo_1");
  });

  it("creates both rules through the alerts repository", async () => {
    const create = vi.fn().mockResolvedValue({});
    await createBurnRules(slo, create);
    expect(create).toHaveBeenCalledTimes(2);
    expect(create.mock.calls.map((c) => c[0].thresholds.window)).toEqual([
      "2h",
      "24h",
    ]);
  });

  it("reports which window failed and what was created, when the second rule fails", async () => {
    const create = vi
      .fn()
      .mockResolvedValueOnce({})
      .mockRejectedValueOnce(new Error("quota reached"));
    const err = await createBurnRules(slo, create).catch((e) => e);
    expect(err).toBeInstanceOf(BurnRuleError);
    expect(err.failed).toBe("slow burn");
    expect(err.created).toEqual(["fast burn"]);
    expect(err.message).toBe("quota reached");
  });

  it("on retry creates only the window that is still missing", async () => {
    const create = vi.fn().mockResolvedValue({});
    const created = await createBurnRules(slo, create, ["fast burn"]);
    expect(create).toHaveBeenCalledTimes(1);
    expect(create.mock.calls[0][0].thresholds.window).toBe("24h");
    expect(created).toEqual(["fast burn", "slow burn"]);
  });

  it("reads which burn windows exist from the loaded rules", () => {
    const rule = (
      signal: AlertSignal,
      query_string: string,
      window: string,
    ) => ({
      signal,
      query_string,
      thresholds: { warn: null, crit: 1, window },
    });
    expect(burnWindowsOf(slo, [])).toEqual([]);
    expect(burnWindowsOf(slo, [rule("slo_burn", "slo_1", "2h")])).toEqual([
      "fast burn",
    ]);
    expect(
      burnWindowsOf(slo, [
        rule("slo_burn", "slo_1", "2h"),
        rule("slo_burn", "slo_1", "24h"),
      ]),
    ).toEqual(["fast burn", "slow burn"]);
    expect(burnWindowsOf(slo, [rule("metric", "slo_1", "2h")])).toEqual([]);
    expect(burnWindowsOf(slo, [rule("slo_burn", "slo_2", "2h")])).toEqual([]);
  });

  it("a retry after a page reload creates only the window missing from the loaded rules", async () => {
    const create = vi.fn().mockResolvedValue({});
    const existing = burnWindowsOf(slo, [
      {
        signal: "slo_burn",
        query_string: "slo_1",
        thresholds: { warn: null, crit: 14.4, window: "2h" },
      },
    ]);
    const created = await createBurnRules(slo, create, existing);
    expect(create).toHaveBeenCalledTimes(1);
    expect(create.mock.calls[0][0].thresholds.window).toBe("24h");
    expect(created).toEqual(["fast burn", "slow burn"]);
  });
});
