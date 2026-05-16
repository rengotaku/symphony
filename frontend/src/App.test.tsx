import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import App from "./App";

describe("App", () => {
  it("renders the runs page title by default", async () => {
    render(<App />);
    expect(await screen.findByText("History runs")).toBeInTheDocument();
  });

  it("shows the Runs navigation link", () => {
    render(<App />);
    expect(screen.getByRole("link", { name: "Runs" })).toBeInTheDocument();
  });
});
