import { jsonError, jsonOk, notFound } from "@/mocks/http";
import { getDb } from "@/mocks/store";

/**
 * POST /v1/channels/{id}/verify — flows/alert.md. Webhooks verify at once;
 * email channels "send" a code and stay unverified until
 * /verify/confirm accepts it. Degraded channels must be re-created
 * (verification_expired).
 */
export async function POST(
  _req: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const db = getDb();
  const channel = db.channels.find((c) => c.id === id);
  if (!channel) return notFound("channel");
  if (channel.health === "degraded") {
    return jsonError(
      422,
      "verification_expired",
      "verification window expired — recreate the channel",
    );
  }
  if (channel.kind === "email") {
    db.channelCodes[id] = { attempts: 0 };
    return jsonOk(channel);
  }
  channel.health = "verified";
  return jsonOk(channel);
}
