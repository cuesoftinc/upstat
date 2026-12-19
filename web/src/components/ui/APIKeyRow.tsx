"use client";

import { clsx } from "clsx";
import { Check, Copy, Key, Trash2 } from "lucide-react";
import { useState } from "react";
import type { ApiKey } from "@/models";
import { DeniedHint } from "./DeniedHint";
import { StatusPill, type StatusPillStatus } from "./StatusPill";

export interface APIKeyRowProps {
  apiKey: ApiKey;
  onRevoke?: () => void;
  /** Why this role cannot revoke; disables the control. */
  revokeDenied?: string | null;
  className?: string;
}

/** Entity-status pill mapping (systemic adjudication 2026-07-20: labeled
 *  StatusPills, never lowercase colored text). */
const STATUS_PILL: Record<
  ApiKey["status"],
  { status: StatusPillStatus; label: string }
> = {
  active: { status: "ok", label: "ACTIVE" },
  rotation_grace: { status: "warn", label: "ROTATING" },
  revoked: { status: "nodata", label: "REVOKED" },
};

/** Per-signal scope chips (master anatomy: [logs][metrics][traces] / [rum]). */
const SCOPE_SIGNALS: Record<ApiKey["scope"], string[]> = {
  otlp: ["logs", "metrics", "traces"],
  rum: ["rum"],
  statsd: ["metrics"],
  all: ["logs", "metrics", "traces", "rum"],
};

/**
 * APIKeyRow / PropertyKeyRow — §8.2b: kind ingestion-token (scope chips) /
 * property-key (RUM) · active / rotation-grace / revoked · mono key + copy +
 * rejection counter. Master anatomy: key icon · name · masked key chip ·
 * per-signal scope chips · grace/rejects meta · labeled StatusPill.
 */
export function APIKeyRow({
  apiKey,
  onRevoke,
  revokeDenied,
  className,
}: APIKeyRowProps) {
  const [copied, setCopied] = useState(false);

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(apiKey.key_masked);
    } catch {
      // non-secure context — feedback still shown
    }
    setCopied(true);
    setTimeout(() => setCopied(false), 1200);
  };

  const pill = STATUS_PILL[apiKey.status];
  // master copy: rotating rows carry the grace deadline (24h rotation
  // contract, data-model.md §2); active rows the 24h rejection counter
  const meta =
    apiKey.status === "rotation_grace"
      ? "grace ends in 24h"
      : apiKey.status === "active"
        ? `${apiKey.rejected_count} rejects (24h)`
        : null;

  return (
    <div
      data-status={apiKey.status}
      data-kind={apiKey.kind}
      className={clsx(
        "font-ui @container flex items-center gap-3 border-b border-border px-3 py-2.5",
        apiKey.status === "revoked" && "opacity-60",
        className,
      )}
    >
      <Key aria-hidden="true" className="size-4 shrink-0 text-text-2" />
      <span className="min-w-0 shrink truncate text-[13px] font-medium text-text">
        {apiKey.name}
      </span>
      {/* the key chip shares the shrink budget with the name (mobile-width
          canon: no horizontal document pan at 390 — the masked key
          truncates; the full value was only ever visible at creation) */}
      <span className="flex min-w-0 shrink items-center gap-1.5 rounded-(--radius) border border-border px-1.5 py-0.5">
        <code className="font-data min-w-0 truncate text-[12px] text-text-2">
          {apiKey.key_masked}
        </code>
        <button
          type="button"
          aria-label={`Copy key ${apiKey.name}`}
          onClick={() => void copy()}
          className="shrink-0 text-text-2 transition-colors duration-[var(--duration-fast)] hover:text-text"
        >
          {copied ? (
            <Check className="size-3 text-ok" />
          ) : (
            <Copy className="size-3" />
          )}
        </button>
      </span>
      <span className="hidden items-center gap-1 @[26rem]:flex">
        {SCOPE_SIGNALS[apiKey.scope].map((signal) => (
          <span
            key={signal}
            className="font-data rounded-(--radius) border border-border px-1 py-px text-[10px] tracking-wide text-text-2"
          >
            {signal}
          </span>
        ))}
      </span>
      <span className="min-w-0 flex-1" />
      {/* Trailing meta clips in narrow compositions (368px how-it-works
          column) — the Figma master hides it there, so the row hides it
          below 416px of its own width (container query, not viewport). */}
      {meta && (
        <span className="font-data hidden shrink-0 text-[12px] tabular-nums text-text-2 @[26rem]:block">
          {meta}
        </span>
      )}
      {/* the pill keeps its label at every width (labels-not-dots canon) */}
      <StatusPill
        status={pill.status}
        label={pill.label}
        className="shrink-0"
      />
      {onRevoke && apiKey.status !== "revoked" && (
        <DeniedHint reason={revokeDenied}>
          <button
            type="button"
            aria-label={`Revoke ${apiKey.name}`}
            onClick={onRevoke}
            disabled={Boolean(revokeDenied)}
            className="text-text-2 transition-colors duration-[var(--duration-fast)] hover:text-crit disabled:cursor-not-allowed disabled:opacity-50 disabled:hover:text-text-2"
          >
            <Trash2 className="size-3.5" />
          </button>
        </DeniedHint>
      )}
    </div>
  );
}
