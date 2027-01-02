"use client";

import { useState } from "react";
import type { AlertChannel } from "@/models";
import { Button } from "./Button";

/** One-time webhook signing secret (after create or rotate), with copy. */
export function SigningSecretReveal({
  channel,
  secret,
  onDismiss,
}: {
  channel: AlertChannel;
  secret: string;
  onDismiss: () => void;
}) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(secret);
      setCopied(true);
      setTimeout(() => setCopied(false), 1200);
    } catch {
      // clipboard blocked (non-secure context): the secret stays selectable
    }
  };
  return (
    <div
      className="flex flex-col gap-2 rounded-(--radius) border border-brand/40 bg-bg-elev p-3"
      data-testid="signing-secret-reveal"
    >
      <p className="text-[12px] text-text-2">
        Signing secret for {channel.name ?? channel.target}. Copy it now and set
        it on your receiver; it is only shown once. The channel must be verified
        again.
      </p>
      <code
        data-testid="signing-secret"
        className="font-data break-all text-[12px] text-text select-all"
      >
        {secret}
      </code>
      <div className="flex items-center gap-2">
        <Button
          size="sm"
          onClick={() => void copy()}
          data-testid="copy-signing-secret"
        >
          {copied ? "Copied" : "Copy secret"}
        </Button>
        <Button kind="quiet" size="sm" onClick={onDismiss}>
          Done
        </Button>
        <span role="status" className="sr-only">
          {copied ? "Signing secret copied" : ""}
        </span>
      </div>
    </div>
  );
}
