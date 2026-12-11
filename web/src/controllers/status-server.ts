import { fetchPublicStatus } from "@/models/repositories/status-server";

/**
 * Server-side loader for the public status page. Lives in controllers/ so
 * the view never imports the network layer (check:boundaries).
 * Returns null for an unknown slug; throws on an upstream failure.
 */
export function loadPublicStatusPage(slug: string) {
  return fetchPublicStatus(slug);
}
