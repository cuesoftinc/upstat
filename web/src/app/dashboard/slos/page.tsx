"use client";
import { RequestError } from "@/components/ui/RequestError";
import { useState } from "react";
import { Input } from "@/components/ui/Input";
import { SLOCard } from "@/components/ui/SLOCard";
import { Select } from "@/components/ui/Select";
import { Skeleton } from "@/components/ui/Skeleton";
import { Button } from "@/components/ui/Button";
import type { SliSource } from "@/models";
import { useMonitorsController } from "@/controllers/monitors";
import { GatedButton } from "@/components/ui/GatedButton";
import { usePermissions } from "@/controllers/permissions";
import {
  BurnRuleError,
  burnWindowsOf,
  useSlosController,
} from "@/controllers/slos";
import type { Slo } from "@/models";

const WINDOWS = ["30d", "7d", "90d"];

const SLI_KINDS: { value: SliSource; label: string }[] = [
  { value: "check", label: "uptime check" },
  { value: "metric_ratio", label: "metric ratio" },
  { value: "latency", label: "latency" },
];

/** The inline edit form's working copy of one SLO. */
interface SloDraft {
  id: string;
  sli_source: SliSource;
  target: string;
  window: string;
  saving: boolean;
  error: string | null;
}

/** Parses a target like "99.9" or "99.9%"; null unless 0 < target < 100. */
function parseTarget(raw: string): number | null {
  const n = Number(raw.replace("%", ""));
  return Number.isFinite(n) && n > 0 && n < 100 ? n : null;
}

/**
 * B10 SLOs (Figma 131:3110) — SLOCard grid (healthy/burning/exhausted,
 * MI-15) + the Define SLO panel (SLI source · target · rolling window).
 */
export default function SlosPage() {
  const {
    data,
    loading,
    error: loadError,
    reload,
    create,
    update,
    createBurnRules,
    rules: burnRuleList,
  } = useSlosController();
  const [burn, setBurn] = useState<
    Record<string, { busy: boolean; created: string[]; message: string | null }>
  >({});
  const monitors = useMonitorsController();
  const [source, setSource] = useState<string | null>(null);
  const [target, setTarget] = useState("99.9");
  const [window_, setWindow] = useState("30d");
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [defineOpen, setDefineOpen] = useState(true);
  const [draft, setDraft] = useState<SloDraft | null>(null);
  const perms = usePermissions();

  /** Burn windows that exist for an SLO: from the loaded rules (survives a
   *  reload) plus any created by this page session. */
  const existingWindows = (slo: Slo) => [
    ...new Set([
      ...burnWindowsOf(slo, burnRuleList.data ?? []),
      ...(burn[slo.id]?.created ?? []),
    ]),
  ];
  const rulesReady = burnRuleList.data !== null && !burnRuleList.loading;

  /** Creates the burn-rate pair for one SLO. Blocks re-entry while running,
   *  and a retry after a partial failure creates only the missing window. */
  const makeBurnRules = async (slo: Slo) => {
    if (burn[slo.id]?.busy || !rulesReady) return;
    const prior = existingWindows(slo);
    setBurn((b) => ({
      ...b,
      [slo.id]: { busy: true, created: prior, message: null },
    }));
    try {
      const created = await createBurnRules(slo, undefined, prior);
      setBurn((b) => ({
        ...b,
        [slo.id]: { busy: false, created, message: null },
      }));
    } catch (err) {
      const created = err instanceof BurnRuleError ? err.created : prior;
      const reason = err instanceof Error ? err.message : "unknown error";
      const failed =
        err instanceof BurnRuleError
          ? `${err.failed} monitor`
          : "burn-rate monitors";
      const note = created.length
        ? `The ${created.join(" and ")} monitor was created; retry creates only the missing one.`
        : "Nothing was created.";
      setBurn((b) => ({
        ...b,
        [slo.id]: {
          busy: false,
          created,
          message: `Could not create the ${failed} (${reason}). ${note}`,
        },
      }));
    } finally {
      void burnRuleList.reload();
    }
  };

  const startEdit = (slo: Slo) =>
    setDraft({
      id: slo.id,
      sli_source: slo.sli_source,
      target: String(slo.target),
      window: slo.window,
      saving: false,
      error: null,
    });

  /** Saves the inline edit; the API applies the same rules as create. */
  const saveEdit = async () => {
    if (!draft || draft.saving) return;
    const targetNum = parseTarget(draft.target);
    if (targetNum === null) {
      setDraft({
        ...draft,
        error: "Target must be a percentage below 100, e.g. 99.9.",
      });
      return;
    }
    setDraft({ ...draft, saving: true, error: null });
    try {
      await update(draft.id, {
        sli_source: draft.sli_source,
        target: targetNum,
        window: draft.window,
      });
      setDraft(null);
    } catch (e) {
      setDraft(
        (d) =>
          d && {
            ...d,
            saving: false,
            error: e instanceof Error ? e.message : "Could not save the SLO.",
          },
      );
    }
  };

  const sourceOptions = [
    ...(monitors.data ?? [])
      .filter((m) => m.active)
      .map((m) => ({
        value: `check:${m.name}`,
        label: `uptime check: ${m.name}`,
      })),
    {
      value: "metric_ratio:good/total",
      label: "metric ratio: good ÷ total events",
    },
    { value: "latency:p95<800ms", label: "latency: p95 under threshold" },
  ];

  const submit = async () => {
    if (!source) {
      setError("Pick an SLI source.");
      return;
    }
    const targetNum = parseTarget(target);
    if (targetNum === null) {
      setError("Target must be a percentage below 100, e.g. 99.9.");
      return;
    }
    const [kind, name] = source.split(":");
    setCreating(true);
    setError(null);
    try {
      await create({
        name:
          kind === "check"
            ? `${name} availability`
            : kind === "latency"
              ? `Latency SLO (${name})`
              : `Ratio SLO (${name})`,
        sli_source: kind as SliSource,
        target: targetNum,
        window: window_,
      });
      setSource(null);
      setTarget("99.9");
    } catch (e) {
      setError(e instanceof Error ? e.message : "Could not create the SLO.");
    } finally {
      setCreating(false);
    }
  };

  return (
    <div data-testid="slos" className="flex flex-col gap-6 px-6 py-5">
      <header className="flex items-center justify-between">
        <h1 className="text-[20px] font-semibold">SLOs</h1>
        <GatedButton
          onClick={() => setDefineOpen(true)}
          data-testid="new-slo"
          denied={perms.denied("slo.create")}
        >
          New SLO
        </GatedButton>
      </header>

      {loading ? (
        <div className="grid gap-4 md:grid-cols-3">
          {Array.from({ length: 3 }, (_, i) => (
            <Skeleton key={i} kind="value" />
          ))}
        </div>
      ) : loadError ? (
        <RequestError error={loadError} onRetry={reload} what="SLOs" />
      ) : (data ?? []).length === 0 ? (
        <section
          aria-label="No SLOs"
          className="rounded-(--radius) border border-border bg-bg-elev p-6 text-[13px] leading-[1.45] text-text-2"
        >
          No SLOs yet — define one below; burn-rate monitors are one click away
          once it exists.
        </section>
      ) : (
        <ul className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
          {(data ?? []).map((slo) => (
            <li key={slo.id} className="min-w-0">
              <SLOCard
                slo={slo}
                burnRulesBusy={(burn[slo.id]?.busy ?? false) || !rulesReady}
                burnRulesDenied={perms.denied("monitor.create")}
                burnRulesDone={existingWindows(slo).length >= 2}
                burnRulesMessage={
                  burn[slo.id]?.message ??
                  (burnRuleList.error
                    ? "Could not check existing burn-rate monitors. Reload the page to try again."
                    : null)
                }
                onCreateBurnRules={(s) => void makeBurnRules(s)}
              />
              {draft?.id === slo.id ? (
                <form
                  aria-label={`Edit ${slo.name}`}
                  className="mt-2 flex flex-col gap-3 rounded-(--radius) border border-border bg-bg-elev p-3"
                  onSubmit={(e) => {
                    e.preventDefault();
                    void saveEdit();
                  }}
                >
                  <label className="flex flex-col gap-1 text-[13px]">
                    <span className="text-text-2">SLI source</span>
                    <Select
                      options={SLI_KINDS}
                      value={draft.sli_source}
                      onValueChange={(v) =>
                        setDraft({ ...draft, sli_source: v as SliSource })
                      }
                      aria-label="Edit SLI source"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-[13px]">
                    <span className="text-text-2">Target</span>
                    <Input
                      value={draft.target}
                      onChange={(e) =>
                        setDraft({ ...draft, target: e.target.value })
                      }
                      aria-label="Edit target"
                      data-testid="edit-slo-target"
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-[13px]">
                    <span className="text-text-2">Window</span>
                    <Select
                      options={[...new Set([...WINDOWS, draft.window])].map(
                        (w) => ({ value: w, label: `${w} rolling` }),
                      )}
                      value={draft.window}
                      onValueChange={(w) => setDraft({ ...draft, window: w })}
                      aria-label="Edit window"
                    />
                  </label>
                  {draft.error && (
                    <p role="alert" className="text-[13px] text-crit">
                      {draft.error}
                    </p>
                  )}
                  <div className="flex gap-2">
                    <Button
                      type="submit"
                      size="sm"
                      disabled={draft.saving}
                      data-testid="save-slo"
                    >
                      {draft.saving ? "Saving…" : "Save"}
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      kind="quiet"
                      disabled={draft.saving}
                      onClick={() => setDraft(null)}
                    >
                      Cancel
                    </Button>
                  </div>
                </form>
              ) : (
                <GatedButton
                  size="sm"
                  kind="quiet"
                  className="mt-2"
                  onClick={() => startEdit(slo)}
                  data-testid="edit-slo"
                  denied={perms.denied("slo.edit")}
                >
                  Edit
                </GatedButton>
              )}
            </li>
          ))}
        </ul>
      )}

      {defineOpen && (
        <section
          aria-labelledby="define-slo-heading"
          className="flex flex-col gap-4 rounded-(--radius) border border-border bg-bg-elev p-5"
        >
          <h2 id="define-slo-heading" className="text-[16px] font-semibold">
            Define SLO
          </h2>
          <form
            className="grid items-end gap-4 md:grid-cols-3"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <label className="flex flex-col gap-1 text-[13px]">
              <span className="text-text-2">SLI source</span>
              <Select
                options={sourceOptions}
                value={source}
                onValueChange={setSource}
                placeholder="pick a signal…"
                aria-label="SLI source"
              />
            </label>
            <label className="flex flex-col gap-1 text-[13px]">
              <span className="text-text-2">Target</span>
              <Input
                value={target}
                onChange={(e) => setTarget(e.target.value)}
                placeholder="99.9%"
                aria-label="Target"
                data-testid="slo-target"
              />
            </label>
            <label className="flex flex-col gap-1 text-[13px]">
              <span className="text-text-2">Window</span>
              <Select
                options={WINDOWS.map((w) => ({
                  value: w,
                  label: `${w} rolling`,
                }))}
                value={window_}
                onValueChange={setWindow}
                aria-label="Window"
              />
            </label>
            <div className="md:col-span-3">
              {error && (
                <p role="alert" className="mb-2 text-[13px] text-crit">
                  {error}
                </p>
              )}
              <GatedButton
                type="submit"
                disabled={creating}
                data-testid="create-slo"
                denied={perms.denied("slo.create")}
              >
                {creating ? "Creating…" : "Create SLO"}
              </GatedButton>
            </div>
          </form>
        </section>
      )}
    </div>
  );
}
