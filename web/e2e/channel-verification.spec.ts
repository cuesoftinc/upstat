import { expect, test, type Page } from "@playwright/test";

/**
 * Email channel verification (#517) — Settings → Integrations. The mock API
 * accepts 123456; three wrong codes exhaust it (409), like the real one.
 */

async function signIn(page: Page) {
  await page.goto("/signin");
  await page.getByRole("button", { name: /continue with google/i }).click();
  await page.waitForURL("**/dashboard**");
}

async function openVerify(page: Page, target: string) {
  await page.request.post("/api/mock/v1/testing/reset");
  await page.request.post("/api/mock/v1/channels", {
    data: { kind: "email", target },
  });
  await signIn(page);
  await page.goto("/dashboard/settings/integrations");
  const card = page.getByRole("listitem").filter({ hasText: target });
  await card.getByRole("button", { name: "Verify" }).click();
  // the code has been sent once the dialog says so
  await expect(
    page
      .getByRole("dialog", { name: "Verify Email Channel" })
      .getByText(/We emailed a 6-digit code/),
  ).toBeVisible();
  return card;
}

test("entering the mailed code verifies the email channel", async ({
  page,
}) => {
  const card = await openVerify(page, "new-oncall@example.com");
  const dialog = page.getByRole("dialog", { name: "Verify Email Channel" });
  await expect(dialog).toBeVisible();

  await dialog.getByLabel("Verification code").fill("123456");
  await dialog.getByLabel("Verification code").press("Enter");

  await expect(dialog).toBeHidden();
  await expect(card.getByText("VERIFIED", { exact: true })).toBeVisible();
});

test("a wrong code shows an inline error and keeps the entry open", async ({
  page,
}) => {
  const card = await openVerify(page, "typo-oncall@example.com");
  const dialog = page.getByRole("dialog", { name: "Verify Email Channel" });
  const field = dialog.getByLabel("Verification code");

  await field.fill("000000");
  await field.press("Enter");
  await expect(dialog.getByRole("alert")).toHaveText(
    "Incorrect code. 2 attempts left.",
  );
  await expect(field).toHaveAttribute("aria-invalid", "true");

  await field.fill("123456");
  await field.press("Enter");
  await expect(dialog).toBeHidden();
  await expect(card.getByText("VERIFIED", { exact: true })).toBeVisible();
});
