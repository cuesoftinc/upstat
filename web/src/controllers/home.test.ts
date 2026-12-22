import { afterEach, describe, expect, it, vi } from "vitest";
import { renderHook, waitFor } from "@testing-library/react";
import { useHomeDemoData } from "./home";

describe("useHomeDemoData hydration determinism (React #418 regression, QA 2026-07-19)", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("first render is clock-independent (static prerender === hydration)", () => {
    // The home page is prerendered at BUILD time; a Date.now()-seeded first
    // render baked stale chart axis labels into the HTML and hydration threw
    // React #418. The initial state must not depend on the system clock.
    // Full fake timers: the deferred post-mount rebuild never fires, so
    // result.current IS the first-render state.
    const firstRenderAt = (epoch: string) => {
      vi.useFakeTimers();
      vi.setSystemTime(Date.parse(epoch));
      const { result, unmount } = renderHook(() => useHomeDemoData());
      const data = result.current;
      unmount();
      vi.useRealTimers();
      return data;
    };
    // False positive: `firstRenderAt` is a local helper (its name just
    // contains "render"), not Testing Library's `render`/`renderHook` — it
    // already unmounts internally and returns plain hook-result data, not a
    // RenderResult, so the naming convention doesn't apply.
    // eslint-disable-next-line testing-library/render-result-naming-convention
    const atBuildTime = firstRenderAt("2026-07-10T08:00:00Z");
    // eslint-disable-next-line testing-library/render-result-naming-convention
    const daysLater = firstRenderAt("2026-07-19T21:42:00Z");
    expect(atBuildTime).toEqual(daysLater);
  });

  it("rebuilds with the real clock after mount (the '2m ago' label stays honest)", async () => {
    // fake only Date: the deferred rebuild still runs on real timers
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(Date.parse("2026-07-19T21:42:00Z"));
    const { result } = renderHook(() => useHomeDemoData());
    await waitFor(() =>
      expect(result.current.statusUpdatedAt).toBe("2026-07-19T21:40:00Z"),
    );
  });
});
