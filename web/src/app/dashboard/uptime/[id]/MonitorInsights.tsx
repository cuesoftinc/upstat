"use client";

import { clsx } from "clsx";
import Link from "next/link";
import { Button } from "@/components/ui/Button";
import { Skeleton } from "@/components/ui/Skeleton";
import { useMonitorInsightsController } from "@/controllers/monitors";

/** Severity tints; an unknown severity stays neutral. */
const SEVERITY_CLASS: Record<string, string> = {
  critical: "bg-crit/14 text-crit-text",
  high: "bg-crit/14 text-crit-text",
  medium: "bg-warn/14 text-warn-text",
};

/** Absolute UTC time, so an old insight never reads as current. */
const generatedAt = new Intl.DateTimeFormat("en-GB", {
  dateStyle: "medium",
  timeStyle: "short",
  timeZone: "UTC",
});

export function MonitorInsights({ monitorId }: { monitorId: string }) {
  const insights = useMonitorInsightsController(monitorId);

  return (
    <section
      aria-labelledby="insight-heading"
      className="rounded-(--radius) border border-border bg-bg-elev p-4"
    >
      <h2 id="insight-heading" className="mb-2 text-[16px] font-semibold">
        Insight
      </h2>
      {insights.loading ? (
        <div role="status">
          <span className="sr-only">Loading insights</span>
          <Skeleton kind="line" />
        </div>
      ) : insights.error ? (
        <div role="alert" className="space-y-2">
          <p className="text-[13px] text-text-2">
            Insights could not be loaded.
          </p>
          <Button kind="quiet" onClick={() => void insights.reload()}>
            Retry insights
          </Button>
        </div>
      ) : !insights.data?.length ? (
        <p className="text-[13px] text-text-2">
          No insights yet for this monitor.
        </p>
      ) : (
        <>
          <ul className="space-y-4">
            {insights.data.map((insight) => (
              <li key={insight.id} className="space-y-2">
                <h3 className="text-[13px] font-medium text-text">
                  {insight.summary}
                </h3>
                <p className="flex items-center gap-2 text-[11px] text-text-2">
                  <span
                    className={clsx(
                      "rounded-(--radius) px-1.5 py-0.5 font-medium",
                      SEVERITY_CLASS[insight.severity] ??
                        "border border-border text-text-2",
                    )}
                  >
                    Severity: {insight.severity}
                  </span>
                  <time dateTime={insight.generated_at}>
                    {generatedAt.format(new Date(insight.generated_at))} UTC
                  </time>
                </p>
                {insight.narrative && (
                  <p className="whitespace-pre-wrap text-[13px] leading-[1.45] text-text-2">
                    {insight.narrative}
                  </p>
                )}
                {insight.recommended_action && (
                  <p className="text-[13px] text-text-2">
                    Recommended action — {insight.recommended_action}
                  </p>
                )}
              </li>
            ))}
          </ul>
          <Link
            href="/dashboard/monitors/new?signal=trace"
            className="mt-3 inline-block text-[13px] text-brand-text hover:underline"
          >
            Create a latency monitor from this insight →
          </Link>
        </>
      )}
    </section>
  );
}
