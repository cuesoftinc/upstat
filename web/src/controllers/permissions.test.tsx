import { beforeEach, describe, expect, it, vi } from "vitest";
import { renderHook, waitFor } from "@testing-library/react";
import type { Org } from "@/models";
import { orgsRepo } from "@/models/repositories";
import type { Action } from "@/models/permissions";
import { usePermissions } from "./permissions";

vi.mock("@/models/repositories", () => ({
  orgsRepo: { current: vi.fn() },
}));

const current = vi.mocked(orgsRepo.current);

const orgWith = (role?: Org["role"]): Org => ({
  id: "org_1",
  name: "Acme",
  timezone: "UTC",
  created_at: "2026-01-01T00:00:00Z",
  role,
});

const CASES: [NonNullable<Org["role"]>, Partial<Record<Action, boolean>>][] = [
  [
    "viewer",
    {
      "monitor.create": false,
      "channel.delete": false,
      "member.invite": false,
    },
  ],
  [
    "member",
    { "monitor.create": true, "channel.delete": false, "member.invite": false },
  ],
  [
    "admin",
    { "monitor.create": true, "channel.delete": true, "member.invite": false },
  ],
  [
    "owner",
    { "monitor.create": true, "channel.delete": true, "member.invite": true },
  ],
];

async function loaded() {
  const { result } = renderHook(() => usePermissions());
  await waitFor(() => expect(result.current.loading).toBe(false));
  return result;
}

describe("usePermissions", () => {
  beforeEach(() => {
    current.mockReset();
  });

  it.each(CASES)(
    "%s: allows and denies actions per the role matrix",
    async (role, expected) => {
      current.mockResolvedValue(orgWith(role));
      const result = await loaded();
      expect(result.current.role).toBe(role);
      for (const [action, allowed] of Object.entries(expected) as [
        Action,
        boolean,
      ][]) {
        expect(result.current.can(action)).toBe(allowed);
        expect(result.current.denied(action) === null).toBe(allowed);
      }
    },
  );

  it("disables everything while the role is loading", () => {
    current.mockReturnValue(new Promise<Org>(() => {}));
    const { result } = renderHook(() => usePermissions());
    expect(result.current.loading).toBe(true);
    expect(result.current.can("monitor.create")).toBe(false);
    expect(result.current.denied("monitor.create")).toBe(
      "Checking your permissions.",
    );
  });

  it("fails closed when the API sends no role", async () => {
    current.mockResolvedValue(orgWith(undefined));
    const result = await loaded();
    expect(result.current.role).toBeNull();
    expect(result.current.can("monitor.create")).toBe(false);
    expect(result.current.denied("monitor.create")).toBe(
      "Your role could not be determined.",
    );
  });

  it("fails closed when the request errors", async () => {
    current.mockRejectedValue(new Error("boom"));
    const result = await loaded();
    expect(result.current.role).toBeNull();
    expect(result.current.can("monitor.create")).toBe(false);
  });
});
