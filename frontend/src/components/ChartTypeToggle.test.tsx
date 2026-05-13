import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { ChartTypeToggle } from "./ChartTypeToggle";

describe("ChartTypeToggle", () => {
  it("indicates the active chart type via aria-checked", () => {
    render(<ChartTypeToggle value="line" onChange={() => {}} />);
    expect(screen.getByRole("radio", { name: "Line" })).toHaveAttribute(
      "aria-checked",
      "true"
    );
    expect(screen.getByRole("radio", { name: "Bar" })).toHaveAttribute(
      "aria-checked",
      "false"
    );
  });

  it("fires onChange when a non-active type is clicked", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    render(<ChartTypeToggle value="stacked-bar" onChange={onChange} />);
    await user.click(screen.getByRole("radio", { name: "Line" }));
    expect(onChange).toHaveBeenCalledWith("line");
  });

  it("disables buttons when disabled prop is set", () => {
    render(<ChartTypeToggle value="stacked-bar" onChange={() => {}} disabled />);
    expect(screen.getByRole("radio", { name: "Bar" })).toBeDisabled();
    expect(screen.getByRole("radio", { name: "Line" })).toBeDisabled();
  });
});
