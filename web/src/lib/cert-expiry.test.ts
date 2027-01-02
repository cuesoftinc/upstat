import { describe, expect, it } from "vitest";
import { certExpiry, CERT_WARN_DAYS } from "./cert-expiry";
import { DAY, HOUR } from "./format";

const now = Date.parse("2027-01-02T09:00:00Z");

describe("certExpiry", () => {
  it("is null without a certificate", () => {
    expect(certExpiry(null, now)).toBeNull();
    expect(certExpiry("not a date", now)).toBeNull();
  });

  it("gives the UTC date and the days left", () => {
    expect(certExpiry("2027-03-12T23:59:59Z", now)).toEqual({
      date: "12 Mar 2027",
      daysLeft: 69,
      relative: "in 69 days",
      tone: "ok",
    });
  });

  it("warns inside the warning window", () => {
    const e = certExpiry(new Date(now + 9 * DAY + HOUR).toISOString(), now);
    expect(e).toMatchObject({
      daysLeft: 9,
      relative: "in 9 days",
      tone: "warn",
    });
    expect(
      certExpiry(new Date(now + CERT_WARN_DAYS * DAY).toISOString(), now)?.tone,
    ).toBe("ok");
    expect(
      certExpiry(new Date(now + DAY + HOUR).toISOString(), now)?.relative,
    ).toBe("in 1 day");
    expect(
      certExpiry(new Date(now + 2 * HOUR).toISOString(), now)?.relative,
    ).toBe("today");
  });

  it("says when it has expired", () => {
    expect(
      certExpiry(new Date(now - 3 * DAY - HOUR).toISOString(), now),
    ).toMatchObject({
      relative: "expired 3 days ago",
      tone: "expired",
    });
    expect(certExpiry(new Date(now - HOUR).toISOString(), now)?.relative).toBe(
      "expired today",
    );
  });
});
