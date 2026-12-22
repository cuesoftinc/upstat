/**
 * Retention shown on Settings → Retention. Each row lists the ClickHouse
 * tables it describes; a test parses the TTLs out of
 * api/common/migrations/clickhouse/0001_telemetry.sql and fails if they differ.
 */

export type RetentionUnit = "DAY" | "MONTH";

export interface RetentionRow {
  label: string;
  tables: string[];
  ttl: { amount: number; unit: RetentionUnit };
}

export const RETENTION_ROWS: RetentionRow[] = [
  { label: "Logs", tables: ["otel_logs"], ttl: { amount: 15, unit: "DAY" } },
  {
    label: "Traces",
    tables: ["otel_traces", "otel_traces_trace_id_ts"],
    ttl: { amount: 7, unit: "DAY" },
  },
  {
    label: "Raw metrics",
    tables: [
      "otel_metrics_gauge",
      "otel_metrics_sum",
      "otel_metrics_histogram",
      "otel_metrics_exponential_histogram",
      "otel_metrics_summary",
    ],
    ttl: { amount: 15, unit: "DAY" },
  },
  {
    label: "Metric rollups (1 minute)",
    tables: ["metrics_1m"],
    ttl: { amount: 90, unit: "DAY" },
  },
  {
    label: "Metric rollups (1 hour)",
    tables: ["metrics_1h"],
    ttl: { amount: 13, unit: "MONTH" },
  },
  {
    label: "Check results",
    tables: ["check_results"],
    ttl: { amount: 90, unit: "DAY" },
  },
  {
    label: "Uptime rollups (daily)",
    tables: ["check_uptime_daily"],
    ttl: { amount: 13, unit: "MONTH" },
  },
  { label: "Events", tables: ["events"], ttl: { amount: 90, unit: "DAY" } },
  {
    label: "Event rollups (hourly)",
    tables: ["events_hourly"],
    ttl: { amount: 90, unit: "DAY" },
  },
  {
    label: "Event rollups (daily)",
    tables: ["events_daily"],
    ttl: { amount: 13, unit: "MONTH" },
  },
  {
    label: "Usage metering (hourly)",
    tables: ["usage_hourly"],
    ttl: { amount: 13, unit: "MONTH" },
  },
];

export function formatRetention(ttl: RetentionRow["ttl"]): string {
  const unit = ttl.unit === "DAY" ? "day" : "month";
  return `${ttl.amount} ${unit}${ttl.amount === 1 ? "" : "s"}`;
}
