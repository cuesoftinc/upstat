import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { DevelopersSection } from "./sections-bottom";
import { GOOD_FIRST_ISSUES_URL } from "./content";

describe("DevelopersSection good first issues (#347)", () => {
  it("links the live good-first-issue list", () => {
    render(<DevelopersSection onGithub={() => {}} />);
    const link = screen.getByRole("link", {
      name: /browse the open good first issues/i,
    });
    expect(link).toHaveAttribute(
      "href",
      "https://github.com/cuesoftinc/upstat/issues?q=label%3A%22good%20first%20issue%22",
    );
    expect(GOOD_FIRST_ISSUES_URL).toBe(link.getAttribute("href"));
  });

  it("hardcodes no issue number", () => {
    const { container } = render(<DevelopersSection onGithub={() => {}} />);
    expect(container.textContent).not.toMatch(/#\d+/);
  });
});
