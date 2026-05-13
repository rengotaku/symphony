import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { StatusBadge } from "./StatusBadge";

describe("StatusBadge", () => {
  it("renders the status text", () => {
    render(<StatusBadge status="In review" />);
    expect(screen.getByText("In review")).toBeInTheDocument();
  });

  it("uses the success variant for In review", () => {
    render(<StatusBadge status="In review" />);
    expect(screen.getByText("In review").className).toMatch(/green/);
  });

  it("uses the failure variant for Failed", () => {
    render(<StatusBadge status="Failed" />);
    expect(screen.getByText("Failed").className).toMatch(/red/);
  });

  it("falls back to dash for empty status", () => {
    render(<StatusBadge status="" />);
    expect(screen.getByText("—")).toBeInTheDocument();
  });
});
