import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { IssueEventsTable } from "./IssueEventsTable";
import type { IssueEvent } from "@/schemas";

function makeEvent(overrides: Partial<IssueEvent> = {}): IssueEvent {
  return {
    id: 1,
    event: "test.event",
    actor: "system",
    comment_id: 0,
    body: "",
    at: "2026-05-18T10:00:00Z",
    ...overrides,
  };
}

describe("IssueEventsTable", () => {
  it("renders a table element", () => {
    render(<IssueEventsTable events={[makeEvent()]} />);
    expect(screen.getByRole("table")).toBeInTheDocument();
  });

  it("shows event name in the row", () => {
    render(<IssueEventsTable events={[makeEvent({ event: "bot.dispatch.replied" })]} />);
    expect(screen.getByText("bot.dispatch.replied")).toBeInTheDocument();
  });

  it("shows actor column", () => {
    render(<IssueEventsTable events={[makeEvent({ actor: "user:alice" })]} />);
    expect(screen.getByText("user:alice")).toBeInTheDocument();
  });

  it("shows '—' when actor is empty", () => {
    render(<IssueEventsTable events={[makeEvent({ actor: "" })]} />);
    expect(screen.getByText("—")).toBeInTheDocument();
  });

  it("shows comment_id as #N when present", () => {
    render(<IssueEventsTable events={[makeEvent({ comment_id: 123 })]} />);
    expect(screen.getByText("#123")).toBeInTheDocument();
  });

  it("shows no toggle button for no-body row", () => {
    render(<IssueEventsTable events={[makeEvent({ event: "test.event", body: "" })]} />);
    expect(
      screen.queryByRole("button", { name: /test\.event/i })
    ).not.toBeInTheDocument();
  });

  describe("EventRow body toggle", () => {
    const eventWithBody: IssueEvent = {
      id: 1,
      event: "bot.dispatch.replied",
      actor: "bot",
      comment_id: 0,
      body: "hello world",
      at: "2026-05-18T10:00:00Z",
    };

    it("shows toggle button with aria-expanded=false by default", () => {
      render(<IssueEventsTable events={[eventWithBody]} />);
      const btn = screen.getByRole("button", { name: /bot\.dispatch\.replied/i });
      expect(btn).toBeInTheDocument();
      expect(btn).toHaveAttribute("aria-expanded", "false");
    });

    it("hides body by default", () => {
      render(<IssueEventsTable events={[eventWithBody]} />);
      expect(screen.queryByText("hello world")).not.toBeInTheDocument();
    });

    it("shows body after clicking toggle", async () => {
      render(<IssueEventsTable events={[eventWithBody]} />);
      await userEvent.click(
        screen.getByRole("button", { name: /bot\.dispatch\.replied/i })
      );
      expect(screen.getByText("hello world")).toBeInTheDocument();
    });

    it("hides body after clicking toggle twice", async () => {
      render(<IssueEventsTable events={[eventWithBody]} />);
      const btn = screen.getByRole("button", { name: /bot\.dispatch\.replied/i });
      await userEvent.click(btn);
      await userEvent.click(btn);
      expect(screen.queryByText("hello world")).not.toBeInTheDocument();
    });

    it("updates aria-expanded to true on expand", async () => {
      render(<IssueEventsTable events={[eventWithBody]} />);
      const btn = screen.getByRole("button", { name: /bot\.dispatch\.replied/i });
      await userEvent.click(btn);
      expect(btn).toHaveAttribute("aria-expanded", "true");
    });
  });

  describe("GroupedEventRow", () => {
    const groupedEvents: IssueEvent[] = [
      {
        id: 5,
        event: "bot.tasks.skip",
        actor: "system",
        comment_id: 0,
        body: "",
        at: "2026-05-18T12:00:04Z",
      },
      {
        id: 4,
        event: "bot.tasks.skip",
        actor: "system",
        comment_id: 0,
        body: "",
        at: "2026-05-18T11:00:03Z",
      },
      {
        id: 3,
        event: "bot.tasks.skip",
        actor: "system",
        comment_id: 0,
        body: "",
        at: "2026-05-18T10:00:02Z",
      },
    ];

    it("shows × N count for grouped events", () => {
      render(<IssueEventsTable events={groupedEvents} />);
      expect(screen.getByText("× 3")).toBeInTheDocument();
    });

    it("shows toggle button for grouped row", () => {
      render(<IssueEventsTable events={groupedEvents} />);
      expect(
        screen.getByRole("button", { name: /bot\.tasks\.skip/i })
      ).toBeInTheDocument();
    });

    it("shows time range for grouped row", () => {
      render(<IssueEventsTable events={groupedEvents} />);
      expect(screen.getByText(/10:00:02.*〜.*12:00:04/)).toBeInTheDocument();
    });

    it("hides sub-event IDs when collapsed", () => {
      render(<IssueEventsTable events={groupedEvents} />);
      expect(screen.queryByText("#5")).not.toBeInTheDocument();
    });

    it("shows sub-event IDs after clicking toggle", async () => {
      render(<IssueEventsTable events={groupedEvents} />);
      await userEvent.click(screen.getByRole("button", { name: /bot\.tasks\.skip/i }));
      expect(screen.getByText("#5")).toBeInTheDocument();
      expect(screen.getByText("#4")).toBeInTheDocument();
      expect(screen.getByText("#3")).toBeInTheDocument();
    });

    it("hides sub-event IDs after clicking toggle twice", async () => {
      render(<IssueEventsTable events={groupedEvents} />);
      const btn = screen.getByRole("button", { name: /bot\.tasks\.skip/i });
      await userEvent.click(btn);
      await userEvent.click(btn);
      expect(screen.queryByText("#5")).not.toBeInTheDocument();
    });
  });

  describe("column alignment", () => {
    it("renders rows for both body and no-body events with same event column position", () => {
      const events: IssueEvent[] = [
        {
          id: 1,
          event: "event.a",
          actor: "sys",
          comment_id: 0,
          body: "",
          at: "2026-05-18T10:00:00Z",
        },
        {
          id: 2,
          event: "event.b",
          actor: "sys",
          comment_id: 0,
          body: "some body",
          at: "2026-05-18T10:00:01Z",
        },
      ];
      render(<IssueEventsTable events={events} />);
      expect(screen.getByText("event.a")).toBeInTheDocument();
      expect(screen.getByText("event.b")).toBeInTheDocument();
      // body row has toggle button; no-body row does not
      expect(screen.getByRole("button", { name: /event\.b/i })).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /event\.a/i })).not.toBeInTheDocument();
    });

    it("renders correct number of table rows (no body expansion)", () => {
      const events: IssueEvent[] = [
        makeEvent({ id: 1, event: "event.first" }),
        makeEvent({ id: 2, event: "event.second" }),
        makeEvent({ id: 3, event: "event.third" }),
      ];
      render(<IssueEventsTable events={events} />);
      // 3 data rows + 1 header row = 4 rows total
      expect(screen.getAllByRole("row")).toHaveLength(4);
    });
  });
});
