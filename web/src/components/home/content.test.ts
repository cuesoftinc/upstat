import { describe, expect, it } from "vitest";
import { FAQ_ITEMS, PLAN_ROWS } from "./content";

// #346: every plan row and the retention answer must match what ships.
describe("home plan table", () => {
  it("offers nothing that does not exist", () => {
    const features = PLAN_ROWS.map((row) => row.feature).join(" | ");
    expect(features).not.toMatch(/StatsD|SAML|backups/i);
  });
});

describe("retention FAQ", () => {
  it("states the ClickHouse TTL windows instead of a settings page", () => {
    const item = FAQ_ITEMS.find((faq) => /retention/i.test(faq.question));
    expect(item?.answer).toContain("traces 7 days");
    expect(item?.answer).toContain("logs and raw metrics 15 days");
    expect(item?.answer).toContain("13 months");
    expect(item?.answer).not.toMatch(/Settings/);
  });
});
