import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";

import { GitHubApiBreakdown } from "./GitHubApiBreakdown";

describe("GitHubApiBreakdown", () => {
  it("renders empty placeholders when both lists are empty", () => {
    render(
      <GitHubApiBreakdown summary={{ window: "7d", rate_limit: [], api_calls: [] }} />
    );
    expect(screen.getByText(/未取得/)).toBeInTheDocument();
    expect(screen.getByText(/対象 op の記録がありません/)).toBeInTheDocument();
  });

  it("renders rate limit bars and op breakdown rows when data is present", () => {
    render(
      <GitHubApiBreakdown
        summary={{
          window: "7d",
          rate_limit: [
            {
              resource: "graphql",
              limit: 5000,
              remaining: 4500,
              reset_at: "2030-01-01T00:00:00Z",
              observed_at: "2026-05-19T10:00:00Z",
            },
          ],
          api_calls: [
            { op: "projects.FetchItems", count: 100, error_count: 0 },
            { op: "projects.UpdateStatus", count: 20, error_count: 3 },
          ],
        }}
      />
    );

    expect(screen.getByText("graphql")).toBeInTheDocument();
    expect(screen.getByText("projects.FetchItems")).toBeInTheDocument();
    expect(screen.getByText("projects.UpdateStatus")).toBeInTheDocument();
    expect(screen.getByText("3")).toBeInTheDocument();
  });
});
