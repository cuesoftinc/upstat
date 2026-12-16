import { IngestWatermarkService } from "./ingest-watermark.service";

const service = (commonUrl: string, internalToken: string) =>
  new IngestWatermarkService({ commonUrl, internalToken });

describe("IngestWatermarkService", () => {
  const realFetch = global.fetch;
  beforeEach(() => {
    global.fetch = jest.fn(async () => new Response(null, { status: 200 }));
  });
  afterEach(() => {
    global.fetch = realFetch;
  });

  it("posts the authenticated stamp to common and never sends a timestamp", async () => {
    await service("http://common:8080/", "secret").stamp("org-1", "logs");
    expect(global.fetch).toHaveBeenCalledTimes(1);
    const [url, init] = (global.fetch as jest.Mock).mock.calls[0];
    expect(url).toBe("http://common:8080/internal/v1/ingest-watermark");
    expect(init.method).toBe("POST");
    expect(init.headers).toMatchObject({ "X-Internal-Token": "secret" });
    expect(JSON.parse(init.body as string)).toEqual({
      org_id: "org-1",
      signal: "logs",
    });
  });

  it("makes no call when either setting is missing", async () => {
    await service("", "secret").stamp("org-1", "traces");
    await service("http://common:8080", "").stamp("org-1", "traces");
    expect(global.fetch).not.toHaveBeenCalled();
  });

  it("swallows refusals and transport failures", async () => {
    (global.fetch as jest.Mock).mockResolvedValueOnce(
      new Response("nope", { status: 500 }),
    );
    (global.fetch as jest.Mock).mockRejectedValueOnce(new Error("timeout"));
    await expect(
      service("http://common:8080", "secret").stamp("org-1", "metrics"),
    ).resolves.toBeUndefined();
    await expect(
      service("http://common:8080", "secret").stamp("org-1", "metrics"),
    ).resolves.toBeUndefined();
  });
});
