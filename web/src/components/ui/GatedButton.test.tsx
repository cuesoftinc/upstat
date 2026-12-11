import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { GatedButton } from "./GatedButton";

describe("GatedButton", () => {
  it("behaves like a normal button when nothing is denied", async () => {
    const onClick = vi.fn();
    render(<GatedButton onClick={onClick}>Delete</GatedButton>);
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(onClick).toHaveBeenCalledOnce();
  });

  it("disables the button and ignores clicks when denied", async () => {
    const onClick = vi.fn();
    render(
      <GatedButton
        denied="Requires the admin role or higher."
        onClick={onClick}
      >
        Delete
      </GatedButton>,
    );
    const button = screen.getByRole("button", { name: "Delete" });
    expect(button).toBeDisabled();
    await userEvent.click(button);
    expect(onClick).not.toHaveBeenCalled();
  });

  it("shows the reason on hover when denied", async () => {
    render(
      <GatedButton denied="Requires the admin role or higher.">
        Delete
      </GatedButton>,
    );
    const button = screen.getByRole("button", { name: "Delete" });
    // a disabled button swallows pointer events, so hover its wrapper
    await userEvent.hover(button.parentElement as HTMLElement);
    expect(screen.getByRole("tooltip")).toHaveTextContent(
      "Requires the admin role or higher.",
    );
  });
});
