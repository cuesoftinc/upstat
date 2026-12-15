import { notFound } from "next/navigation";
import { BrandMark } from "@/components/ui/BrandMark";
import { IncidentHistoryEntry } from "@/components/ui/IncidentHistoryEntry";
import { StatusPageComponentRow } from "@/components/ui/StatusPageComponentRow";
import { StatusPageHeader } from "@/components/ui/StatusPageHeader";
import { UptimeCard } from "@/components/ui/UptimeCard";
import { monitorPillStatus } from "@/controllers/monitor-status";
import { loadPublicStatusPage } from "@/controllers/status-server";
import { env } from "@/config/env";

/** ISR window, kept in step with the API's max-age=30 (§6.7). */
export const revalidate = 30;
/** No slugs are known at build time; pages are generated on first visit and then cached (ISR). */

/**
 * ISR: no slugs are known at build time, so pages are generated on first
 * visit and then cached. TEST_MODE builds skip this and render per request,
 * because the mock store changes between e2e steps and its fetch is no-store,
 * which can't run inside an ISR route.
 */
export const generateStaticParams = env.testMode ? undefined : () => [];

/**
 * Public status page (Figma 132:3530) — server-rendered with 30 s ISR so
 * incident-time traffic is absorbed by the cache. An unknown slug is a real
 * HTTP 404; an upstream failure falls through to error.tsx.
 */
export default async function StatusPage({
  params,
}: {
  params: Promise<{ slug: string }>;
}) {
  const { slug } = await params;
  const page = await loadPublicStatusPage(slug);
  if (!page) notFound();

  const first = page.components[0];

  return (
    <main
      id="main"
      tabIndex={-1}
      data-testid="status-page"
      className="mx-auto flex w-full max-w-[960px] flex-col gap-6 px-6 py-10"
    >
      <header className="flex flex-col gap-2">
        {/* bolt brand mark per frame 132:3530 (systemic adjudication
            2026-07-20 — the "U" tile is retired) */}
        <h1 className="flex items-center gap-2 text-[24px] font-semibold">
          <BrandMark glyphClassName="size-6" />
          {page.org_name.toLowerCase()} status
        </h1>
        {/* no subscribe affordance yet (pages.md B7 subscribe = Later) —
            the copy must not advertise one (dead-end copy, QA 2026-07-19) */}
        <p className="text-[13px] leading-[1.45] text-text-2">
          Live status for the {page.org_name.toLowerCase()} cloud — updates
          every 60s
        </p>
      </header>

      <StatusPageHeader
        overall={page.overall}
        lastUpdated={page.updated_at}
        updatedFormat="relative"
        updatedPlacement="banner"
      />

      <ul aria-label="Components" className="flex flex-col gap-2">
        {page.components.map((component) => (
          <li key={component.name}>
            <StatusPageComponentRow
              name={component.name}
              status={monitorPillStatus(component.status)}
              days={component.days}
              uptimePct={component.uptime_pct}
              layout="inline"
            />
          </li>
        ))}
      </ul>

      {first && (
        <section
          aria-label={`${first.name} 90 day history`}
          className="max-w-[420px]"
        >
          <UptimeCard
            name={`${first.name} — 90 day history`}
            days={first.days}
            uptimePct={first.uptime_pct}
            p95Ms={first.p95_ms ?? undefined}
          />
        </section>
      )}

      <section
        aria-labelledby="past-incidents-heading"
        className="flex flex-col gap-2"
      >
        <h2 id="past-incidents-heading" className="text-[16px] font-semibold">
          Past incidents
        </h2>
        {page.incidents.length === 0 ? (
          <p className="text-[13px] leading-[1.45] text-text-2">
            No incidents in the last 90 days.
          </p>
        ) : (
          page.incidents.map((incident) => (
            <IncidentHistoryEntry
              key={incident.key}
              title={`${incident.key} — ${incident.title}`}
              updates={incident.updates}
              variant="timeline"
            />
          ))
        )}
      </section>

      <footer className="border-t border-border pt-4 text-[12px] text-text-2">
        status.upstat.cuesoft.io/{page.slug} · powered by upstat
      </footer>
    </main>
  );
}
