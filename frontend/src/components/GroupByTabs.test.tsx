import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { GroupByTabs } from "./GroupByTabs";

describe("GroupByTabs", () => {
  it("marks the active tab with aria-selected=true", () => {
    render(<GroupByTabs value="model" onChange={() => {}} />);
    expect(screen.getByRole("tab", { name: "Model" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(screen.getByRole("tab", { name: "Day" })).toHaveAttribute(
      "aria-selected",
      "false"
    );
  });

  it("fires onChange with the selected groupBy value", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    render(<GroupByTabs value="day" onChange={onChange} />);
    await user.click(screen.getByRole("tab", { name: "Repo" }));
    expect(onChange).toHaveBeenCalledWith("repo");
  });
});
