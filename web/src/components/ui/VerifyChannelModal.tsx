"use client";

import { useEffect, useId, useState } from "react";
import { Button } from "./Button";
import { Input } from "./Input";
import { Modal } from "./Modal";

export interface VerifyChannelModalProps {
  open: boolean;
  /** The email address the code was sent to. */
  target: string;
  /** entry: code input shown · restart: the code is unusable. */
  mode: "entry" | "restart";
  /** The request in flight, if any. */
  busy: "sending" | "verifying" | null;
  error: string | null;
  notice: string | null;
  onSubmit: (code: string) => void;
  onResend: () => void;
  onClose: () => void;
}

/**
 * Email channel verification — enter the mailed 6-digit code. Enter submits,
 * Escape and Cancel dismiss (Modal), the error is tied to the field with
 * aria-describedby and announced as an alert.
 */
export function VerifyChannelModal({
  open,
  target,
  mode,
  busy,
  error,
  notice,
  onSubmit,
  onResend,
  onClose,
}: VerifyChannelModalProps) {
  const [code, setCode] = useState("");
  const uid = useId();
  const formId = `${uid}-form`;
  const inputId = `${uid}-code`;
  const hintId = `${uid}-hint`;
  const errorId = `${uid}-error`;

  // fresh entry per open (render-phase derive-state, as DeclareIncidentModal)
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) setCode("");
  }

  // the Modal focuses its panel on open; move focus to the field after it,
  // and back to the field once a wrong code has been reported
  useEffect(() => {
    if (!open || mode !== "entry" || busy) return;
    const t = setTimeout(() => document.getElementById(inputId)?.focus(), 0);
    return () => clearTimeout(t);
  }, [open, mode, busy, error, inputId]);

  const entry = mode === "entry";
  const describedBy = [notice ? hintId : null, error ? errorId : null]
    .filter(Boolean)
    .join(" ");

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="Verify Email Channel"
      footer={
        <>
          <Button kind="quiet" onClick={onClose}>
            Cancel
          </Button>
          {entry ? (
            <>
              <Button
                kind="quiet"
                onClick={onResend}
                disabled={busy !== null}
                data-testid="resend-code"
              >
                Resend Code
              </Button>
              <Button
                type="submit"
                form={formId}
                disabled={busy !== null || code.length !== 6}
                data-testid="submit-code"
              >
                {busy === "sending"
                  ? "Sending…"
                  : busy === "verifying"
                    ? "Verifying…"
                    : "Verify"}
              </Button>
            </>
          ) : (
            <Button
              onClick={onResend}
              disabled={busy !== null}
              data-testid="resend-code"
            >
              {busy ? "Sending…" : "Send New Code"}
            </Button>
          )}
        </>
      }
    >
      <form
        id={formId}
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (entry && busy === null) onSubmit(code);
        }}
      >
        <p className="text-[13px] leading-[1.45] text-text-2">
          Verifying <span className="font-data text-text">{target}</span>
        </p>
        {entry && (
          <>
            {notice && (
              <p
                id={hintId}
                role="status"
                className="text-[13px] leading-[1.45] text-text-2"
              >
                {notice}
              </p>
            )}
            <label
              htmlFor={inputId}
              className="flex flex-col gap-1 text-[13px]"
            >
              <span className="text-text-2">Verification code</span>
              <Input
                id={inputId}
                mono
                value={code}
                onChange={(e) =>
                  setCode(e.target.value.replace(/\D/g, "").slice(0, 6))
                }
                inputMode="numeric"
                autoComplete="one-time-code"
                maxLength={6}
                placeholder="123456"
                error={Boolean(error)}
                aria-describedby={describedBy || undefined}
                data-testid="verification-code"
              />
            </label>
          </>
        )}
        {error && (
          <p
            id={errorId}
            role="alert"
            className="text-[13px] leading-[1.45] text-crit"
            data-testid="verification-error"
          >
            {error}
          </p>
        )}
      </form>
    </Modal>
  );
}
