import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fetchPublicStatus } from "./status-server";
vi.mock("./client", () => ({ TEST_MODE: false }));

const page = {
  slug: "demo",
  org_name: "Demo",
  overall: "operational",
  updated_at: "2026-01-01T00:00:00Z",
  components: [],
  incidents: [],
};

function stubFetch(result: Response | Error) {
  const fn = vi.fn<(url: string, init?: RequestInit) => Promise<Response>>(
    async () => {
      if (result instanceof Error) throw result;
      return result;
    },
  );
  vi.stubGlobal("fetch", fn);
  return fn;
}

beforeEach(() => {
  vi.stubEnv("API_URL", "http://api.test");
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});

describe("fetchPublicStatus", () => {
  it("returns the page on 200 and caches for 30s", async () => {
    const fetchMock = stubFetch(
      new Response(JSON.stringify(page), { status: 200 }),
    );
    await expect(fetchPublicStatus("demo")).resolves.toEqual(page);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [
      string,
      RequestInit,
    ];
    expect(url).toBe("http://api.test/v1/status/demo");
    expect(init).toEqual({ next: { revalidate: 30 } });
  });

  it("unwraps a { data } envelope", async () => {
    stubFetch(new Response(JSON.stringify({ data: page }), { status: 200 }));
    await expect(fetchPublicStatus("demo")).resolves.toEqual(page);
  });

  it("returns null on 404 so the caller can notFound()", async () => {
    stubFetch(new Response("{}", { status: 404 }));
    await expect(fetchPublicStatus("nope")).resolves.toBeNull();
  });

  it("throws on any other non-OK response", async () => {
    stubFetch(new Response("{}", { status: 500 }));
    await expect(fetchPublicStatus("demo")).rejects.toThrow(
      "status upstream failed: 500",
    );
  });

  it("propagates network errors", async () => {
    stubFetch(new TypeError("fetch failed"));
    await expect(fetchPublicStatus("demo")).rejects.toThrow("fetch failed");
  });

  it("encodes the slug in the request URL", async () => {
    const fetchMock = stubFetch(new Response("{}", { status: 404 }));
    await fetchPublicStatus("a/b");
    expect(String(fetchMock.mock.calls[0]?.[0])).toContain("/v1/status/a%2Fb");
  });

  it("targets the in-app mock and skips the cache in TEST_MODE", async () => {
    vi.resetModules();
    vi.doMock("./client", () => ({ TEST_MODE: true }));
    vi.stubEnv("PORT", "3131");
    const { fetchPublicStatus: fetchInTestMode } =
      await import("./status-server");
    const fetchMock = stubFetch(
      new Response(JSON.stringify(page), { status: 200 }),
    );
    await fetchInTestMode("demo");
    expect(fetchMock).toHaveBeenCalledWith(
      "http://127.0.0.1:3131/api/mock/v1/status/demo",
      { cache: "no-store" },
    );
  });
});
