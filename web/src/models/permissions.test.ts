import { describe, expect, it } from "vitest";
import {
  ACTION_MIN_ROLE,
  ROLE_RANK,
  can,
  denialReason,
  type Action,
  type Role,
} from "./permissions";

const ROLES = Object.keys(ROLE_RANK) as Role[];
const ACTIONS = Object.keys(ACTION_MIN_ROLE) as Action[];
const allowed = (role: Role) => ACTIONS.filter((a) => can(role, a));

describe("can", () => {
  it("viewer cannot perform any write action", () => {
    expect(allowed("viewer")).toEqual([]);
  });

  it("member can create and edit but not delete channels or manage keys", () => {
    expect(can("member", "monitor.create")).toBe(true);
    expect(can("member", "monitor.delete")).toBe(true);
    expect(can("member", "channel.delete")).toBe(false);
    expect(can("member", "slo.create")).toBe(false);
    expect(can("member", "key.rotate")).toBe(false);
    expect(can("member", "member.invite")).toBe(false);
  });

  it("admin gains channel, rule, slo, key and status-page actions but not member management", () => {
    expect(can("admin", "channel.delete")).toBe(true);
    expect(can("admin", "slo.create")).toBe(true);
    expect(can("admin", "key.rotate")).toBe(true);
    expect(can("admin", "statusPage.save")).toBe(true);
    expect(can("admin", "member.invite")).toBe(false);
  });

  it("owner can perform every action", () => {
    expect(allowed("owner")).toEqual(ACTIONS);
  });

  it("each role can do everything the role below it can", () => {
    for (let i = 1; i < ROLES.length; i++) {
      const lower = allowed(ROLES[i - 1]);
      const higher = allowed(ROLES[i]);
      expect(lower.every((a) => higher.includes(a))).toBe(true);
    }
  });

  it("denies everything when the role is unknown", () => {
    expect(can(null, "monitor.create")).toBe(false);
    expect(can(undefined, "monitor.create")).toBe(false);
  });
});

describe("denialReason", () => {
  it("is null when allowed", () => {
    expect(denialReason("member", "monitor.create")).toBeNull();
  });

  it("names the minimum role when denied", () => {
    expect(denialReason("viewer", "channel.delete")).toBe(
      "Requires the admin role or higher.",
    );
  });

  it("explains an unknown role", () => {
    expect(denialReason(null, "monitor.create")).toBe(
      "Your role could not be determined.",
    );
  });
});
