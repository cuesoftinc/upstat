import { expect, it } from "vitest";
import { getDb, resetDb } from "./store";
import { monitorHistory } from "./uptime-data";

it("seeds monitors and check history at 60 s or slower", () => {
  resetDb();
  const now = Date.now();
  for (const monitor of getDb().monitors) {
    expect(monitor.interval_seconds).toBeGreaterThanOrEqual(60);
  }
  const { recent_checks } = monitorHistory(
    { ...getDb().monitors[0], interval_seconds: 30 },
    now,
    { start: 0, end: 0, services: [] },
  );
  const [latest, previous] = recent_checks.map((c) => Date.parse(c.checked_at));
  expect(latest - previous).toBe(60_000);
});
