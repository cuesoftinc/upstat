"use client";

import { useId, useState } from "react";
import type { AlertChannel, ChannelInput, ChannelKind } from "@/models";
import { GatedButton } from "./GatedButton";
import { Input } from "./Input";
import { Select } from "./Select";

export interface AddChannelFormProps {
  /** Creates the channel; rejects with the API error to show inline. */
  onCreate: (input: ChannelInput) => Promise<AlertChannel>;
  /** Called with the created channel (a webhook's carries its secret once). */
  onCreated?: (channel: AlertChannel) => void;
  /** Why this role cannot add channels; disables the submit control. */
  denied?: string | null;
}

const KINDS: { value: ChannelKind; label: string }[] = [
  { value: "webhook", label: "Webhook" },
  { value: "email", label: "Email" },
];

const PLACEHOLDER: Record<ChannelKind, string> = {
  webhook: "https://hooks.example.com/upstat",
  email: "oncall@example.com",
};

/** The checks the API makes (service.CreateChannel), so the common mistakes
 *  are caught before a round trip. The API stays the authority. */
export function channelTargetProblem(
  kind: ChannelKind,
  target: string,
): string | null {
  const value = target.trim();
  if (!value) return "Enter a target.";
  if (kind === "webhook") {
    try {
      const url = new URL(value);
      if (url.protocol !== "https:" || !url.hostname) throw new Error();
    } catch {
      return "Webhooks must be https URLs.";
    }
    return null;
  }
  return /^[^\s@]+@[^\s@]+$/.test(value) ? null : "Enter an email address.";
}

/**
 * Add an alert channel: an https webhook or an email address. Errors from
 * the API (invalid_target, target_not_allowed, …) show under the target.
 */
export function AddChannelForm({
  onCreate,
  onCreated,
  denied,
}: AddChannelFormProps) {
  const [kind, setKind] = useState<ChannelKind>("webhook");
  const [name, setName] = useState("");
  const [target, setTarget] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const errorId = `${useId()}-error`;

  const submit = async () => {
    const problem = channelTargetProblem(kind, target);
    if (problem) {
      setError(problem);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const created = await onCreate({
        kind,
        target: target.trim(),
        ...(name.trim() ? { name: name.trim() } : {}),
      });
      setName("");
      setTarget("");
      onCreated?.(created);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not add channel.");
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      className="flex flex-col gap-2"
      aria-label="Add channel"
      data-testid="add-channel-form"
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        if (!busy) void submit();
      }}
    >
      <div className="flex flex-wrap items-center gap-2">
        <Select
          options={KINDS}
          value={kind}
          onValueChange={(v) => {
            setKind(v as ChannelKind);
            setError(null);
          }}
          aria-label="Channel type"
          className="min-w-28"
        />
        <Input
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="Name (optional)"
          aria-label="Channel name"
          className="w-44"
          data-testid="channel-name"
        />
        <Input
          value={target}
          onChange={(e) => {
            setTarget(e.target.value);
            setError(null);
          }}
          placeholder={PLACEHOLDER[kind]}
          aria-label={kind === "webhook" ? "Webhook URL" : "Email address"}
          type={kind === "email" ? "email" : "url"}
          inputMode={kind === "email" ? "email" : "url"}
          error={Boolean(error)}
          aria-invalid={Boolean(error)}
          aria-describedby={error ? errorId : undefined}
          className="min-w-56 flex-1"
          data-testid="channel-target"
        />
        <GatedButton
          denied={denied}
          type="submit"
          size="sm"
          disabled={busy || target.trim().length === 0}
          data-testid="add-channel"
        >
          {busy ? "Adding…" : "Add channel"}
        </GatedButton>
      </div>
      {error && (
        <p
          id={errorId}
          role="alert"
          className="text-[13px] text-crit"
          data-testid="add-channel-error"
        >
          {error}
        </p>
      )}
    </form>
  );
}
