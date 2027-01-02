import type { Slo } from "@/models";
import { jsonError, jsonOk, notFound, readJson } from "@/mocks/http";
import { getDb } from "@/mocks/store";

const SLI_SOURCES = ["check", "metric_ratio", "latency"];

/** PATCH /v1/slos/{id} — edit in place; the merged SLO must pass the same
 *  rules as the real API (target strictly between 0 and 100, window like
 *  30d). Fields left out keep their value. */
export async function PATCH(
  req: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const db = getDb();
  const slo = db.slos.find((s) => s.id === id);
  if (!slo) return notFound("slo");
  const body =
    (await readJson<
      Partial<Pick<Slo, "name" | "sli_source" | "target" | "window">>
    >(req)) ?? {};
  const next = { ...slo, ...body };
  if (
    !next.name?.trim() ||
    !SLI_SOURCES.includes(next.sli_source) ||
    typeof next.target !== "number" ||
    !(next.target > 0 && next.target < 100) ||
    !/^[1-9][0-9]?d$/.test(next.window)
  ) {
    return jsonError(
      422,
      "bad_shape",
      "name, sli_source, a target between 0 and 100 and a window like 30d are required",
    );
  }
  Object.assign(slo, {
    name: next.name.trim(),
    sli_source: next.sli_source,
    target: next.target,
    window: next.window,
  });
  return jsonOk(slo);
}

export async function DELETE(
  _req: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const db = getDb();
  const idx = db.slos.findIndex((s) => s.id === id);
  if (idx === -1) return notFound("slo");
  db.slos.splice(idx, 1);
  return new Response(null, { status: 204 });
}
