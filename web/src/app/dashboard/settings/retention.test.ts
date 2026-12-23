import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { RETENTION_ROWS } from "../../../config/retention";

const SQL_PATH = path.resolve(
  __dirname,
  "../../../../../api/common/migrations/clickhouse/0001_telemetry.sql",
);

/** Tables with a TTL that are intentionally not shown in Settings. */
const INTERNAL_TABLES = new Set<string>([]);
/** Map each table name to its TTL, e.g. otel_logs -> "15 DAY". */
function parseTtls(sql: string): Map<string, string> {
  const ttls = new Map<string, string>();
  const parts = sql.split(/CREATE TABLE IF NOT EXISTS\s+/).slice(1);
  for (const part of parts) {
    const name = part.match(/^(\w+)/)?.[1];
    const ttl = part.match(/\bTTL\b[^\n]*?INTERVAL\s+(\d+)\s+(DAY|MONTH)/);
    if (name && ttl) ttls.set(name, `${ttl[1]} ${ttl[2]}`);
  }
  return ttls;
}

describe("Settings retention rows", () => {
  const ttls = parseTtls(readFileSync(SQL_PATH, "utf8"));

  it("finds TTLs in the migration", () => {
    expect(ttls.size).toBeGreaterThan(0);
  }); // <- this closes the first test

  for (const row of RETENTION_ROWS) {
    it(`${row.label} matches the migration TTL`, () => {
      const expected = `${row.ttl.amount} ${row.ttl.unit}`;
      for (const table of row.tables) {
        expect(ttls.get(table), `${table} has no TTL in the migration`).toBe(
          expected,
        );
      }
    });
  }

  it("has a row for every table that has a TTL in the migration", () => {
    const covered = new Set(RETENTION_ROWS.flatMap((row) => row.tables));
    const missing = [...ttls.keys()].filter(
      (table) => !covered.has(table) && !INTERNAL_TABLES.has(table),
    );
    expect(
      missing,
      `Tables with a TTL but no Settings row: ${missing.join(", ")}`,
    ).toEqual([]);
  });
});
