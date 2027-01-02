import { describe, expect, it } from "vitest";
import {
  otlpExportLines,
  otlpNodeCommand,
  otlpOneLine,
} from "@/lib/otlp-snippets";

describe("OTLP setup snippets (#379)", () => {
  it("exports the standard OTel endpoint and header with the org's key", () => {
    expect(otlpExportLines("ik_123")).toBe(
      "export OTEL_EXPORTER_OTLP_ENDPOINT=https://ingest.upstat.cuesoft.io\n" +
        "export OTEL_EXPORTER_OTLP_HEADERS=Upstat-Ingest-Key=ik_123",
    );
  });

  it("sets the same variables inline for Node", () => {
    expect(otlpNodeCommand("ik_123")).toBe(
      "OTEL_EXPORTER_OTLP_ENDPOINT=https://ingest.upstat.cuesoft.io \\\n" +
        "OTEL_EXPORTER_OTLP_HEADERS=Upstat-Ingest-Key=ik_123 node app.js",
    );
  });

  it("uses a placeholder when the key is not known", () => {
    expect(otlpExportLines(undefined)).toContain(
      "Upstat-Ingest-Key=<your-ingest-key>",
    );
    expect(otlpOneLine(["OTEL_TRACES_EXPORTER=otlp"])).toBe(
      "export OTEL_TRACES_EXPORTER=otlp " +
        "OTEL_EXPORTER_OTLP_ENDPOINT=https://ingest.upstat.cuesoft.io " +
        "OTEL_EXPORTER_OTLP_HEADERS=Upstat-Ingest-Key=<your-ingest-key>",
    );
  });

  it("never uses port 4318 or the UPSTAT_INGEST_KEY variable", () => {
    for (const s of [
      otlpExportLines("k"),
      otlpNodeCommand("k"),
      otlpOneLine(),
    ]) {
      expect(s).not.toContain(":4318");
      expect(s).not.toContain("UPSTAT_INGEST_KEY");
    }
  });
});
