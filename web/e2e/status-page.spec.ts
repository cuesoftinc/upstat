import { expect, test } from "@playwright/test";

test("status page: an unknown slug returns HTTP 404 with the branded page", async ({
  page,
}) => {
  const res = await page.goto("/status/does-not-exist");
  expect(res?.status()).toBe(404);
  await expect(
    page.getByRole("heading", { name: "Status page not found" }),
  ).toBeVisible();
});

test("status page: an upstream failure shows 'temporarily unavailable', not 'not found'", async ({
  page,
}) => {
  await page.goto("/status/__upstream-error__");
  await expect(
    page.getByRole("heading", { name: "Status temporarily unavailable" }),
  ).toBeVisible();
  await expect(page.getByText("Status page not found")).toHaveCount(0);
});
