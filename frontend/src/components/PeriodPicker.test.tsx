import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { PeriodPicker } from "./PeriodPicker";
import { presetRange, type PeriodValue } from "./PeriodPicker.helpers";

const baseValue: PeriodValue = { preset: "7d", from: "", to: "" };

describe("presetRange", () => {
  it("returns a range of 30 days for 30d preset", () => {
    const now = new Date("2026-05-12T00:00:00Z");
    const { from, to } = presetRange("30d", now);
    const fromMs = new Date(from).getTime();
    const toMs = new Date(to).getTime();
    expect(Math.round((toMs - fromMs) / (24 * 60 * 60 * 1000))).toBe(30);
  });
});

describe("PeriodPicker", () => {
  it("only shows custom date inputs when preset=custom", () => {
    const { rerender } = render(<PeriodPicker value={baseValue} onChange={() => {}} />);
    expect(screen.queryByLabelText("From")).not.toBeInTheDocument();

    rerender(
      <PeriodPicker value={{ ...baseValue, preset: "custom" }} onChange={() => {}} />
    );
    expect(screen.getByLabelText("From")).toBeInTheDocument();
    expect(screen.getByLabelText("To")).toBeInTheDocument();
  });

  it("fires onChange with computed range when selecting a non-custom preset", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    render(<PeriodPicker value={baseValue} onChange={onChange} />);
    await user.click(screen.getByRole("radio", { name: "30d" }));
    expect(onChange).toHaveBeenCalledTimes(1);
    const next = onChange.mock.calls[0][0] as PeriodValue;
    expect(next.preset).toBe("30d");
    expect(next.from).not.toBe("");
    expect(next.to).not.toBe("");
  });

  it("switches to custom preset when a custom date is edited", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    render(
      <PeriodPicker value={{ ...baseValue, preset: "custom" }} onChange={onChange} />
    );
    await user.type(screen.getByLabelText("From"), "2026-05-01");
    expect(onChange).toHaveBeenCalled();
    const last = onChange.mock.calls.at(-1)?.[0] as PeriodValue;
    expect(last.preset).toBe("custom");
    expect(last.from).not.toBe("");
  });
});
