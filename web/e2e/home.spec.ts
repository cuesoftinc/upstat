import { expect, test } from "@playwright/test";

/**
 * W2 landing flow (design.md §8.4): the Part A page renders every section,
 * the A15 FAQ stays single-open, and the CTAs hand off cross-page into the
 * app ("Login" flow → /signin). TEST_MODE: star badge stays neutral, demo
 * panels come from the synthetic seed via the home controller.
 */

test("home renders every Part A section", async ({ page }) => {
  // React #418 regression (QA 2026-07-19): the statically prerendered page
  // must hydrate without page errors — demo data is clock-independent on
  // the first render.
  const pageErrors: string[] = [];
  page.on("pageerror", (err) => pageErrors.push(err.message));

  await page.goto("/");

  // A2 hero — H1 + demo panels
  await expect(
    page.getByRole("heading", { level: 1, name: /All your telemetry\./ }),
  ).toBeVisible();
  await expect(
    page.getByText("p95 latency — api-common").first(),
  ).toBeVisible();
  await expect(
    page.getByText("api.cuesoft.io heartbeat").first(),
  ).toBeVisible();

  // A3 pillars ×8
  await expect(page.locator("#pillars [data-pillar]")).toHaveCount(8);

  // A5 OTel — snippet tabs + ingest flow
  await expect(
    page.getByText("Point your OpenTelemetry SDK at us. Done."),
  ).toBeVisible();
  await expect(page.getByText("upstat ingest + storage")).toBeVisible();

  // A12 how it works — 3 steps
  for (const step of [
    "Point your SDK at us",
    "Send your first data",
    "See everything",
  ]) {
    await expect(page.getByText(step)).toBeVisible();
  }

  // A4 demo band
  await expect(
    page.getByText("It looks like this — with your data."),
  ).toBeVisible();
  await expect(page.getByText("availability · api-common")).toBeVisible();

  // A11 use-case quads ×4
  for (const quad of [
    "Dashboards that stay in sync",
    "From alert to postmortem",
    "Status pages people believe",
    "Analytics without the banner",
  ]) {
    await expect(page.getByText(quad)).toBeVisible();
  }

  // A6 status embed (also appears in the status-pages quad — scope to #status)
  await expect(page.getByText("We run on it. Publicly.")).toBeVisible();
  await expect(
    page.locator("#status").getByText("All systems operational"),
  ).toBeVisible();

  // A14 self-host · A9 table · A13 developers · A8 community
  await expect(page.getByText("Self-host — own your telemetry.")).toBeVisible();
  await expect(
    page.getByText("Cloud when you want it. Yours when you need it."),
  ).toBeVisible();
  await expect(
    page.getByText(
      "Go services · Next.js + React/TS · ClickHouse · OpenTelemetry",
    ),
  ).toBeVisible();
  // CTA-dedupe canon: the one GitHub+Discord pair lives in A13; A8 carries
  // the public-status CARD (canvas 225:11191 + pages.md A8) with roadmap +
  // CueLABS™ links beside it
  await expect(
    page.getByText("Discord — #upstat-lab on the CueLABS™ server"),
  ).toBeVisible();
  const statusCard = page
    .locator("#community")
    .getByRole("link", { name: /Public status — we run upstat on upstat/ });
  await expect(statusCard).toHaveAttribute("href", "/status/upstat");
  await expect(statusCard).toContainText("View live →");
  await expect(
    page.getByRole("link", {
      name: "CueLABS™ — more open-source software from Cuesoft →",
    }),
  ).toHaveAttribute("href", "https://cuelabs.cuesoft.io");
  // A9 docs deep-link rows (canvas 135:763 + 259:3474): label copy with
  // hyperlinks, no raw URL strings. The self-host label renders twice —
  // the A9 row and its A14 twin (164:9388) — both at the ratified GitBook
  // deployment guide.
  const selfHostLinks = page.getByRole("link", {
    name: "Self-host guide — step-by-step deploy docs →",
  });
  await expect(selfHostLinks).toHaveCount(2);
  for (const link of await selfHostLinks.all()) {
    await expect(link).toHaveAttribute(
      "href",
      "https://cuesoft.gitbook.io/upstat/system/deployment",
    );
  }
  await expect(
    page.getByRole("link", {
      name: "Query grammar — one grammar across all eight pillars →",
    }),
  ).toHaveAttribute(
    "href",
    "https://cuesoft.gitbook.io/upstat/system/query-grammar",
  );

  // A15 FAQ · A16 CTA band · A10 footer
  await expect(page.getByText("Questions, answered.")).toBeVisible();
  await expect(page.getByText("OTLP in. Answers out.")).toBeVisible();
  await expect(
    page.getByRole("contentinfo").getByText(/CueLABS™ Division/),
  ).toBeVisible();

  // TEST_MODE: the nav star badge stays neutral — no invented star count
  const starBadge = page
    .getByRole("navigation", { name: "Marketing" })
    .getByRole("link", { name: "Star cuesoftinc/upstat on GitHub" });
  await expect(starBadge).toBeVisible();
  await expect(starBadge).toHaveText(/^Star$/);

  expect(pageErrors).toEqual([]);
});

test("nav + footer carry the canonical parity links (canon)", async ({
  page,
}) => {
  await page.goto("/");

  const nav = page.getByRole("navigation", { name: "Marketing" });
  for (const [label, href] of [
    ["Features", "/#features"], // differentiated 2026-07-19
    ["Platform", "/#pillars"],
    ["Docs", "https://cuesoft.gitbook.io/upstat"],
    // the GitHub item renders as the star badge (canon revision 2026-07-19)
    [
      "Star cuesoftinc/upstat on GitHub",
      "https://github.com/cuesoftinc/upstat",
    ],
  ] as const) {
    await expect(nav.getByRole("link", { name: label })).toHaveAttribute(
      "href",
      href,
    );
  }
  await expect(nav.getByTestId("theme-toggle")).toBeVisible();
  await expect(nav.getByRole("link", { name: "Sign in" })).toHaveAttribute(
    "href",
    "/signin",
  );
  await expect(
    nav.getByRole("button", { name: "Try Cloud" }).filter({ visible: true }),
  ).toBeVisible();

  const footer = page.getByRole("contentinfo"); // panel legends are scoped <footer>s — the landmark is the page footer
  const columns: [string, [string, string][]][] = [
    [
      "Product",
      [
        ["Features", "/#features"], // differentiated 2026-07-19
        ["Try Cloud", "/signin"],
        ["Self Host", "/#self-host"],
        ["Platform", "/#pillars"],
      ],
    ],
    [
      "Docs",
      [
        ["Docs", "https://cuesoft.gitbook.io/upstat"],
        ["Quickstart", "https://cuesoft.gitbook.io/upstat/setup"],
        // In-product Scalar reference (X-2) — /docs/api renders the spec.
        ["API reference", "/docs/api"],
        [
          "Self-host guide",
          "https://cuesoft.gitbook.io/upstat/system/deployment",
        ],
      ],
    ],
    [
      "Community",
      [
        ["GitHub", "https://github.com/cuesoftinc/upstat"],
        ["Discord", "https://discord.gg/CDfZxxrxbb"],
        ["Roadmap", "https://cuesoft.gitbook.io/upstat/product/roadmap"],
        ["CueLABS™", "https://cuelabs.cuesoft.io"],
      ],
    ],
    [
      "Legal",
      [
        ["Privacy", "https://privacy.cuesoft.io"],
        ["Terms", "https://terms.cuesoft.io"],
        ["Status", "https://status.cuesoft.io"],
      ],
    ],
  ];
  for (const [heading, links] of columns) {
    const column = footer.getByRole("navigation", { name: heading });
    for (const [label, href] of links) {
      await expect(column.getByRole("link", { name: label })).toHaveAttribute(
        "href",
        href,
      );
    }
  }
  // legal bar: verbatim line + linked marks + language + security
  await expect(
    footer.locator("p", { hasText: "CueLABS™ Division" }),
  ).toHaveText("© Cuesoft Inc. 2026. Upstat. CueLABS™ Division. MIT License.");
  await expect(
    footer.getByRole("link", { name: "Cuesoft Inc." }),
  ).toHaveAttribute("href", "https://cuesoft.io");
  await expect(
    footer.getByRole("link", { name: "CueLABS™ Division" }),
  ).toHaveAttribute("href", "https://cuelabs.cuesoft.io");
  await expect(
    footer.getByRole("link", { name: "MIT License" }),
  ).toHaveAttribute(
    "href",
    "https://github.com/cuesoftinc/upstat/blob/main/LICENSE",
  );
  await expect(footer.getByRole("combobox", { name: "Language" })).toHaveValue(
    "en",
  );
  await expect(footer.getByRole("link", { name: "Security" })).toHaveAttribute(
    "href",
    "https://github.com/cuesoftinc/upstat/blob/main/SECURITY.md",
  );
});

test("theme toggle cycles light → dark → system and persists (upstat.theme)", async ({
  page,
}) => {
  await page.goto("/");
  const html = page.locator("html");
  // Fresh visit = the dark design default (key absent — theme contract).
  await expect(html).toHaveAttribute("data-theme", "dark");
  expect(
    await page.evaluate(() => window.localStorage.getItem("upstat.theme")),
  ).toBeNull();

  // dark(default) → system. The initial attr is applied pre-hydration
  // (init script), so retry the click until React's handler is attached —
  // detected via storage.
  const toggle = page.getByTestId("theme-toggle");
  await expect(async () => {
    await toggle.click();
    expect(
      await page.evaluate(() => window.localStorage.getItem("upstat.theme")),
    ).toBe("system");
  }).toPass({ timeout: 15_000 });
  await expect(html).toHaveAttribute("data-theme", "light"); // OS is light

  // system → light (explicit choice).
  await toggle.click();
  await expect(html).toHaveAttribute("data-theme", "light");
  expect(
    await page.evaluate(() => window.localStorage.getItem("upstat.theme")),
  ).toBe("light");
  // persists across reload — applied pre-paint by the init script
  await page.reload();
  await expect(html).toHaveAttribute("data-theme", "light");

  // light → dark (explicit choice ignores the OS)
  await expect(async () => {
    await toggle.click();
    await expect(html).toHaveAttribute("data-theme", "dark", {
      timeout: 1_000,
    });
  }).toPass({ timeout: 15_000 });
  expect(
    await page.evaluate(() => window.localStorage.getItem("upstat.theme")),
  ).toBe("dark");
});

test("FAQ is a single-open accordion (A15)", async ({ page }) => {
  await page.goto("/");
  const first = "Does it work with my existing OpenTelemetry setup?";
  const second = "What are the retention defaults?";

  // first item ships open
  const faq = page.locator("#faq");
  await faq.scrollIntoViewIfNeeded();
  await expect(faq.locator("[data-expanded=true]")).toHaveCount(1);
  await expect(faq.getByText(/Point any OTLP exporter/)).toBeVisible();

  await faq.getByRole("button", { name: second }).click();
  await expect(
    faq.getByText(/Retention is configurable per signal/),
  ).toBeVisible();
  // still exactly one open — the first closed
  await expect(faq.locator("[data-expanded=true]")).toHaveCount(1);
  await expect(faq.getByText(/Point any OTLP exporter/)).toBeHidden();

  // toggling the open item closes it (none open)
  await faq.getByRole("button", { name: second }).click();
  await expect(faq.locator("[data-expanded=true]")).toHaveCount(0);
  await expect(faq.getByRole("button", { name: first })).toBeVisible();
});

test("CTAs hand off into the app: Try Cloud → /signin (§8.4 cross-page)", async ({
  page,
}) => {
  await page.goto("/");
  const nav = page.getByRole("navigation", { name: "Marketing" });

  // nav Try Cloud primary CTA (back per the canon revision 2026-07-19)
  await nav
    .getByRole("button", { name: "Try Cloud" })
    .filter({ visible: true })
    .click();
  await page.waitForURL("**/signin");
  await expect(page.getByTestId("signin-screen")).toBeVisible();

  // nav Sign in text link
  await page.goto("/");
  await nav.getByRole("link", { name: "Sign in" }).click();
  await page.waitForURL("**/signin");

  // hero CTA
  await page.goto("/");
  await page
    .getByRole("main")
    .getByRole("button", { name: "Try Cloud" })
    .first()
    .click();
  await page.waitForURL("**/signin");

  // final CTA band
  await page.goto("/");
  await page.getByRole("button", { name: "Try Cloud" }).last().click();
  await page.waitForURL("**/signin");
});

test("Self Host CTA scrolls to the self-host section (A14)", async ({
  page,
}) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Self Host" }).first().click();
  await expect(page.locator("#self-host")).toBeInViewport();
  // the section's guide link points at the REAL GitBook deployment guide —
  // docs.upstat.cuesoft.io does not resolve
  await expect(
    page.locator("#self-host").getByRole("link", { name: /Self-host guide/ }),
  ).toHaveAttribute(
    "href",
    "https://cuesoft.gitbook.io/upstat/system/deployment",
  );
  // A6: the status link is the in-app public status page, not an invented host
  await expect(
    page
      .locator("#status")
      .getByRole("link", { name: /our own public status page/ }),
  ).toHaveAttribute("href", "/status/upstat");
});

// A14 tabbed snippet (Figma 413:2): tab switch is instant with no layout
// shift, the shared MONGO_URI caption persists in both tab states, copy
// targets the ACTIVE tab's full two-line block.
test("A14 self-host tabs — helm copy + caption persists", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto("/");
  const block = page.getByTestId("selfhost-snippet");
  await block.scrollIntoViewIfNeeded();
  const caption = block.getByText(
    "Compose ships MongoDB; the Helm chart expects yours (MONGO_URI). All 8 pillars come up on :3000.",
  );
  await expect(caption).toBeVisible();
  const tablist = block.getByRole("tablist", { name: "Install method" });

  const before = await block.boundingBox();
  await tablist.getByRole("tab", { name: "Helm" }).click();
  await expect(
    block.getByText("cd upstat && helm install upstat deploy/helm"),
  ).toBeVisible();
  await expect(caption).toBeVisible();
  // no layout shift — mirrored two-line block + always-rendered caption
  const after = await block.boundingBox();
  expect(after!.height).toBe(before!.height);
  expect(after!.width).toBe(before!.width);

  await block.getByRole("button", { name: "Copy snippet" }).click();
  const clip = await page.evaluate(() => navigator.clipboard.readText());
  expect(clip).toBe(
    "git clone https://github.com/cuesoftinc/upstat\ncd upstat && helm install upstat deploy/helm",
  );
});

test("A1 Features pillar-map dropdown — hover/click open, Escape, deep links", async ({
  page,
}) => {
  await page.goto("/");
  const nav = page.getByRole("navigation", { name: "Marketing" });
  const chevron = nav.getByRole("button", { name: "Features pillar map" });
  const panel = nav.getByTestId("features-dropdown");

  // closed by default; the canonical Features link is untouched
  await expect(chevron).toHaveAttribute("aria-expanded", "false");
  await expect(panel).toBeHidden();
  await expect(nav.getByRole("link", { name: "Features" })).toHaveAttribute(
    "href",
    "/#features",
  );

  // hover opens the mini feature map ×8 (retry while React hydrates)
  await expect(async () => {
    await nav.getByTestId("features-nav-item").hover();
    await expect(panel).toBeVisible({ timeout: 1_000 });
  }).toPass({ timeout: 15_000 });
  await expect(panel.getByRole("link")).toHaveCount(8);
  // Figma dropdown-open copy: pillar 2 renders the shortened label
  await expect(
    panel.getByRole("link", { name: "Analytics / RUM" }),
  ).toBeVisible();

  // the panel stays fully inside the viewport (floating-layer canon)
  const box = (await panel.boundingBox())!;
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(1280);

  // pointer away → closes after the grace delay
  await page.mouse.move(640, 400);
  await expect(panel).toBeHidden();

  // keyboard: the chevron toggles (pointer clicks ride the hover-open,
  // so keyboard is the pure toggle path); Escape closes, restores focus
  await chevron.focus();
  await page.keyboard.press("Enter");
  await expect(panel).toBeVisible();
  await expect(chevron).toHaveAttribute("aria-expanded", "true");
  await page.keyboard.press("Escape");
  await expect(panel).toBeHidden();
  await expect(chevron).toBeFocused();

  // a pillar row deep-links its card on the landing grid and closes
  await nav.getByTestId("features-nav-item").hover();
  await expect(panel).toBeVisible();
  await panel.getByRole("link", { name: "Logs" }).click();
  await expect(panel).toBeHidden();
  await expect(page).toHaveURL(/#pillar-4$/);
  await expect(page.locator("#pillar-4")).toBeInViewport();
});
