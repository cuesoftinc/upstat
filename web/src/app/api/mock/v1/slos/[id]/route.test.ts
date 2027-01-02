import { beforeEach, describe, expect, it } from "vitest";
import { getDb, resetDb } from "@/mocks/store";
import { PATCH } from "./route";

const patch = (id: string, body: unknown) =>
  PATCH(
    new Request(`http://localhost/api/mock/v1/slos/${id}`, {
      method: "PATCH",
      body: JSON.stringify(body),
    }),
    { params: Promise.resolve({ id }) },
  );

describe("PATCH /v1/slos/{id} (mock)", () => {
  beforeEach(() => resetDb());

  it("edits target and window and keeps the other fields", async () => {
    const slo = getDb().slos[0];
    const res = await patch(slo.id, { target: 95, window: "7d" });
    expect(res.status).toBe(200);
    const body = await res.json();
    expect(body).toMatchObject({
      id: slo.id,
      name: slo.name,
      sli_source: slo.sli_source,
      target: 95,
      window: "7d",
    });
  });

  it("rejects what create rejects and leaves the SLO unchanged", async () => {
    const slo = getDb().slos[0];
    const before = { ...slo };
    for (const body of [
      { target: 100 },
      { target: 0 },
      { window: "weekly" },
      { sli_source: "uptime" },
      { name: " " },
    ]) {
      expect((await patch(slo.id, body)).status).toBe(422);
    }
    expect(getDb().slos[0]).toEqual(before);
  });

  it("answers 404 for an unknown SLO", async () => {
    expect((await patch("nope", { target: 95 })).status).toBe(404);
  });
});
