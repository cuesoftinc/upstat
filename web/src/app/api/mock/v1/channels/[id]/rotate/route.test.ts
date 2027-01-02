import { beforeEach, expect, it } from "vitest";
import { resetDb } from "@/mocks/store";
import { GET as getChannel } from "../route";
import { GET as listChannels, POST as createChannel } from "../../route";
import { POST } from "./route";

beforeEach(() => resetDb());

const params = (id: string) => ({ params: Promise.resolve({ id }) });
const rotate = (id: string) => POST(new Request("http://mock"), params(id));

it("returns a new webhook secret once and starts verification over", async () => {
  const db = resetDb();
  const hook = db.channels.find((c) => c.kind === "webhook")!;
  hook.health = "verified";
  const first = await rotate(hook.id);
  expect(first.status).toBe(200);
  const body = await first.json();
  expect(body.signing_secret).toMatch(/^[0-9a-f]{48}$/);
  expect(body.health).toBe("unverified");

  const second = await (await rotate(hook.id)).json();
  expect(second.signing_secret).not.toBe(body.signing_secret);

  const read = await (
    await getChannel(new Request("http://mock"), params(hook.id))
  ).json();
  expect(read.signing_secret).toBeUndefined();
});

it("refuses email channels with bad_shape", async () => {
  const mail = resetDb().channels.find((c) => c.kind === "email")!;
  const res = await rotate(mail.id);
  expect(res.status).toBe(400);
  expect((await res.json()).error.code).toBe("bad_shape");
});

it("returns not_found for an unknown channel", async () => {
  expect((await rotate("missing")).status).toBe(404);
});

it("returns a webhook's secret on create and never on list", async () => {
  const created = await createChannel(
    new Request("http://mock", {
      method: "POST",
      body: JSON.stringify({ kind: "webhook", target: "https://x.test/h" }),
    }),
  );
  expect(created.status).toBe(201);
  expect((await created.json()).signing_secret).toMatch(/^[0-9a-f]{48}$/);
  const list = await (await listChannels()).json();
  expect(list.some((c: { signing_secret?: string }) => c.signing_secret)).toBe(
    false,
  );
});

const create = (body: unknown) =>
  createChannel(
    new Request("http://mock", { method: "POST", body: JSON.stringify(body) }),
  );

it("refuses targets the API refuses, with invalid_target", async () => {
  for (const body of [
    { kind: "webhook", target: "http://x.test/h" },
    { kind: "webhook", target: "x.test/h" },
    { kind: "email", target: "ops.example.com" },
  ]) {
    const res = await create(body);
    expect(res.status).toBe(422);
    expect((await res.json()).error.code).toBe("invalid_target");
  }
  expect((await create({ kind: "sms", target: "1" })).status).toBe(422);
});

it("keeps a trimmed name and target on create", async () => {
  const res = await create({
    kind: "email",
    name: " On-call ",
    target: " ops@example.com ",
  });
  const body = await res.json();
  expect(body).toMatchObject({ name: "On-call", target: "ops@example.com" });
  expect(body.signing_secret).toBeUndefined();
});
