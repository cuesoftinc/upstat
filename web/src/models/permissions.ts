/**
 * Role permissions for the web UI.
 *
 * Mirrors the API's role matrix (docs/engineering.md §2), which the API
 * enforces in api/common/internal/service via inOrg(ctx, c, <minRole>, ...).
 * The API is the security boundary; this module only decides which controls
 * to offer, so keep it in sync with the service layer.
 */
export type Role = "viewer" | "member" | "admin" | "owner";

/** Higher rank can do everything a lower rank can (same as the Go `rank` map). */
export const ROLE_RANK: Record<Role, number> = {
  viewer: 1,
  member: 2,
  admin: 3,
  owner: 4,
};

/** Minimum role per UI action, taken from the inOrg(...) calls in the API. */
export const ACTION_MIN_ROLE = {
  "monitor.create": "member",
  "monitor.edit": "member",
  "monitor.delete": "member",
  "synthetic.create": "member",
  "synthetic.edit": "member",
  "synthetic.delete": "member",
  "synthetic.run": "member",
  "channel.create": "member",
  "channel.verify": "member",
  "channel.delete": "admin",
  "rule.create": "member",
  "rule.edit": "member",
  "rule.delete": "admin",
  "incident.declare": "member",
  "incident.update": "member",
  "postmortem.save": "member",
  "dashboard.create": "member",
  "dashboard.edit": "member",
  "dashboard.delete": "member",
  "slo.create": "admin",
  "slo.delete": "admin",
  "key.create": "admin",
  "key.rotate": "admin",
  "key.revoke": "admin",
  "statusPage.save": "admin",
  "member.invite": "owner",
  "member.update": "owner",
  "member.remove": "owner",
} as const satisfies Record<string, Role>;

export type Action = keyof typeof ACTION_MIN_ROLE;

/** Fails closed: an unknown role can do nothing. */
export function can(role: Role | null | undefined, action: Action): boolean {
  if (!role) return false;
  return ROLE_RANK[role] >= ROLE_RANK[ACTION_MIN_ROLE[action]];
}

/** Tooltip copy for a disabled control, or null when the action is allowed. */
export function denialReason(
  role: Role | null | undefined,
  action: Action,
): string | null {
  if (can(role, action)) return null;
  if (!role) return "Your role could not be determined.";
  return `Requires the ${ACTION_MIN_ROLE[action]} role or higher.`;
}
