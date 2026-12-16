import { describe, expect, it, vi } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { ApiError, type AlertChannel } from "@/models";
import { describeConfirmFailure, useChannelVerification } from "./alerts";

const apiError = (status: number, code: string, message = code) =>
  new ApiError(status, { code, message });

describe("email channel code confirmation (#517)", () => {
  it("maps each API error onto the entry's next step", () => {
    expect(describeConfirmFailure(apiError(422, "invalid_code"))).toEqual({
      kind: "invalid_code",
      message: "Incorrect code.",
    });
    for (const code of [
      "code_expired",
      "attempts_exhausted",
      "code_not_requested",
    ]) {
      expect(describeConfirmFailure(apiError(409, code)).kind).toBe("restart");
    }
    expect(
      describeConfirmFailure(
        apiError(429, "rate_limited", "too many requests"),
      ),
    ).toEqual({ kind: "rate_limited", message: "Too many requests" });
    expect(
      describeConfirmFailure(apiError(404, "not_found", "channel not found")),
    ).toEqual({ kind: "error", message: "Channel not found" });
  });

  const email: AlertChannel = {
    id: "ch_1",
    kind: "email",
    target: "ops@example.com",
    health: "unverified",
    created_at: "2026-01-01T00:00:00Z",
  };

  function setup(confirm: (id: string, code: string) => Promise<void>) {
    const verifyChannel = vi.fn(async () => {});
    const confirmChannel = vi.fn(confirm);
    const { result } = renderHook(() =>
      useChannelVerification({ verifyChannel, confirmChannel }),
    );
    return { result, verifyChannel, confirmChannel };
  }

  it("wrong code keeps the entry open and counts attempts down", async () => {
    const { result, confirmChannel } = setup(async () => {
      throw apiError(422, "invalid_code");
    });
    await act(() => result.current.start(email));
    expect(result.current.state?.attemptsLeft).toBe(3);
    await act(() => result.current.submit("000000"));
    expect(confirmChannel).toHaveBeenCalledWith("ch_1", "000000");
    expect(result.current.state).toMatchObject({
      mode: "entry",
      attemptsLeft: 2,
      error: "Incorrect code. 2 attempts left.",
    });
  });

  it("an exhausted code closes the entry and offers a new one", async () => {
    const { result } = setup(async () => {
      throw apiError(409, "attempts_exhausted");
    });
    await act(() => result.current.start(email));
    await act(() => result.current.submit("000000"));
    expect(result.current.state?.mode).toBe("restart");
  });

  it("a correct code closes the dialog; malformed input sends nothing", async () => {
    const { result, confirmChannel } = setup(async () => {});
    await act(() => result.current.start(email));
    await act(() => result.current.submit("12"));
    expect(confirmChannel).not.toHaveBeenCalled();
    expect(result.current.state?.error).toBe("Enter the 6-digit code.");
    await act(() => result.current.submit("123456"));
    expect(result.current.state).toBeNull();
  });

  it("webhook channels verify in one click, no dialog", async () => {
    const { result, verifyChannel } = setup(async () => {});
    await act(() =>
      result.current.start({
        ...email,
        kind: "webhook",
        target: "https://hooks.example.com/x",
      }),
    );
    expect(verifyChannel).toHaveBeenCalledWith("ch_1");
    expect(result.current.state).toBeNull();
  });
});
