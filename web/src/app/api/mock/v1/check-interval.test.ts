import { beforeEach, describe, expect, it } from "vitest";
import { getDb, resetDb } from "@/mocks/store";
import { PATCH as patchMonitor } from "./monitors/[id]/route";
import { POST as createMonitor } from "./monitors/route";
import { PATCH as patchSynthetic } from "./synthetics/[id]/route";
import { POST as createSynthetic } from "./synthetics/route";

beforeEach(() => resetDb());

const request = (body: unknown) =>
  new Request("http://mock", { method: "POST", body: JSON.stringify(body) });
const params = (id: string) => ({ params: Promise.resolve({ id }) });

const newMonitor = { name: "Interval test", target: "https://example.com/" };
const newSynthetic = {
  name: "Docs flow",
  kind: "multi_step",
  steps: [{ kind: "http", method: "GET", url: "https://example.com/" }],
};

const expectInvalidInterval = async (response: Response) => {
  expect(response.status).toBe(422);
  expect((await response.json()).error.code).toBe("invalid_interval");
};

describe.each([30, 59, 86401])("interval of %i s", (interval_seconds) => {
  it("is rejected when creating a monitor", async () => {
    await expectInvalidInterval(
      await createMonitor(request({ ...newMonitor, interval_seconds })),
    );
  });

  it("is rejected when updating a monitor, which stays unchanged", async () => {
    const before = structuredClone(getDb().monitors[0]);
    await expectInvalidInterval(
      await patchMonitor(
        request({ name: "Renamed", interval_seconds }),
        params(before.id),
      ),
    );
    expect(getDb().monitors[0]).toEqual(before);
  });

  it("is rejected when creating a synthetic check", async () => {
    await expectInvalidInterval(
      await createSynthetic(request({ ...newSynthetic, interval_seconds })),
    );
  });

  it("is rejected when updating a synthetic check", async () => {
    const before = structuredClone(getDb().synthetics[0]);
    await expectInvalidInterval(
      await patchSynthetic(request({ interval_seconds }), params(before.id)),
    );
    expect(getDb().synthetics[0]).toEqual(before);
  });
});

it.each([60, 86400])("accepts the %i s bound", async (interval_seconds) => {
  const monitor = getDb().monitors[0];
  const synthetic = getDb().synthetics[0];
  const responses = [
    await createMonitor(request({ ...newMonitor, interval_seconds })),
    await patchMonitor(request({ interval_seconds }), params(monitor.id)),
    await createSynthetic(request({ ...newSynthetic, interval_seconds })),
    await patchSynthetic(request({ interval_seconds }), params(synthetic.id)),
  ];
  for (const response of responses) {
    expect(response.ok).toBe(true);
    expect((await response.json()).interval_seconds).toBe(interval_seconds);
  }
});
