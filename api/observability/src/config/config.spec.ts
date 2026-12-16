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
