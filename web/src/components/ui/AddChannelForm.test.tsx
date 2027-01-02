import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { ApiError, type AlertChannel } from "@/models";
import { AddChannelForm, channelTargetProblem } from "./AddChannelForm";

const created = (over: Partial<AlertChannel> = {}): AlertChannel => ({
  id: "ch_new",
  kind: "webhook",
  target: "https://hooks.example.com/x",
  health: "unverified",
  created_at: "2027-01-02T00:00:00Z",
  ...over,
});

describe("channelTargetProblem", () => {
  it("accepts https webhooks and plain email addresses", () => {
    expect(channelTargetProblem("webhook", " https://h.example.com/a ")).toBe(
      null,
    );
    expect(channelTargetProblem("email", "ops@example.com")).toBe(null);
  });

  it("rejects what the API rejects", () => {
    expect(channelTargetProblem("webhook", "http://h.example.com")).toBe(
      "Webhooks must be https URLs.",
    );
    expect(channelTargetProblem("webhook", "hooks.example.com")).toBe(
      "Webhooks must be https URLs.",
    );
    expect(channelTargetProblem("email", "ops.example.com")).toBe(
      "Enter an email address.",
    );
    expect(channelTargetProblem("email", "  ")).toBe("Enter a target.");
  });
});

describe("AddChannelForm", () => {
  it("creates a webhook with the trimmed target and name, then clears", async () => {
    const onCreate = vi.fn().mockResolvedValue(created());
    const onCreated = vi.fn();
    render(<AddChannelForm onCreate={onCreate} onCreated={onCreated} />);
    fireEvent.change(screen.getByTestId("channel-name"), {
      target: { value: " Deploys " },
    });
    fireEvent.change(screen.getByTestId("channel-target"), {
      target: { value: " https://hooks.example.com/x " },
    });
    fireEvent.click(screen.getByTestId("add-channel"));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(created()));
    expect(onCreate).toHaveBeenCalledWith({
      kind: "webhook",
      target: "https://hooks.example.com/x",
      name: "Deploys",
    });
    expect(screen.getByTestId("channel-target")).toHaveValue("");
  });

  it("creates an email channel after switching the type", async () => {
    const onCreate = vi
      .fn()
      .mockResolvedValue(created({ kind: "email", target: "ops@example.com" }));
    render(<AddChannelForm onCreate={onCreate} />);
    const user = userEvent.setup();
    await user.click(screen.getByRole("combobox", { name: "Channel type" }));
    await user.click(
      within(screen.getByRole("option", { name: "Email" })).getByRole("button"),
    );
    expect(screen.getByTestId("channel-target")).toHaveAttribute(
      "aria-label",
      "Email address",
    );
    fireEvent.change(screen.getByTestId("channel-target"), {
      target: { value: "ops@example.com" },
    });
    fireEvent.click(screen.getByTestId("add-channel"));
    await waitFor(() =>
      expect(onCreate).toHaveBeenCalledWith({
        kind: "email",
        target: "ops@example.com",
      }),
    );
  });

  it("stops an http webhook before calling the API", () => {
    const onCreate = vi.fn();
    render(<AddChannelForm onCreate={onCreate} />);
    fireEvent.change(screen.getByTestId("channel-target"), {
      target: { value: "http://hooks.example.com/x" },
    });
    fireEvent.click(screen.getByTestId("add-channel"));
    expect(onCreate).not.toHaveBeenCalled();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Webhooks must be https URLs.",
    );
    expect(screen.getByTestId("channel-target")).toHaveAttribute(
      "aria-invalid",
      "true",
    );
  });

  it("shows the API error inline and keeps the input", async () => {
    const onCreate = vi.fn().mockRejectedValue(
      new ApiError(422, {
        code: "target_not_allowed",
        message:
          "private, loopback and metadata addresses can't receive webhooks",
      }),
    );
    render(<AddChannelForm onCreate={onCreate} />);
    fireEvent.change(screen.getByTestId("channel-target"), {
      target: { value: "https://10.0.0.5/hook" },
    });
    fireEvent.click(screen.getByTestId("add-channel"));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "private, loopback and metadata addresses can't receive webhooks",
    );
    expect(screen.getByTestId("channel-target")).toHaveValue(
      "https://10.0.0.5/hook",
    );
  });

  it("disables adding for a role that cannot create channels", () => {
    render(
      <AddChannelForm onCreate={vi.fn()} denied="Viewers can't do this." />,
    );
    fireEvent.change(screen.getByTestId("channel-target"), {
      target: { value: "https://hooks.example.com/x" },
    });
    expect(screen.getByTestId("add-channel")).toBeDisabled();
  });
});
