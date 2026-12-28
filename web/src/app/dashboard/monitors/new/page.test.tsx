import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";

vi.mock("next/navigation", () => ({
  useRouter: () => ({ push: vi.fn() }),
  useSearchParams: () => new URLSearchParams(),
}));
vi.mock("@/controllers/permissions", () => ({
  usePermissions: () => ({
    role: "owner",
    loading: false,
    can: () => true,
    denied: () => null,
  }),
}));
vi.mock("@/controllers/alerts", () => ({ useAlertsController: () => ({}) }));
vi.mock("@/controllers/monitors", () => ({
  useMonitorsController: () => ({}),
}));

import NewMonitorPage from "./page";

it("offers check intervals from 60 s to 24 h", async () => {
  render(<NewMonitorPage />);
  await userEvent.click(screen.getByRole("combobox", { name: "Interval" }));
  expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual([
    "60s",
    "5m",
    "1h",
    "24h",
  ]);
});
