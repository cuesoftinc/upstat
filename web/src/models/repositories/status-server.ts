import type { StatusPage } from "@/models/status";
const API_BASE = process.env.API_URL ?? process.env.NEXT_PUBLIC_API_URL ?? "";

/**
 * Server-side fetch for the public status page (system design §6.7).
 * - 200 → the page
 * - 404 → null (caller maps it to notFound())
 * - anything else, including network errors → throws, so ISR keeps serving the
 *   last good page and the error boundary covers a cold cache
 */
export async function fetchPublicStatus(
  slug: string,
): Promise<StatusPage | null> {
  const res = await fetch(`${API_BASE}/v1/status/${encodeURIComponent(slug)}`, {
    next: { revalidate: 30 },
  });
  if (res.status === 404) return null;
  if (!res.ok) throw new Error(`status upstream failed: ${res.status}`);
  const body = await res.json();
  return (body.data ?? body) as StatusPage; // tolerate the { data } envelope
}
