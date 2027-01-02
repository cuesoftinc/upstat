import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/models";

const h = vi.hoisted(() => ({
  reloadOrg: vi.fn(),
  reloadKeys: vi.fn(),
  reloadMembers: vi.fn(),
  reloadChannels: vi.fn(),
  org: { current: {} as Record<string, unknown> },
  settings: { current: {} as Record<string, unknown> },
  alerts: { current: {} as Record<string, unknown> },
  denied: {
    current: (() => null) as (action: string) => string | null,
  },
}));
vi.mock("@/controllers/permissions", () => ({
  usePermissions: () => ({
    role: "admin",
    loading: false,
    can: (action: string) => h.denied.current(action) === null,
    denied: (action: string) => h.denied.current(action),
  }),
}));
vi.mock("@/controllers/onboarding", async () => {
  const actual = await vi.importActual<
    typeof import("@/controllers/onboarding")
  >("@/controllers/onboarding");
  return { ...actual, useOrgController: () => h.org.current };
});
vi.mock("@/controllers/settings", async () => {
  const actual = await vi.importActual<typeof import("@/controllers/settings")>(
    "@/controllers/settings",
  );
  return { ...actual, useSettingsController: () => h.settings.current };
});
vi.mock("@/controllers/alerts", async () => {
  const actual = await vi.importActual<typeof import("@/controllers/alerts")>(
    "@/controllers/alerts",
  );
  return { ...actual, useAlertsController: () => h.alerts.current };
});

import {
  IntegrationsSection,
  KeysSection,
  MembersSection,
  OrgSection,
} from "./sections";

const ok = (data: unknown, reload: () => void) => ({
  data,
  loading: false,
  error: null,
  reload,
});
const failed = (error: Error, reload: () => void) => ({
  data: null,
  loading: false,
  error,
  reload,
});

type Failing = "org" | "keys" | "members" | "channels";

function setup(which: Failing, error: Error) {
  h.org.current = {
    ...(which === "org"
      ? failed(error, h.reloadOrg)
      : ok({ name: "Acme", timezone: "UTC" }, h.reloadOrg)),
    update: vi.fn(),
  };
  h.settings.current = {
    keys: which === "keys" ? failed(error, h.reloadKeys) : ok([], h.reloadKeys),
    members:
      which === "members"
        ? failed(error, h.reloadMembers)
        : ok([], h.reloadMembers),
    createKey: vi.fn(),
    rotateKey: vi.fn(),
    revokeKey: vi.fn(),
    inviteMember: vi.fn(),
    setMemberRole: vi.fn(),
  };
  h.alerts.current = {
    channels:
      which === "channels"
        ? failed(error, h.reloadChannels)
        : ok([], h.reloadChannels),
    verifyChannel: vi.fn(),
    removeChannel: vi.fn(),
  };
}

describe("Settings sections load failure", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("organization: shows the error state with a working retry", () => {
    setup("org", new Error("boom"));
    render(<OrgSection />);
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Couldn't load organization settings.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(h.reloadOrg).toHaveBeenCalledTimes(1);
  });

  it("organization: shows the no-access state on a 403", () => {
    setup("org", new ApiError(403, { code: "forbidden", message: "no" }));
    render(<OrgSection />);
    expect(screen.getByRole("status")).toHaveTextContent(
      "You don't have access to organization settings.",
    );
    expect(
      screen.queryByRole("button", { name: "Try again" }),
    ).not.toBeInTheDocument();
  });

  it("keys: shows the error state, not the empty message", () => {
    setup("keys", new Error("boom"));
    render(<KeysSection />);
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Couldn't load API keys.",
    );
    expect(screen.queryByText("No ingestion tokens yet.")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(h.reloadKeys).toHaveBeenCalledTimes(1);
  });

  it("members: shows the error state with a working retry", () => {
    setup("members", new Error("boom"));
    render(<MembersSection />);
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Couldn't load members.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(h.reloadMembers).toHaveBeenCalledTimes(1);
  });

  it("integrations: shows the error state with a working retry", () => {
    setup("channels", new Error("boom"));
    render(<IntegrationsSection />);
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Couldn't load integrations.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(h.reloadChannels).toHaveBeenCalledTimes(1);
  });
});

describe("Integrations: webhook signing secret", () => {
  const hook = {
    id: "ch_hook",
    kind: "webhook" as const,
    name: "Deploy hook",
    target: "https://hooks.example.com/services/abcdef/ghijkl",
    health: "verified" as const,
    created_at: "2027-01-01T00:00:00Z",
  };
  const mail = {
    id: "ch_mail",
    kind: "email" as const,
    target: "ops@example.com",
    health: "verified" as const,
    created_at: "2027-01-01T00:00:00Z",
  };

  beforeEach(() => {
    vi.clearAllMocks();
    setup("org", new Error("unused"));
    h.denied.current = () => null;
  });

  function withChannels(rotate: (id: string) => Promise<unknown>) {
    h.alerts.current = {
      ...h.alerts.current,
      channels: ok([hook, mail], h.reloadChannels),
      rotateChannelSecret: vi.fn(rotate),
    };
    return h.alerts.current.rotateChannelSecret as ReturnType<typeof vi.fn>;
  }

  it("offers rotation on webhook channels only", () => {
    withChannels(async () => ({}));
    render(<IntegrationsSection />);
    expect(screen.getByTestId("rotate-secret-ch_hook")).toBeEnabled();
    expect(screen.queryByTestId("rotate-secret-ch_mail")).toBeNull();
  });

  it("shows the new secret once, copies it, and forgets it on Done", async () => {
    const rotate = withChannels(async () => ({
      ...hook,
      health: "unverified",
      signing_secret: "9f3ab1c2d4e5f60718293a4b5c6d7e8f9a0b1c2d3e4f5a6b",
    }));
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    render(<IntegrationsSection />);
    expect(screen.queryByTestId("signing-secret")).toBeNull();

    fireEvent.click(screen.getByTestId("rotate-secret-ch_hook"));
    expect(rotate).toHaveBeenCalledWith("ch_hook");
    const secret = await screen.findByTestId("signing-secret");
    expect(secret).toHaveTextContent(
      "9f3ab1c2d4e5f60718293a4b5c6d7e8f9a0b1c2d3e4f5a6b",
    );
    expect(screen.getByTestId("signing-secret-reveal")).toHaveTextContent(
      "only shown once",
    );

    fireEvent.click(screen.getByTestId("copy-signing-secret"));
    expect(writeText).toHaveBeenCalledWith(
      "9f3ab1c2d4e5f60718293a4b5c6d7e8f9a0b1c2d3e4f5a6b",
    );
    expect(
      await screen.findByRole("button", { name: "Copied" }),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(screen.queryByTestId("signing-secret")).toBeNull();
  });

  it("reports a failed rotation and shows no secret", async () => {
    withChannels(async () => {
      throw new Error("forbidden");
    });
    render(<IntegrationsSection />);
    fireEvent.click(screen.getByTestId("rotate-secret-ch_hook"));
    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent("forbidden"),
    );
    expect(screen.queryByTestId("signing-secret")).toBeNull();
  });

  it("shows a new webhook's secret after adding it", async () => {
    withChannels(async () => ({}));
    const createChannel = vi.fn().mockResolvedValue({
      ...hook,
      id: "ch_added",
      health: "unverified",
      signing_secret: "00112233445566778899aabbccddeeff0011223344556677",
    });
    h.alerts.current = { ...h.alerts.current, createChannel };
    render(<IntegrationsSection />);
    fireEvent.change(screen.getByTestId("channel-target"), {
      target: { value: "https://hooks.example.com/new" },
    });
    fireEvent.click(screen.getByTestId("add-channel"));
    expect(await screen.findByTestId("signing-secret")).toHaveTextContent(
      "00112233445566778899aabbccddeeff0011223344556677",
    );
    expect(createChannel).toHaveBeenCalledWith({
      kind: "webhook",
      target: "https://hooks.example.com/new",
    });
  });

  it("disables rotation for roles below admin", () => {
    withChannels(async () => ({}));
    h.denied.current = (action) =>
      action === "channel.rotate" ? "Only admins can do this." : null;
    render(<IntegrationsSection />);
    expect(screen.getByTestId("rotate-secret-ch_hook")).toBeDisabled();
  });
});
