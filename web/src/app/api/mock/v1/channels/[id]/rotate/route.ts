import { jsonError, jsonOk, notFound } from "@/mocks/http";
import { getDb } from "@/mocks/store";
import { newSigningSecret } from "@/mocks/util";

/**
 * POST /v1/channels/{id}/rotate — a new webhook signing secret, returned
 * once. Like the API, verification starts over: the channel goes back to
 * unverified. 400 bad_shape for email channels.
 */
export async function POST(
  _req: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const db = getDb();
  const channel = db.channels.find((c) => c.id === id);
  if (!channel) return notFound("channel");
  if (channel.kind !== "webhook") {
    return jsonError(
      400,
      "bad_shape",
      "only webhook channels have a signing secret",
    );
  }
  channel.health = "unverified";
  channel.failure_note = undefined;
  delete db.channelCodes[id];
  return jsonOk({ ...channel, signing_secret: newSigningSecret() });
}
