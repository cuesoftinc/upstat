import { serverEnv } from "@/config/env";
import type { StatusPage } from "@/models/status";
import { TEST_MODE } from "./client";

/** Absolute API base for server-side fetches (relative bases can't be used here). */
function serverBase(): string {
  // TEST_MODE: the in-app mock server, reached over HTTP so it shares the
  // same store as the browser's requests.
  if (TEST_MODE) return `http://127.0.0.1:${process.env.PORT ?? 3000}/api/mock`;
  const origin = serverEnv().apiOrigin;
  if (!origin) throw new Error("API_URL is not configured");
  return origin;
}

/**
 * Server-side fetch for the public status page (system design §6.7).
 * - 200: the page
 * - 404: null (caller maps it to notFound())
 * - anything else, including network errors: throws, so ISR keeps serving the
 *   last good page and the error boundary covers a cold cache
 */
export async function fetchPublicStatus(
  slug: string,
): Promise<StatusPage | null> {
  const res = await fetch(
    `${serverBase()}/v1/status/${encodeURIComponent(slug)}`,
    // TEST_MODE: the mock store mutates between steps, so never cache there.
    TEST_MODE ? { cache: "no-store" } : { next: { revalidate: 30 } },
  );
  if (res.status === 404) return null;
  if (!res.ok) throw new Error(`status upstream failed: ${res.status}`);
  const body = await res.json();
  return (body.data ?? body) as StatusPage;
}
