"use client";

import { useCallback, useState } from "react";
import { alertsRepo } from "@/models/repositories";
import { ApiError } from "@/models";
import type { AlertChannel, AlertRule, RuleTestResult } from "@/models";
import { useRequest } from "./use-request";

/**
 * B8 "monitor status page (grouped by state)" — [Decided 2026-07-20]
 * literal reading: the monitors list gains a group-by-state view over the
 * rules. Groups render in worst-first order; a rule carrying any mute
 * window groups under Muted regardless of its evaluation state (the rule
 * editor's mute semantics — mute_windows are recurrence strings, presence
 * = muted).
 */
export type MonitorStateGroup =
  "triggered" | "warn" | "ok" | "nodata" | "muted";

export const MONITOR_STATE_GROUPS: {
  key: MonitorStateGroup;
  label: string;
}[] = [
  { key: "triggered", label: "Triggered" },
  { key: "warn", label: "Warn" },
  { key: "ok", label: "OK" },
  { key: "nodata", label: "No data" },
  { key: "muted", label: "Muted" },
];

/** Presence of any mute window = muted (the rule editor's semantics). */
export function ruleMuted(rule: AlertRule): boolean {
  return rule.notify.mute_windows.length > 0;
}

export function groupRulesByState(
  rules: AlertRule[],
): Record<MonitorStateGroup, AlertRule[]> {
  const groups: Record<MonitorStateGroup, AlertRule[]> = {
    triggered: [],
    warn: [],
    ok: [],
    nodata: [],
    muted: [],
  };
  for (const rule of rules) {
    if (ruleMuted(rule)) groups.muted.push(rule);
    else if (rule.state === "alert") groups.triggered.push(rule);
    else groups[rule.state].push(rule);
  }
  return groups;
}

/** Alerting controller — channels + rules CRUD + triggered feed (pages.md B8). */
export function useAlertsController() {
  const channels = useRequest(() => alertsRepo.channels(), []);
  const rules = useRequest(() => alertsRepo.rules(), []);
  const feed = useRequest(() => alertsRepo.feed(), []);

  /** Resolves with the created channel; a webhook's carries its
   *  signing_secret, which no later read returns. */
  const createChannel = useCallback(
    async (input: Pick<AlertChannel, "kind" | "target">) => {
      const created = await alertsRepo.createChannel(input);
      await channels.reload();
      return created;
    },
    [channels],
  );

  const removeChannel = useCallback(
    async (id: string) => {
      await alertsRepo.removeChannel(id);
      await channels.reload();
    },
    [channels],
  );

  const createRule = useCallback(
    async (
      input: Omit<AlertRule, "id" | "org_id" | "state" | "last_triggered_at">,
    ) => {
      await alertsRepo.createRule(input);
      await rules.reload();
    },
    [rules],
  );

  const removeRule = useCallback(
    async (id: string) => {
      await alertsRepo.removeRule(id);
      await rules.reload();
    },
    [rules],
  );

  const updateRule = useCallback(
    async (id: string, patch: Partial<AlertRule>) => {
      await alertsRepo.updateRule(id, patch);
      await rules.reload();
    },
    [rules],
  );

  /** MI-9 — replay a rule's last 24h (the repository call, controller-owned). */
  const testRule = useCallback((id: string) => alertsRepo.testRule(id), []);

  /** Webhook channels: resolves with the channel carrying its new
   *  signing_secret (shown once); the channel returns to unverified. */
  const rotateChannelSecret = useCallback(
    async (id: string) => {
      const rotated = await alertsRepo.rotateChannelSecret(id);
      await channels.reload();
      return rotated;
    },
    [channels],
  );

  const verifyChannel = useCallback(
    async (id: string) => {
      await alertsRepo.verifyChannel(id);
      await channels.reload();
    },
    [channels],
  );

  /** Email channels: submit the mailed code, then reload so the pill flips. */
  const confirmChannel = useCallback(
    async (id: string, code: string) => {
      await alertsRepo.confirmChannelVerification(id, code);
      await channels.reload();
    },
    [channels],
  );

  return {
    channels,
    rules,
    feed,
    createChannel,
    rotateChannelSecret,
    verifyChannel,
    confirmChannel,
    removeChannel,
    createRule,
    updateRule,
    removeRule,
    testRule,
  };
}

/* ------------------------------------------------------------------ */
/* Email channel verification — the 6-digit code entry (#517)           */
/* ------------------------------------------------------------------ */

/** Wrong codes allowed per mailed code (API contract: 3, then 409). */
export const CODE_ATTEMPTS = 3;
const CODE_PATTERN = /^[0-9]{6}$/;

export type ConfirmFailure =
  /** 422 invalid_code — keep the entry open. */
  | { kind: "invalid_code"; message: string }
  /** 409 — the code is gone; close the entry and offer a new one. */
  | { kind: "restart"; message: string }
  /** 429 — too many requests; surface the server's message. */
  | { kind: "rate_limited"; message: string }
  /** 403 / 404 / anything else — the API's own envelope message. */
  | { kind: "error"; message: string };

const RESTART_COPY: Record<string, string> = {
  code_expired: "This code has expired. Request a new code.",
  attempts_exhausted: "Too many incorrect codes. Request a new code.",
  code_not_requested: "No code has been requested yet. Request a new code.",
};

function sentence(message: string): string {
  const text = message.trim();
  return text ? text.charAt(0).toUpperCase() + text.slice(1) : text;
}

/** Maps a failed verify/confirm call onto the entry's next step. */
export function describeConfirmFailure(error: unknown): ConfirmFailure {
  if (error instanceof ApiError) {
    if (error.status === 422 && error.code === "invalid_code") {
      return { kind: "invalid_code", message: "Incorrect code." };
    }
    if (error.status === 409) {
      return {
        kind: "restart",
        message:
          RESTART_COPY[error.code] ??
          "This code can no longer be used. Request a new code.",
      };
    }
    if (error.status === 429) {
      return {
        kind: "rate_limited",
        message:
          sentence(error.message) || "Too many requests. Try again later.",
      };
    }
    return { kind: "error", message: sentence(error.message) };
  }
  return {
    kind: "error",
    message:
      error instanceof Error
        ? sentence(error.message)
        : "Something went wrong.",
  };
}

export interface ChannelVerificationState {
  channel: AlertChannel;
  /** entry: code input shown · restart: code unusable, offer a new one. */
  mode: "entry" | "restart";
  /** The request in flight: sending a code, or confirming one. */
  busy: "sending" | "verifying" | null;
  error: string | null;
  notice: string | null;
  /** Wrong guesses left on the current code; null when unknown. */
  attemptsLeft: number | null;
}

/**
 * Verify flow for one channel at a time. Webhooks keep the one-click test;
 * email channels send a code, then collect it in a dialog (state here, the
 * view only renders it).
 */
export function useChannelVerification(
  api: Pick<
    ReturnType<typeof useAlertsController>,
    "verifyChannel" | "confirmChannel"
  >,
) {
  const { verifyChannel, confirmChannel } = api;
  const [state, setState] = useState<ChannelVerificationState | null>(null);

  const patch = useCallback(
    (next: Partial<ChannelVerificationState>) =>
      setState((cur) => (cur ? { ...cur, ...next } : cur)),
    [],
  );

  const sendCode = useCallback(
    async (channel: AlertChannel, initial: boolean) => {
      patch({ busy: "sending", error: null, notice: null });
      try {
        await verifyChannel(channel.id);
        patch({
          mode: "entry",
          busy: null,
          notice: `We emailed a 6-digit code to ${channel.target}. It expires in 15 minutes.`,
          attemptsLeft: CODE_ATTEMPTS,
        });
      } catch (e) {
        const failure = describeConfirmFailure(e);
        if (failure.kind === "rate_limited" && initial) {
          // a code was mailed recently: let the user type it in
          patch({
            mode: "entry",
            busy: null,
            notice:
              "A code was sent recently. Enter it below, or request a new one later.",
            attemptsLeft: null,
          });
        } else if (failure.kind === "rate_limited") {
          patch({ busy: null, error: failure.message });
        } else {
          patch({ mode: "restart", busy: null, error: failure.message });
        }
      }
    },
    [verifyChannel, patch],
  );

  const start = useCallback(
    async (channel: AlertChannel) => {
      if (channel.kind !== "email") {
        await verifyChannel(channel.id);
        return;
      }
      setState({
        channel,
        mode: "entry",
        busy: "sending",
        error: null,
        notice: null,
        attemptsLeft: null,
      });
      await sendCode(channel, true);
    },
    [verifyChannel, sendCode],
  );

  const resend = useCallback(async () => {
    if (state) await sendCode(state.channel, false);
  }, [state, sendCode]);

  const submit = useCallback(
    async (code: string) => {
      if (!state) return;
      if (!CODE_PATTERN.test(code)) {
        patch({ error: "Enter the 6-digit code." });
        return;
      }
      patch({ busy: "verifying", error: null });
      try {
        await confirmChannel(state.channel.id, code);
        setState(null);
      } catch (e) {
        const failure = describeConfirmFailure(e);
        if (failure.kind === "invalid_code") {
          const left =
            state.attemptsLeft === null ? null : state.attemptsLeft - 1;
          patch({
            busy: null,
            attemptsLeft: left,
            error:
              left === null
                ? failure.message
                : `${failure.message} ${left} ${left === 1 ? "attempt" : "attempts"} left.`,
          });
        } else if (failure.kind === "restart") {
          patch({ mode: "restart", busy: null, error: failure.message });
        } else {
          patch({ busy: null, error: failure.message });
        }
      }
    },
    [state, confirmChannel, patch],
  );

  const cancel = useCallback(() => setState(null), []);

  return { state, start, submit, resend, cancel };
}

/** Single rule + MI-9 test replay (trigger bands, would-have-fired markers). */
export function useRuleController(id: string) {
  const rules = useRequest(() => alertsRepo.rules(), []);
  const rule = (rules.data ?? []).find((r) => r.id === id) ?? null;
  const test = useRuleTest(() => alertsRepo.testRule(id));
  return { rules, rule, ...test };
}

/** Shared MI-9 runner (rules + the uptime-monitor variant). */
export function useRuleTest(run: () => Promise<RuleTestResult>) {
  const [testResult, setTestResult] = useState<RuleTestResult | null>(null);
  const [testing, setTesting] = useState(false);
  const [testError, setTestError] = useState<string | null>(null);

  const runTest = useCallback(async () => {
    setTesting(true);
    setTestError(null);
    try {
      setTestResult(await run());
    } catch (e) {
      setTestError(e instanceof Error ? e.message : "test failed");
    } finally {
      setTesting(false);
    }
  }, [run]);

  return { testResult, testing, testError, runTest };
}
