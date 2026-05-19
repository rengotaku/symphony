import { render, screen } from "@testing-library/react";
import { describe, it, expect, afterEach } from "vitest";
import App from "./App";

afterEach(() => {
  // Reset location to root after each test so BrowserRouter starts clean.
  window.history.pushState({}, "", "/");
});

describe("App", () => {
  it("redirects / to /issues", async () => {
    render(<App />);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Issues" })
    ).toBeInTheDocument();
  });

  it("shows Issues navigation link", () => {
    render(<App />);
    expect(screen.getByRole("link", { name: "Issues" })).toBeInTheDocument();
  });

  it("shows Runs navigation link", () => {
    render(<App />);
    expect(screen.getByRole("link", { name: "Runs" })).toBeInTheDocument();
  });

  it("does not show Home navigation link", () => {
    render(<App />);
    expect(screen.queryByRole("link", { name: "Home" })).not.toBeInTheDocument();
  });
});

describe("App routing — /runs/:itemId redirect", () => {
  it("redirects /runs/:itemId to /issues", async () => {
    window.history.pushState({}, "", "/runs/PVTI_1");
    render(<App />);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Issues" })
    ).toBeInTheDocument();
  });
});
