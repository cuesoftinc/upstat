import { keyPrefix, loadConfig } from "./config";

describe("keyPrefix", () => {
  it.each([
    ["", ""],
    ["upstat:", "upstat:"],
    ["upstat", "upstat:"],
    ["a:b", "a:b:"],
  ])("%j becomes %j", (input, expected) => {
    expect(keyPrefix(input)).toBe(expected);
  });
});

describe("loadConfig redis prefix", () => {
  const base = {
    STORAGE_BUCKET: "b",
    STORAGE_PREFIX: "upstat/test",
    KAFKA_BROKERS: "localhost:9092",
    OTLP_LOADER_ENDPOINT: "http://collector:4318",
  } as NodeJS.ProcessEnv;

  it.each([
    [undefined, "upstat:"],
    ["stg", "stg:"],
    ["stg:", "stg:"],
    ["", ""],
  ])("REDIS_KEY_PREFIX=%j gives %j", (value, expected) => {
    const env = { ...base };
    if (value !== undefined) env.REDIS_KEY_PREFIX = value;
    expect(loadConfig(env).redis.prefix).toBe(expected);
  });
});

describe("loadConfig ingest watermark", () => {
  const base = {
    STORAGE_BUCKET: "b",
    STORAGE_PREFIX: "upstat/test",
    KAFKA_BROKERS: "localhost:9092",
    OTLP_LOADER_ENDPOINT: "http://collector:4318",
  } as NodeJS.ProcessEnv;

  it("reads the common stamp settings and trims the base url", () => {
    const cfg = loadConfig({
      ...base,
      COMMON_URL: "http://common:8080/",
      INTERNAL_TOKEN: " secret ",
    });
    expect(cfg.commonUrl).toBe("http://common:8080");
    expect(cfg.internalToken).toBe("secret");
  });

  it("defaults both to empty so stamping is disabled", () => {
    const cfg = loadConfig(base);
    expect(cfg.commonUrl).toBe("");
    expect(cfg.internalToken).toBe("");
  });
});
