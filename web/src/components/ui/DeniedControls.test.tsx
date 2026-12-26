import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { AlertChannel, ApiKey, Member } from "@/models";
import { AlertChannelCard } from "./AlertChannelCard";
import { APIKeyRow } from "./APIKeyRow";
import { MemberRow } from "./MemberRow";
import { WidgetShell } from "./WidgetShell";
import { MonitorRow } from "./MonitorRow";
import { DashboardListRow } from "./DashboardListRow";

const REASON = "Requires the admin role or higher.";

const channel = {
  id: "ch_1",
  kind: "webhook",
  name: "Ops",
  target: "https://hooks.example.com/a/b",
  health: "unverified",
} as AlertChannel;

const apiKey = {
  id: "key_1",
  kind: "ingestion_token",
  name: "ingest",
  scope: "otlp",
  key_masked: "up_****1234",
  status: "active",
  rejected_count: 0,
} as ApiKey;

const member = {
  id: "m_1",
  name: "Ada",
  email: "ada@example.com",
  role: "member",
  status: "active",
} as Member;

describe("AlertChannelCard", () => {
  it("keeps verify and delete working when nothing is denied", async () => {
    const onVerify = vi.fn();
    const onDelete = vi.fn();
    render(
      <AlertChannelCard
        channel={channel}
        onVerify={onVerify}
        onDelete={onDelete}
      />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Verify" }));
    await userEvent.click(
      screen.getByRole("button", { name: "Delete channel Ops" }),
    );
    expect(onVerify).toHaveBeenCalledOnce();
    expect(onDelete).toHaveBeenCalledOnce();
  });

  it("disables verify and delete and explains why when denied", async () => {
    const onVerify = vi.fn();
    const onDelete = vi.fn();
    render(
      <AlertChannelCard
        channel={channel}
        onVerify={onVerify}
        onDelete={onDelete}
        verifyDenied={REASON}
        deleteDenied={REASON}
      />,
    );
    const del = screen.getByRole("button", { name: "Delete channel Ops" });
    expect(del).toBeDisabled();
    expect(screen.getByRole("button", { name: "Verify" })).toBeDisabled();
    // a disabled button swallows pointer events, so hover its wrapper; hover
    // before clicking, since a click closes the tooltip until the pointer leaves
    await userEvent.hover(del.parentElement as HTMLElement);
    expect(await screen.findByRole("tooltip")).toHaveTextContent(REASON);
    await userEvent.click(del);
    expect(onDelete).not.toHaveBeenCalled();
  });
});

describe("APIKeyRow", () => {
  it("keeps revoke working when nothing is denied", async () => {
    const onRevoke = vi.fn();
    render(<APIKeyRow apiKey={apiKey} onRevoke={onRevoke} />);
    await userEvent.click(
      screen.getByRole("button", { name: "Revoke ingest" }),
    );
    expect(onRevoke).toHaveBeenCalledOnce();
  });

  it("disables revoke and explains why when denied", async () => {
    const onRevoke = vi.fn();
    render(
      <APIKeyRow apiKey={apiKey} onRevoke={onRevoke} revokeDenied={REASON} />,
    );
    const revoke = screen.getByRole("button", { name: "Revoke ingest" });
    expect(revoke).toBeDisabled();
    await userEvent.hover(revoke.parentElement as HTMLElement);
    expect(await screen.findByRole("tooltip")).toHaveTextContent(REASON);
    await userEvent.click(revoke);
    expect(onRevoke).not.toHaveBeenCalled();
  });
});

describe("MemberRow", () => {
  it("leaves the role select enabled when nothing is denied", () => {
    render(<MemberRow member={member} onRoleChange={vi.fn()} />);
    expect(screen.getByLabelText("Role for Ada")).toBeEnabled();
  });

  it("disables the role select when denied", () => {
    render(
      <MemberRow member={member} onRoleChange={vi.fn()} roleDenied={REASON} />,
    );
    expect(screen.getByLabelText("Role for Ada")).toBeDisabled();
  });
});

describe("WidgetShell", () => {
  it("lets the menu edit, duplicate and delete when nothing is denied", async () => {
    const onDelete = vi.fn();
    render(
      <WidgetShell
        title="Latency"
        onEdit={vi.fn()}
        onDuplicate={vi.fn()}
        onDelete={onDelete}
      >
        <div />
      </WidgetShell>,
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Widget menu for Latency" }),
    );
    await userEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    expect(onDelete).toHaveBeenCalledOnce();
  });

  it("disables edit, duplicate and delete but not fullscreen when denied", async () => {
    const onDelete = vi.fn();
    render(
      <WidgetShell
        title="Latency"
        onEdit={vi.fn()}
        onDuplicate={vi.fn()}
        onDelete={onDelete}
        editDenied={REASON}
      >
        <div />
      </WidgetShell>,
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Widget menu for Latency" }),
    );
    for (const name of ["Edit", "Duplicate", "Delete"]) {
      expect(screen.getByRole("menuitem", { name })).toBeDisabled();
    }
    expect(screen.getByRole("menuitem", { name: "Fullscreen" })).toBeEnabled();
    await userEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    expect(onDelete).not.toHaveBeenCalled();
  });
});

describe("MonitorRow", () => {
  it("lets the mute toggle work when nothing is denied", async () => {
    const onMutedChange = vi.fn();
    render(
      <MonitorRow
        status="ok"
        name="Checkout"
        summary="uptime(check:checkout)"
        muted={false}
        onMutedChange={onMutedChange}
      />,
    );
    const toggle = screen.getByLabelText("Mute Checkout");
    expect(toggle).toBeEnabled();
    await userEvent.click(toggle);
    expect(onMutedChange).toHaveBeenCalledOnce();
  });

  it("disables the mute toggle when denied", async () => {
    const onMutedChange = vi.fn();
    render(
      <MonitorRow
        status="ok"
        name="Checkout"
        summary="uptime(check:checkout)"
        muted={false}
        onMutedChange={onMutedChange}
        mutedDenied={REASON}
      />,
    );
    const toggle = screen.getByLabelText("Mute Checkout");
    expect(toggle).toBeDisabled();
    await userEvent.click(toggle);
    expect(onMutedChange).not.toHaveBeenCalled();
  });
});

describe("DashboardListRow", () => {
  it("lets the favorite star work when nothing is denied", async () => {
    const onFavoriteChange = vi.fn();
    render(
      <DashboardListRow
        name="Latency"
        updated="2d ago"
        favorite={false}
        onFavoriteChange={onFavoriteChange}
      />,
    );
    const star = screen.getByRole("switch", { name: "Favorite Latency" });
    expect(star).toBeEnabled();
    await userEvent.click(star);
    expect(onFavoriteChange).toHaveBeenCalledWith(true);
  });

  it("disables the favorite star when denied", async () => {
    const onFavoriteChange = vi.fn();
    render(
      <DashboardListRow
        name="Latency"
        updated="2d ago"
        favorite={false}
        onFavoriteChange={onFavoriteChange}
        favoriteDenied={REASON}
      />,
    );
    const star = screen.getByRole("switch", { name: "Favorite Latency" });
    expect(star).toBeDisabled();
    expect(star).toHaveAttribute("title", REASON);
    await userEvent.click(star);
    expect(onFavoriteChange).not.toHaveBeenCalled();
  });
});
