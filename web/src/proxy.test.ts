import { NextRequest } from "next/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { isTestOnlyPath } from "@/lib/test-only-routes";

// env.testMode is read when @/config/env loads, so each mode imports a
// fresh copy of the proxy after setting NEXT_PUBLIC_TEST_MODE.
async function proxyWith(testMode: string) {
  vi.resetModules();
  vi.stubEnv("NEXT_PUBLIC_TEST_MODE", testMode);
  return (await import("./proxy")).proxy;
}

const request = (path: string) =>
  new NextRequest(new URL(path, "http://localhost:3000"));

afterEach(() => {
  vi.unstubAllEnvs();
});

describe("isTestOnlyPath", () => {
  it("matches the mock API and /dev, not their look-alikes", () => {
    expect(isTestOnlyPath("/api/mock")).toBe(true);
    expect(isTestOnlyPath("/api/mock/v1/monitors")).toBe(true);
    expect(isTestOnlyPath("/dev")).toBe(true);
    expect(isTestOnlyPath("/dev/components")).toBe(true);
    expect(isTestOnlyPath("/api/mockery")).toBe(false);
    expect(isTestOnlyPath("/developers")).toBe(false);
    expect(isTestOnlyPath("/api/v1/monitors")).toBe(false);
  });
});

describe("proxy", () => {
  it("answers 404 for test-only routes outside TEST_MODE", async () => {
    const proxy = await proxyWith("false");
    expect(proxy(request("/api/mock/v1/monitors")).status).toBe(404);
    expect(proxy(request("/dev/components")).status).toBe(404);
  });

  it("lets test-only routes through in TEST_MODE", async () => {
    const proxy = await proxyWith("true");
    const res = proxy(request("/api/mock/v1/monitors"));
    expect(res.status).toBe(200);
    expect(res.headers.get("x-middleware-next")).toBe("1");
    expect(
      proxy(request("/dev/components")).headers.get("x-middleware-next"),
    ).toBe("1");
  });
});
