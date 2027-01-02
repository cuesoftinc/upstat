"use client";

import { useRouter, useSearchParams } from "next/navigation";
import { useEffect, useRef, useState } from "react";
import { AlertChannelCard } from "@/components/ui/AlertChannelCard";
import { AlertFeedRow } from "@/components/ui/AlertFeedRow";
import { AlertRuleCard } from "@/components/ui/AlertRuleCard";
import { RequestError } from "@/components/ui/RequestError";
import { Skeleton } from "@/components/ui/Skeleton";
import { VerifyChannelModal } from "@/components/ui/VerifyChannelModal";
import { AddChannelForm } from "@/components/ui/AddChannelForm";
import { SigningSecretReveal } from "@/components/ui/SigningSecretReveal";
import type { AlertChannel, AlertEvent, AlertRule } from "@/models";
import {
  MONITOR_STATE_GROUPS,
  groupRulesByState,
  useAlertsController,
  useChannelVerification,
  useRuleTest,
} from "@/controllers/alerts";
import { clsx } from "clsx";
import { DeclareIncidentModal } from "../incidents/DeclareIncidentModal";
import { RuleEditor, type RuleInput } from "./rule-editor";
import { ReplayPanel } from "../replay-panel";
import { GatedButton } from "@/components/ui/GatedButton";
import { usePermissions } from "@/controllers/permissions";

/**
 * B8 Monitors (Figma 130:2621) — rules list + notification channels +
 * triggered feed (MI-14); inline rule editor with MI-9 test replay.
 */
export default function MonitorsPage() {
  const perms = usePermissions();
  const router = useRouter();
  const ctrl = useAlertsController();
  const verification = useChannelVerification(ctrl);
  const [newSecret, setNewSecret] = useState<AlertChannel | null>(null);
  // reactive search params — reading window.location races client navigation
  const searchParams = useSearchParams();
  const ruleParam = searchParams.get("rule");
  const [selectedId, setSelectedId] = useState<string | null>(ruleParam);
  // B8 grouped-by-state view [Decided 2026-07-20] — URL-addressable per the
  // §1 query duality rule (?view=state)
  const [view, setView] = useState<"list" | "state">(
    searchParams.get("view") === "state" ? "state" : "list",
  );
  const setViewMode = (next: "list" | "state") => {
    setView(next);
    const params = new URLSearchParams(window.location.search);
    if (next === "state") params.set("view", "state");
    else params.delete("view");
    const qs = params.toString();
    window.history.replaceState(
      null,
      "",
      `${window.location.pathname}${qs ? `?${qs}` : ""}`,
    );
  };
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  // pages.md B9 [Specified]: declare-incident reachable FROM an alert row
  const [declareFrom, setDeclareFrom] = useState<AlertEvent | null>(null);

  const rules = ctrl.rules.data ?? [];
  const selected = rules.find((r) => r.id === selectedId) ?? rules[0] ?? null;
  const { testResult, testing, runTest } = useRuleTest(async () => {
    if (!selected) throw new Error("no rule selected");
    return ctrl.testRule(selected.id);
  });

  // Frame 130:2621: the threshold test replay renders INLINE in the edit
  // panel — auto-run it whenever the selected rule changes ("Test rule"
  // re-runs it). runTest's identity changes per render; keep the latest
  // in a ref so the replay effect keys on the rule alone.
  const runTestRef = useRef(runTest);
  useEffect(() => {
    runTestRef.current = runTest;
  });
  const selectedRuleId = selected?.id ?? null;
  useEffect(() => {
    if (selectedRuleId) void runTestRef.current();
  }, [selectedRuleId]);

  const save = async (input: RuleInput) => {
    if (!selected) return;
    setSaving(true);
    setSaveError(null);
    try {
      await ctrl.updateRule(selected.id, input);
    } catch (e) {
      setSaveError(e instanceof Error ? e.message : "could not save the rule");
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="flex flex-col gap-5 px-6 py-5" data-testid="monitors-page">
      <header className="flex items-center justify-between">
        <h1 className="text-[20px] font-semibold">Monitors</h1>
        <GatedButton
          denied={perms.denied("monitor.create")}
          onClick={() => router.push("/dashboard/monitors/new")}
          data-testid="new-monitor"
        >
          New monitor
        </GatedButton>
      </header>

      <div className="grid grid-cols-1 gap-6 xl:grid-cols-[minmax(320px,1fr)_minmax(0,2fr)]">
        <div className="flex min-w-0 flex-col gap-6">
          <section aria-labelledby="rules-heading">
            <header className="mb-3 flex items-center justify-between gap-3">
              <h2 id="rules-heading" className="text-[16px] font-semibold">
                Rules
              </h2>
              {/* B8 [Decided 2026-07-20]: the monitors list gains a
                  group-by-state view — Triggered / Warn / OK / No data /
                  Muted with counts */}
              <div
                role="group"
                aria-label="Rules view"
                className="flex overflow-hidden rounded-(--radius) border border-border"
              >
                {(
                  [
                    { key: "list", label: "List" },
                    { key: "state", label: "By state" },
                  ] as const
                ).map(({ key, label }) => (
                  <button
                    key={key}
                    type="button"
                    aria-pressed={view === key}
                    data-testid={`rules-view-${key}`}
                    onClick={() => setViewMode(key)}
                    className={clsx(
                      "px-2 py-1 text-[12px] font-medium transition-colors duration-[var(--duration-fast)]",
                      view === key
                        ? "bg-bg-elev text-text"
                        : "text-text-2 hover:text-text",
                    )}
                  >
                    {label}
                  </button>
                ))}
              </div>
            </header>
            {ctrl.rules.loading ? (
              // frames reserve the hydrated AlertRuleCard footprints (CLS);
              // count/gap mirror the seeded list construction
              <div className="flex flex-col gap-3">
                {Array.from({ length: 5 }, (_, i) => (
                  <Skeleton
                    key={i}
                    kind="frame"
                    className="h-(--widget-h-rule)"
                  />
                ))}
              </div>
            ) : ctrl.rules.error ? (
              <RequestError
                error={ctrl.rules.error}
                onRetry={ctrl.rules.reload}
                what="monitor rules"
              />
            ) : rules.length === 0 ? (
              <p className="rounded-(--radius) border border-border bg-bg-elev p-6 text-[13px] text-text-2">
                No monitor rules yet — create one on any signal.
              </p>
            ) : rules.length === 0 ? (
              <p className="rounded-(--radius) border border-border bg-bg-elev p-6 text-[13px] text-text-2">
                No monitor rules yet — create one on any signal.
              </p>
            ) : view === "state" ? (
              <div className="flex flex-col gap-5" data-testid="rules-by-state">
                {MONITOR_STATE_GROUPS.map(({ key, label }) => {
                  const bucket = groupRulesByState(rules)[key];
                  return (
                    <section
                      key={key}
                      aria-labelledby={`rules-group-${key}`}
                      data-testid={`rules-group-${key}`}
                    >
                      <h3
                        id={`rules-group-${key}`}
                        className="mb-2 flex items-baseline gap-2 text-[12px] font-semibold uppercase tracking-wide text-text-2"
                      >
                        {label}
                        <span
                          data-testid={`rules-count-${key}`}
                          className="font-data font-normal tabular-nums"
                        >
                          {bucket.length}
                        </span>
                      </h3>
                      {bucket.length === 0 ? (
                        <p className="text-[12px] text-text-2">None</p>
                      ) : (
                        <RuleList
                          rules={bucket}
                          label={`${label} rules`}
                          selectedId={selected?.id ?? null}
                          onSelect={setSelectedId}
                        />
                      )}
                    </section>
                  );
                })}
              </div>
            ) : (
              <RuleList
                rules={rules}
                label="Rules"
                selectedId={selected?.id ?? null}
                onSelect={setSelectedId}
              />
            )}
          </section>

          <section aria-labelledby="channels-heading">
            <h2
              id="channels-heading"
              className="mb-3 text-[16px] font-semibold"
            >
              Notification channels
            </h2>
            {ctrl.channels.loading ? (
              <div className="flex flex-col gap-3">
                {Array.from({ length: 3 }, (_, i) => (
                  <Skeleton
                    key={i}
                    kind="frame"
                    className="h-(--widget-h-channel)"
                  />
                ))}
              </div>
            ) : ctrl.channels.error ? (
              <RequestError
                error={ctrl.channels.error}
                onRetry={ctrl.channels.reload}
                what="notification channels"
              />
            ) : (
              <ul className="flex flex-col gap-3" aria-label="Channels">
                {(ctrl.channels.data ?? []).map((channel) => (
                  <li key={channel.id}>
                    <AlertChannelCard
                      verifyDenied={perms.denied("channel.verify")}
                      deleteDenied={perms.denied("channel.delete")}
                      channel={channel}
                      onVerify={
                        channel.health === "unverified"
                          ? () => void verification.start(channel)
                          : undefined
                      }
                      onDelete={() => void ctrl.removeChannel(channel.id)}
                    />
                  </li>
                ))}
              </ul>
            )}
            <div className="mt-3 flex flex-col gap-3">
              <AddChannelForm
                onCreate={ctrl.createChannel}
                onCreated={(created) => {
                  if (created.signing_secret) setNewSecret(created);
                }}
                denied={perms.denied("channel.create")}
              />
              {newSecret?.signing_secret && (
                <SigningSecretReveal
                  channel={newSecret}
                  secret={newSecret.signing_secret}
                  onDismiss={() => setNewSecret(null)}
                />
              )}
            </div>
          </section>

          <section aria-labelledby="triggered-heading">
            <h2
              id="triggered-heading"
              className="mb-3 text-[16px] font-semibold"
            >
              Triggered
            </h2>
            {ctrl.feed.loading ? (
              <div className="flex flex-col">
                {Array.from({ length: 6 }, (_, i) => (
                  <Skeleton
                    key={i}
                    kind="frame"
                    className="h-(--widget-h-feed-row) rounded-none border-x-0 border-t-0"
                  />
                ))}
              </div>
            ) : ctrl.feed.error ? (
              <RequestError
                error={ctrl.feed.error}
                onRetry={ctrl.feed.reload}
                what="triggered alerts"
              />
            ) : (ctrl.feed.data ?? []).length === 0 ? (
              <p className="text-[13px] text-text-2">
                Quiet — nothing has triggered.
              </p>
            ) : (
              <ul aria-label="Triggered feed">
                {(ctrl.feed.data ?? []).map((event) => (
                  <li key={event.id}>
                    {/* clicking an active alert opens declare-incident
                        prefilled (pages.md B9 [Specified]) */}
                    <AlertFeedRow
                      event={event}
                      onClick={
                        event.sev === "resolved" ||
                        perms.denied("incident.declare")
                          ? undefined
                          : () => setDeclareFrom(event)
                      }
                    />
                  </li>
                ))}
              </ul>
            )}
          </section>
        </div>

        <section
          aria-labelledby="editor-heading"
          // self-start: the frame (130:2621) shows the editor panel at
          // content height while the rules column runs on below it — the
          // default grid stretch left ~650px of empty panel under the form
          className={clsx(
            "min-w-0 self-start rounded-(--radius) border border-border bg-bg-elev p-5",
            // the editor auto-selects rules[0] once loaded — while loading,
            // reserve the form's footprint so the panel doesn't grow into
            // place (CLS); loaded content stands at this height on its own
            ctrl.rules.loading && "min-h-(--widget-h-editor)",
          )}
        >
          {ctrl.rules.loading ? (
            <div className="flex flex-col gap-4" aria-hidden="true">
              <Skeleton kind="line" className="w-64" />
              <Skeleton kind="panel-axis" style={{ height: 200 }} />
            </div>
          ) : selected ? (
            <>
              <h2
                id="editor-heading"
                className="mb-4 text-[16px] font-semibold"
              >
                Edit rule — {selected.name}
              </h2>
              <RuleEditor
                key={selected.id}
                signal={selected.signal}
                initial={selected}
                channels={ctrl.channels.data ?? []}
                saving={saving}
                onSave={save}
                onTest={() => void runTest()}
                testing={testing}
                queryOptions={rules
                  .filter((r) => r.signal === selected.signal)
                  .map((r) => r.query_string)}
                replay={
                  testResult ? (
                    <ReplayPanel
                      result={testResult}
                      title={`replay — ${selected.name}`}
                    />
                  ) : (
                    <Skeleton kind="panel-axis" style={{ height: 200 }} />
                  )
                }
                error={saveError}
              />
            </>
          ) : (
            <p className="text-[13px] text-text-2">Select a rule to edit it.</p>
          )}
        </section>
      </div>

      <DeclareIncidentModal
        open={declareFrom !== null}
        onClose={() => setDeclareFrom(null)}
        initialTitle={
          declareFrom
            ? `${declareFrom.monitor_name} — ${declareFrom.message}`
            : ""
        }
        initialSev={declareFrom?.sev === "sev1" ? "1" : "2"}
      />
      {verification.state && (
        <VerifyChannelModal
          open
          target={verification.state.channel.target}
          mode={verification.state.mode}
          busy={verification.state.busy}
          error={verification.state.error}
          notice={verification.state.notice}
          onSubmit={(code) => void verification.submit(code)}
          onResend={() => void verification.resend()}
          onClose={verification.cancel}
        />
      )}
    </div>
  );
}

/** The rules list body — shared by the flat and grouped (B8) views. */
function RuleList({
  rules,
  label,
  selectedId,
  onSelect,
}: {
  rules: AlertRule[];
  label: string;
  selectedId: string | null;
  onSelect: (id: string) => void;
}) {
  return (
    <ul className="flex flex-col gap-3" aria-label={label}>
      {rules.map((rule) => (
        <li key={rule.id} data-testid={`rule-${rule.id}`}>
          <AlertRuleCard
            rule={rule}
            onClick={() => onSelect(rule.id)}
            className={selectedId === rule.id ? "border-brand" : undefined}
          />
        </li>
      ))}
    </ul>
  );
}
