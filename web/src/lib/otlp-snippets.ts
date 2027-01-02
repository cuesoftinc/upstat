/**
 * OTLP setup snippets shown in onboarding and empty states (#379).
 *
 * The ingest gateway serves OTLP/HTTP on the default HTTPS port, so the endpoint has no
 * port, and it reads the key from the `Upstat-Ingest-Key` header
 * (api/observability/src/otlp/otlp.service.ts). OTel SDKs send that header from
 * OTEL_EXPORTER_OTLP_HEADERS; none of them reads a custom key variable.
 */
export const OTLP_ENDPOINT = "https://ingest.upstat.cuesoft.io";
export const INGEST_KEY_PLACEHOLDER = "<your-ingest-key>";

/** `VAR=value` pairs every OTel SDK reads, with the key filled in or a placeholder. */
export function otlpEnvPairs(key?: string): string[] {
  return [
    `OTEL_EXPORTER_OTLP_ENDPOINT=${OTLP_ENDPOINT}`,
    `OTEL_EXPORTER_OTLP_HEADERS=Upstat-Ingest-Key=${key || INGEST_KEY_PLACEHOLDER}`,
  ];
}

/** Shell lines that export the OTLP settings, one variable per line. */
export function otlpExportLines(key?: string): string {
  return otlpEnvPairs(key)
    .map((pair) => `export ${pair}`)
    .join("\n");
}

/** A Node start command with the OTLP settings set inline. */
export function otlpNodeCommand(key?: string): string {
  return `${otlpEnvPairs(key).join(" \\\n")} node app.js`;
}

/** One-line export for the compact empty-state snippet, optionally turning on an exporter. */
export function otlpOneLine(extra: string[] = []): string {
  return `export ${[...extra, ...otlpEnvPairs()].join(" ")}`;
}
