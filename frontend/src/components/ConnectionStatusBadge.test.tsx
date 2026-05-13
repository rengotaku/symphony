import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";

import { ConnectionStatusBadge } from "./ConnectionStatusBadge";

describe("ConnectionStatusBadge", () => {
  it("renders the status label", () => {
    render(<ConnectionStatusBadge status="open" />);
    expect(screen.getByTestId("connection-status-badge")).toHaveAttribute(
      "data-status",
      "open"
    );
    expect(screen.getByTestId("connection-status-badge")).toHaveTextContent("接続済み");
  });

  it("shows attempt counter while reconnecting", () => {
    render(<ConnectionStatusBadge status="reconnecting" attempt={2} />);
    expect(screen.getByTestId("connection-status-badge")).toHaveTextContent("(2)");
  });

  it("hides attempt counter when status is open", () => {
    render(<ConnectionStatusBadge status="open" attempt={4} />);
    expect(screen.getByTestId("connection-status-badge")).not.toHaveTextContent("(4)");
  });
});
