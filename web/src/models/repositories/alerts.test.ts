import { afterEach, describe, expect, it, vi } from "vitest";
import { alertsRepo } from "./index";

describe("alertsRepo.confirmChannelVerification", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("POSTs the code to /verify/confirm and resolves on 204", async () => {
    const spy = vi.fn(async () => new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", spy);
    await expect(
      alertsRepo.confirmChannelVerification("ch_1", "123456"),
    ).resolves.toBeUndefined();
    expect(spy).toHaveBeenCalledWith(
      "/api/mock/v1/channels/ch_1/verify/confirm",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ code: "123456" }),
      }),
    );
  });
});
