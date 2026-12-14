import { JsonLogger } from "./json-logger";

describe("JsonLogger release stamp", () => {
  const saved = process.env.DD_VERSION;
  let lines: string[];
  let spy: jest.SpyInstance;

  beforeEach(() => {
    lines = [];
    spy = jest
      .spyOn(process.stdout, "write")
      .mockImplementation((chunk: string | Uint8Array) => {
        lines.push(String(chunk));
        return true;
      });
  });

  afterEach(() => {
    spy.mockRestore();
    if (saved === undefined) delete process.env.DD_VERSION;
    else process.env.DD_VERSION = saved;
  });

  it("carries dd.version when DD_VERSION is set", () => {
    process.env.DD_VERSION = "sha-1a2b3c4";
    new JsonLogger().log("ready");
    expect(JSON.parse(lines[0])["dd.version"]).toBe("sha-1a2b3c4");
  });

  it("carries no dd.version when DD_VERSION is empty", () => {
    process.env.DD_VERSION = " ";
    new JsonLogger().log("ready");
    expect(JSON.parse(lines[0])).not.toHaveProperty("dd.version");
  });
});
