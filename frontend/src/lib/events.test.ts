import { describe, it, expect } from "vitest";
import type { IssueEvent } from "@/schemas";
import { groupConsecutiveEvents } from "./events";

function makeEvent(overrides: Partial<IssueEvent> & { id: number }): IssueEvent {
  return {
    event: "bot.tasks.skip",
    actor: "system",
    comment_id: 0,
    body: "",
    at: `2026-05-18T10:00:0${overrides.id}Z`,
    ...overrides,
  };
}

describe("groupConsecutiveEvents", () => {
  it("returns empty array for empty input", () => {
    expect(groupConsecutiveEvents([])).toEqual([]);
  });

  it("wraps a single event as a single item", () => {
    const ev = makeEvent({ id: 1 });
    const result = groupConsecutiveEvents([ev]);
    expect(result).toEqual([{ type: "single", event: ev }]);
  });

  it("keeps two different events as separate single items", () => {
    const a = makeEvent({ id: 1, event: "bot.dispatch.received" });
    const b = makeEvent({ id: 2, event: "bot.dispatch.replied" });
    const result = groupConsecutiveEvents([a, b]);
    expect(result).toEqual([
      { type: "single", event: a },
      { type: "single", event: b },
    ]);
  });

  it("groups two consecutive identical events", () => {
    const a = makeEvent({ id: 1 });
    const b = makeEvent({ id: 2 });
    const result = groupConsecutiveEvents([a, b]);
    expect(result).toEqual([{ type: "grouped", events: [a, b] }]);
  });

  it("groups three consecutive identical events", () => {
    const events = [makeEvent({ id: 1 }), makeEvent({ id: 2 }), makeEvent({ id: 3 })];
    const result = groupConsecutiveEvents(events);
    expect(result).toEqual([{ type: "grouped", events }]);
  });

  it("splits groups correctly: single, grouped(3), single", () => {
    const a = makeEvent({ id: 1, event: "bot.dispatch.received" });
    const b = makeEvent({ id: 2 });
    const c = makeEvent({ id: 3 });
    const d = makeEvent({ id: 4 });
    const e = makeEvent({ id: 5, event: "bot.tasks.complete" });
    const result = groupConsecutiveEvents([a, b, c, d, e]);
    expect(result).toEqual([
      { type: "single", event: a },
      { type: "grouped", events: [b, c, d] },
      { type: "single", event: e },
    ]);
  });

  it("does not group events that differ only in body", () => {
    const a = makeEvent({ id: 1, body: "body-a" });
    const b = makeEvent({ id: 2, body: "body-b" });
    const result = groupConsecutiveEvents([a, b]);
    expect(result).toEqual([
      { type: "single", event: a },
      { type: "single", event: b },
    ]);
  });

  it("does not group events that differ only in comment_id", () => {
    const a = makeEvent({ id: 1, comment_id: 100 });
    const b = makeEvent({ id: 2, comment_id: 101 });
    const result = groupConsecutiveEvents([a, b]);
    expect(result).toEqual([
      { type: "single", event: a },
      { type: "single", event: b },
    ]);
  });

  it("does not group events that differ only in actor", () => {
    const a = makeEvent({ id: 1, actor: "system" });
    const b = makeEvent({ id: 2, actor: "bot" });
    const result = groupConsecutiveEvents([a, b]);
    expect(result).toEqual([
      { type: "single", event: a },
      { type: "single", event: b },
    ]);
  });

  it("does not group non-adjacent identical events", () => {
    const skip = makeEvent({ id: 1 });
    const other = makeEvent({ id: 2, event: "bot.tasks.start" });
    const skip2 = makeEvent({ id: 3 });
    const result = groupConsecutiveEvents([skip, other, skip2]);
    expect(result).toEqual([
      { type: "single", event: skip },
      { type: "single", event: other },
      { type: "single", event: skip2 },
    ]);
  });

  it("handles two separate groups of consecutive duplicates", () => {
    const a1 = makeEvent({ id: 1 });
    const a2 = makeEvent({ id: 2 });
    const b1 = makeEvent({ id: 3, event: "bot.tasks.start" });
    const b2 = makeEvent({ id: 4, event: "bot.tasks.start" });
    const result = groupConsecutiveEvents([a1, a2, b1, b2]);
    expect(result).toEqual([
      { type: "grouped", events: [a1, a2] },
      { type: "grouped", events: [b1, b2] },
    ]);
  });
});
