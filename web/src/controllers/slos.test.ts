import { describe, expect, it, vi } from "vitest";
import type { Slo } from "@/models";
import { burnRuleInputs, createBurnRules } from "./slos";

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
});
