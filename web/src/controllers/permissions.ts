"use client";

import { useCallback } from "react";
import { orgsRepo } from "@/models/repositories";
import { can, denialReason, type Action } from "@/models/permissions";
import { useRequest } from "./use-request";

/**
 * Permissions controller: the signed-in user's role in the current org
 * (GET /v1/orgs/current) and per-action checks built on models/permissions.
 * Views pass `denied(action)` to GatedButton; they never touch the role.
 */
export function usePermissions() {
  const org = useRequest(() => orgsRepo.current(), []);
  const role = org.data?.role ?? null;
  const { loading } = org;

  const allowed = useCallback(
    (action: Action) => !loading && can(role, action),
    [role, loading],
  );

  const denied = useCallback(
    (action: Action) =>
      loading ? "Checking your permissions." : denialReason(role, action),
    [role, loading],
  );

  return { role, loading, can: allowed, denied };
}
