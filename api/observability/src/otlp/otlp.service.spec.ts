import type { Forwarded } from "../collector/collector.service";
import type { IngestKey } from "../config-cache/config-cache.service";
import { ApiError } from "../errors/api-error";
import { OtlpService } from "./otlp.service";

const KEY = { id: "key-1", org_id: "org-1", quotas: {} } as IngestKey;
const BODY = Buffer.from("otlp");

interface Mocks {
  stamp: jest.Mock;
  add: jest.Mock;
  flushDue: jest.Mock;
  ingest: () => Promise<Forwarded>;
}

const setup = (status = 200, forwardError?: Error): Mocks => {
  const forward = jest.fn(async () => {
    if (forwardError) throw forwardError;
    return {
      status,
      body: Buffer.alloc(0),
      contentType: "application/x-protobuf",
    };
  });
  const stamp = jest.fn(async () => undefined);
  const add = jest.fn(async () => undefined);
  const flushDue = jest.fn(async () => undefined);
  const service = new OtlpService(
    { bytesPerSecond: 1000 } as never,
    {} as never,
    { take: jest.fn(async () => ({ ok: true, retryAfter: 1 })) } as never,
    { forward } as never,
    { add, flushDue } as never,
    { stamp } as never,
  );
  return {
    stamp,
    add,
    flushDue,
    ingest: () => service.ingest("logs", BODY, KEY, "application/x-protobuf"),
  };
};

describe("OtlpService ingest watermark wiring", () => {
  it("stamps accepted forwards before answering", async () => {
    const m = setup(200);
    await expect(m.ingest()).resolves.toMatchObject({ status: 200 });
    expect(m.stamp).toHaveBeenCalledTimes(1);
    expect(m.stamp).toHaveBeenCalledWith("org-1", "logs");
    expect(m.add).toHaveBeenCalledTimes(1);
    expect(m.flushDue).toHaveBeenCalledTimes(1);
  });

  it.each([500, 429])(
    "never stamps a collector refusal (%i)",
    async (status) => {
      const m = setup(status);
      await expect(m.ingest()).rejects.toBeInstanceOf(ApiError);
      expect(m.stamp).not.toHaveBeenCalled();
      expect(m.add).not.toHaveBeenCalled();
    },
  );

  it("never stamps when the collector is unreachable", async () => {
    const m = setup(0, new Error("collector down"));
    await expect(m.ingest()).rejects.toBeInstanceOf(ApiError);
    expect(m.stamp).not.toHaveBeenCalled();
  });

  it("does not stamp a 3xx/4xx that is not an accepted forward", async () => {
    const m = setup(302);
    await expect(m.ingest()).resolves.toMatchObject({ status: 302 });
    expect(m.stamp).not.toHaveBeenCalled();
    expect(m.add).not.toHaveBeenCalled();
  });
});
