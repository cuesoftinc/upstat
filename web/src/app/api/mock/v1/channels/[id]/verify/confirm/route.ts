import { jsonError, notFound, readJson } from "@/mocks/http";
import { getDb } from "@/mocks/store";

/** The one code every mock email verification accepts. */
const MOCK_VERIFICATION_CODE = "123456";
const MAX_ATTEMPTS = 3;

/**
 * POST /v1/channels/{id}/verify/confirm — the mailed 6-digit code.
 * 204 verified · 422 invalid_code · 409 attempts_exhausted /
 * code_not_requested (the contract's error codes).
 */
export async function POST(
  req: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const db = getDb();
  const channel = db.channels.find((c) => c.id === id);
  if (!channel || channel.kind !== "email") return notFound("channel");
  const body = await readJson<{ code?: string }>(req);
  if (typeof body?.code !== "string" || !/^[0-9]{6}$/.test(body.code)) {
    return jsonError(
      422,
      "invalid_code",
      "enter the 6-digit verification code",
    );
  }
  const pending = db.channelCodes[id];
  if (!pending) {
    return jsonError(
      409,
      "code_not_requested",
      "request a verification code first",
    );
  }
  if (body.code !== MOCK_VERIFICATION_CODE) {
    pending.attempts += 1;
    if (pending.attempts >= MAX_ATTEMPTS) {
      delete db.channelCodes[id];
      return jsonError(
        409,
        "attempts_exhausted",
        "too many incorrect codes; request a new one",
      );
    }
    return jsonError(422, "invalid_code", "the verification code is incorrect");
  }
  delete db.channelCodes[id];
  channel.health = "verified";
  return new Response(null, { status: 204 });
}
