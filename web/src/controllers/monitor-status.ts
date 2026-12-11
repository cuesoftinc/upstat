import type { MonitorStatus } from "@/models";
import type { StatusPillStatus } from "@/components/ui/StatusPill";

/** Monitor state -> StatusPill tint (§8.2: paused -> nodata tint is the pill's own mapping). */
export function monitorPillStatus(status: MonitorStatus): StatusPillStatus {
  switch (status) {
    case "up":
      return "ok";
    case "down":
      return "crit";
    case "nodata":
      return "nodata";
    case "paused":
      return "paused";
    case "pending":
      return "pending";
  }
}
