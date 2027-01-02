import { DAY } from "./format";

/** Days before expiry at which the monitor page highlights the date. */
export const CERT_WARN_DAYS = 14;

export interface CertExpiry {
  /** e.g. "12 Mar 2027" (UTC, so every viewer sees the same day). */
  date: string;
  /** Whole days left, rounded down; negative once expired. */
  daysLeft: number;
  /** "in 69 days", "in 1 day", "today", "expired 3 days ago". */
  relative: string;
  tone: "ok" | "warn" | "expired";
}

/** Describe a certificate's notAfter for the monitor page; null when the
 *  monitor has no certificate (plain HTTP, or no HTTPS check yet). */
export function certExpiry(
  notAfter: string | null,
  now: number = Date.now(),
): CertExpiry | null {
  if (!notAfter) return null;
  const at = Date.parse(notAfter);
  if (Number.isNaN(at)) return null;
  const daysLeft = Math.floor((at - now) / DAY);
  const date = new Date(at).toLocaleDateString("en-GB", {
    day: "numeric",
    month: "short",
    year: "numeric",
    timeZone: "UTC",
  });
  const plural = (n: number) => `${n} day${n === 1 ? "" : "s"}`;
  if (at <= now) {
    const ago = Math.floor((now - at) / DAY);
    return {
      date,
      daysLeft,
      relative: ago === 0 ? "expired today" : `expired ${plural(ago)} ago`,
      tone: "expired",
    };
  }
  return {
    date,
    daysLeft,
    relative: daysLeft === 0 ? "today" : `in ${plural(daysLeft)}`,
    tone: daysLeft < CERT_WARN_DAYS ? "warn" : "ok",
  };
}
