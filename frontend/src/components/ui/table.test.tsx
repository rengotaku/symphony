import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("@/hooks/useHorizontalScrollState");

import { useHorizontalScrollState } from "@/hooks/useHorizontalScrollState";
import { Table, TableHeader, TableBody, TableRow, TableHead, TableCell } from "./table";

function mockScrollState(canScrollLeft: boolean, canScrollRight: boolean) {
  vi.mocked(useHorizontalScrollState).mockReturnValue({ canScrollLeft, canScrollRight });
}

beforeEach(() => {
  mockScrollState(false, false);
});

function renderTable(props?: React.ComponentPropsWithoutRef<typeof Table>) {
  return render(
    <Table {...props}>
      <TableHeader>
        <TableRow>
          <TableHead>Col</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        <TableRow>
          <TableCell>Cell</TableCell>
        </TableRow>
      </TableBody>
    </Table>
  );
}

describe("Table accessibility", () => {
  it("wraps table in a region landmark", () => {
    renderTable();
    const region = screen.getByRole("region");
    expect(region).toBeInTheDocument();
  });

  it("applies default aria-label to the scroll container", () => {
    renderTable();
    const region = screen.getByRole("region");
    expect(region).toHaveAttribute("aria-label", "Scrollable table");
  });

  it("accepts a custom containerAriaLabel", () => {
    renderTable({ containerAriaLabel: "Metrics table" });
    const region = screen.getByRole("region");
    expect(region).toHaveAttribute("aria-label", "Metrics table");
  });

  it("sets tabIndex=0 on the scroll container for keyboard scrolling", () => {
    renderTable();
    const region = screen.getByRole("region");
    expect(region).toHaveAttribute("tabindex", "0");
  });

  it("still renders the table element", () => {
    renderTable();
    expect(screen.getByRole("table")).toBeInTheDocument();
  });
});

describe("Table scroll overlays", () => {
  it("shows right overlay when canScrollRight is true", () => {
    mockScrollState(false, true);
    const { container } = renderTable();
    const overlays = container.querySelectorAll("[aria-hidden='true']");
    expect(overlays).toHaveLength(1);
    const overlay = overlays[0];
    expect(overlay.className).toContain("right-0");
  });

  it("shows left overlay when canScrollLeft is true", () => {
    mockScrollState(true, false);
    const { container } = renderTable();
    const overlays = container.querySelectorAll("[aria-hidden='true']");
    expect(overlays).toHaveLength(1);
    const overlay = overlays[0];
    expect(overlay.className).toContain("left-0");
  });

  it("shows both overlays when scrolled to middle", () => {
    mockScrollState(true, true);
    const { container } = renderTable();
    const overlays = container.querySelectorAll("[aria-hidden='true']");
    expect(overlays).toHaveLength(2);
  });

  it("shows no overlays when content fits in container", () => {
    mockScrollState(false, false);
    const { container } = renderTable();
    const overlays = container.querySelectorAll("[aria-hidden='true']");
    expect(overlays).toHaveLength(0);
  });

  it("overlays are pointer-events-none so they don't block interaction", () => {
    mockScrollState(false, true);
    const { container } = renderTable();
    const overlay = container.querySelector("[aria-hidden='true']");
    expect(overlay!.className).toContain("pointer-events-none");
  });
});
