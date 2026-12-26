import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/models";
import type { Slo } from "@/models";

const { reload, ctrl, createRule, perms } = vi.hoisted(() => ({
  reload: vi.fn(),
  ctrl: { current: {} as Record<string, unknown> },
  createRule: vi.fn(),
  // null = allowed, a string = the denial reason
  perms: { denied: vi.fn<(action: string) => string | null>() },
}));
vi.mock("@/controllers/permissions", () => ({
  usePermissions: () => ({
    role: "member",
    loading: false,
    can: (action: string) => perms.denied(action) === null,
    denied: perms.denied,
  }),
}));
// burn-rule creation goes through the alerts repository; keep the real
// controller helper and record what it sends
vi.mock("@/models/repositories", async () => {
  const actual = await vi.importActual<typeof import("@/models/repositories")>(
    "@/models/repositories",
  );
  return {
    ...actual,
    alertsRepo: { ...actual.alertsRepo, createRule },
  };
});
vi.mock("@/controllers/slos", async () => {
  const actual =
    await vi.importActual<typeof import("@/controllers/slos")>(
      "@/controllers/slos",
    );
  return { ...actual, useSlosController: () => ctrl.current };
});
// the page only reads the monitors list to fill the SLI source dropdown
vi.mock("@/controllers/monitors", async () => {
  const actual = await vi.importActual<typeof import("@/controllers/monitors")>(
    "@/controllers/monitors",
  );
  return {
    ...actual,
    useMonitorsController: () => ({
      data: [],
      loading: false,
      error: null,
      reload: vi.fn(),
    }),
  };
});

import SlosPage from "./page";
import { createBurnRules } from "@/controllers/slos";

function state(error: Error | null) {
  ctrl.current = {
    data: null,
    loading: false,
    error,
    reload,
    create: vi.fn(),
    createBurnRules,
    rules: { data: null, loading: false, error: null, reload },
  };
}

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

function burnRule(window: string) {
  return {
    id: `r_${window}`,
    org_id: "org_1",
    name: `rule ${window}`,
    signal: "slo_burn",
    query: { v: 1, filters: { op: "and", terms: [] }, agg: [], step: "auto" },
    query_string: "slo_1",
    thresholds: { warn: null, crit: 1, window },
    notify: {
      channel_ids: [],
      cooldown_minutes: 30,
      renotify_minutes: 0,
      mute_windows: [],
    },
    state: "ok",
    last_triggered_at: null,
  };
}

function withSlo(rules: { data: unknown; loading: boolean }) {
  ctrl.current = {
    data: [slo],
    loading: false,
    error: null,
    reload,
    create: vi.fn(),
    createBurnRules,
    rules: { error: null, reload, ...rules },
  };
}

describe("SlosPage burn-rate monitors", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    perms.denied.mockReturnValue(null);
  });

  it("disables the button when the role cannot create monitors", () => {
    perms.denied.mockImplementation((action) =>
      action === "monitor.create"
        ? "Requires the member role or higher."
        : null,
    );
    withSlo({ data: [], loading: false });
    render(<SlosPage />);
    const button = screen.getByTestId("create-burn-rules");
    expect(button).toBeDisabled();
    fireEvent.click(button);
    expect(createRule).not.toHaveBeenCalled();
  });

  it("keeps the button disabled until the existing rules have loaded", () => {
    withSlo({ data: null, loading: true });
    render(<SlosPage />);
    expect(screen.getByTestId("create-burn-rules")).toBeDisabled();
  });

  it("after the slow rule fails, keeps the button and creates only the slow rule on retry", async () => {
    withSlo({ data: [], loading: false });
    createRule
      .mockResolvedValueOnce({})
      .mockRejectedValueOnce(new Error("quota reached"));
    render(<SlosPage />);

    fireEvent.click(screen.getByTestId("create-burn-rules"));
    expect(
      await screen.findByText(/Could not create the slow burn monitor/),
    ).toHaveTextContent("The fast burn monitor was created");
    const button = screen.getByTestId("create-burn-rules");
    expect(button).toBeEnabled();
    expect(screen.queryByTestId("burn-rules-done")).not.toBeInTheDocument();
    expect(createRule).toHaveBeenCalledTimes(2);

    createRule.mockReset().mockResolvedValue({});
    fireEvent.click(screen.getByTestId("create-burn-rules"));
    expect(await screen.findByTestId("burn-rules-done")).toBeInTheDocument();
    expect(createRule).toHaveBeenCalledTimes(1);
    expect(createRule.mock.calls[0][0].thresholds.window).toBe("24h");
    expect(screen.queryByTestId("create-burn-rules")).not.toBeInTheDocument();
  });

  it("after a page reload, creates only the window missing from the loaded rules", async () => {
    withSlo({ data: [burnRule("2h")], loading: false });
    createRule.mockResolvedValue({});
    render(<SlosPage />);

    fireEvent.click(screen.getByTestId("create-burn-rules"));
    expect(await screen.findByTestId("burn-rules-done")).toBeInTheDocument();
    expect(createRule).toHaveBeenCalledTimes(1);
    expect(createRule.mock.calls[0][0].thresholds.window).toBe("24h");
  });

  it("offers no button when both windows already exist", () => {
    withSlo({ data: [burnRule("2h"), burnRule("24h")], loading: false });
    render(<SlosPage />);
    expect(screen.getByTestId("burn-rules-done")).toBeInTheDocument();
    expect(screen.queryByTestId("create-burn-rules")).not.toBeInTheDocument();
  });
});

describe("SlosPage load failure", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    perms.denied.mockReturnValue(null);
  });

  it("shows the error state with a working retry, not the empty state", () => {
    state(new Error("boom"));
    render(<SlosPage />);
    expect(screen.getByRole("alert")).toHaveTextContent("Couldn't load SLOs.");
    expect(screen.queryByText(/No SLOs yet/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("shows the no-access state on a 403", () => {
    state(new ApiError(403, { code: "forbidden", message: "forbidden" }));
    render(<SlosPage />);
    expect(screen.getByRole("status")).toHaveTextContent(
      "You don't have access to SLOs.",
    );
    expect(
      screen.queryByRole("button", { name: "Try again" }),
    ).not.toBeInTheDocument();
  });
});
