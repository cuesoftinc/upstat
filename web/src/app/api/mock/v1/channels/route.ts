import type { AlertChannel, ChannelInput } from "@/models";
import { jsonError, jsonOk, readJson } from "@/mocks/http";
import { getDb } from "@/mocks/store";
import { iso } from "@/lib/format";
import { newSigningSecret, nextId } from "@/mocks/util";

/** GET /v1/channels — alert channels (api.md §1a; pages.md B8). */
export async function GET() {
  return jsonOk(getDb().channels);
}

/** POST /v1/channels — create; starts unverified (flows/alert.md). */
export async function POST(req: Request) {
  const body = await readJson<ChannelInput>(req);
  const target = body?.target?.trim() ?? "";
  if (body?.kind === "webhook") {
    let url: URL | null = null;
    try {
      url = new URL(target);
    } catch {
      url = null;
    }
    if (!url || url.protocol !== "https:" || !url.hostname) {
      return jsonError(422, "invalid_target", "webhooks must be https URLs");
    }
  } else if (body?.kind === "email") {
    if (!/^[^\s@]+@[^\s@]+$/.test(target)) {
      return jsonError(422, "invalid_target", "email channels need an address");
    }
  } else {
    return jsonError(422, "bad_shape", "kind and target are required");
  }
  const name = body.name?.trim();
  const channel: AlertChannel = {
    id: nextId("ch"),
    kind: body.kind,
    ...(name ? { name } : {}),
    target,
    health: "unverified",
    created_at: iso(Date.now()),
  };
  getDb().channels.push(channel);
  // the secret is in this response only; reads never return it
  return jsonOk(
    channel.kind === "webhook"
      ? { ...channel, signing_secret: newSigningSecret() }
      : channel,
    201,
  );
}
