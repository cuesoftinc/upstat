import { describe, expect, it } from "vitest";
import {
  FAQ_ITEMS,
  INGEST_GRPC_HOST,
  INGEST_HTTP_URL,
  INGEST_KEY_HEADER,
  OTEL_SNIPPETS,
} from "./content";

describe("A5 OTel snippets and the FAQ ingest answer (#345)", () => {
  it("name the ingest hosts and header from system-design.md §7.1", () => {
    expect(INGEST_HTTP_URL).toBe("https://ingest.upstat.cuesoft.io");
    expect(INGEST_GRPC_HOST).toBe("otlp.ingest.upstat.cuesoft.io:443");
    expect(INGEST_KEY_HEADER).toBe("Upstat-Ingest-Key");
  });

  it("set the endpoint and the ingest-key header in every language", () => {
    expect(OTEL_SNIPPETS.map((s) => s.label)).toEqual([
      "Go",
      "Python",
      "Node",
      "k8s",
    ]);
    for (const { label, code } of OTEL_SNIPPETS) {
      expect(code, label).toContain("https://ingest.upstat.cuesoft.io");
      expect(code, label).toContain("Upstat-Ingest-Key");
      expect(code, label).not.toMatch(/4317|4318/);
    }
    const by = Object.fromEntries(OTEL_SNIPPETS.map((s) => [s.label, s.code]));
    expect(by.Go).toContain("otlptracehttp.WithEndpointURL(");
    expect(by.Go).toContain("otlptracehttp.WithHeaders(");
    expect(by.Python).toContain(
      'headers={"Upstat-Ingest-Key": "<your-ingest-key>"}',
    );
    expect(by.Node).toContain(
      'headers: { "Upstat-Ingest-Key": "<your-ingest-key>" }',
    );
    expect(by.k8s).toContain("Upstat-Ingest-Key: ${env:UPSTAT_INGEST_KEY}");
  });

  it("the FAQ names both hosts and the header, and no old ports", () => {
    const answer = FAQ_ITEMS[0].answer;
    expect(answer).toContain(
      "https://ingest.upstat.cuesoft.io for OTLP/HTTP, or otlp.ingest.upstat.cuesoft.io:443 for gRPC",
    );
    expect(answer).toContain("Upstat-Ingest-Key header");
    expect(answer).not.toMatch(/4317|4318/);
  });
});
