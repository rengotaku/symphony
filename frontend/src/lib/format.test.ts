import { describe, it, expect } from "vitest";
import {
  formatAbsoluteTime,
  formatDuration,
  formatRelativeTime,
  formatTokens,
} from "./format";

describe("formatTokens", () => {
  it("inserts thousand separators", () => {
    expect(formatTokens(1234567)).toBe("1,234,567");
  });

  it("handles zero", () => {
    expect(formatTokens(0)).toBe("0");
  });
});

describe("formatDuration", () => {
  it("renders seconds when under a minute", () => {
    expect(formatDuration(45)).toBe("45s");
  });

  it("renders minutes and seconds when under an hour", () => {
    expect(formatDuration(125)).toBe("2m 5s");
  });

  it("renders hours and minutes when over an hour", () => {
    expect(formatDuration(3725)).toBe("1h 2m");
  });

  it("returns dash for negative input", () => {
    expect(formatDuration(-1)).toBe("—");
  });
});

describe("formatAbsoluteTime", () => {
  it("formats an ISO timestamp", () => {
    const out = formatAbsoluteTime("2026-05-12T10:00:00Z");
    expect(out).toMatch(/2026/);
  });

  it("returns dash for empty input", () => {
    expect(formatAbsoluteTime("")).toBe("—");
  });
});

describe("formatRelativeTime", () => {
  it("returns a string describing time difference", () => {
    const now = new Date("2026-05-12T11:00:00Z");
    const out = formatRelativeTime("2026-05-12T10:00:00Z", now);
    expect(out).not.toBe("");
  });
});
