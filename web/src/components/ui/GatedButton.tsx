"use client";

import { Button, type ButtonProps } from "./Button";
import { Tooltip } from "./Tooltip";

export interface GatedButtonProps extends ButtonProps {
  /** Why the action is unavailable. When set, the button is disabled and shows this on hover. */
  denied?: string | null;
}

/**
 * Button that disables itself, with a reason on hover, when the caller's role
 * cannot perform the action (docs/engineering.md §2). Pure: the caller decides
 * `denied` (see models/permissions.ts), so no data fetching lives in ui/.
 */
export function GatedButton({ denied, ...rest }: GatedButtonProps) {
  if (!denied) return <Button {...rest} />;
  return (
    <Tooltip content={denied}>
      <Button {...rest} disabled />
    </Tooltip>
  );
}
