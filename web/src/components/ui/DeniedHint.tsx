"use client";

import type { ReactNode } from "react";
import { Tooltip } from "./Tooltip";

export interface DeniedHintProps {
  /** Why the wrapped control is unavailable; children render bare when empty. */
  reason?: string | null;
  children: ReactNode;
}

/**
 * Shows the denial reason on hover over a disabled control. A disabled
 * button swallows pointer events, so Tooltip listens on its wrapper.
 * Used by the row components; GatedButton covers stand-alone buttons.
 */
export function DeniedHint({ reason, children }: DeniedHintProps) {
  if (!reason) return <>{children}</>;
  return <Tooltip content={reason}>{children}</Tooltip>;
}
