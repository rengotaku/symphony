import type { IssueEvent } from "@/schemas";

export type SingleEventItem = { type: "single"; event: IssueEvent };
export type GroupedEventItem = { type: "grouped"; events: IssueEvent[] };
export type EventDisplayItem = SingleEventItem | GroupedEventItem;

function sameGroupKey(a: IssueEvent, b: IssueEvent): boolean {
  return (
    a.event === b.event &&
    a.actor === b.actor &&
    a.body === b.body &&
    a.comment_id === b.comment_id
  );
}

export function groupConsecutiveEvents(events: IssueEvent[]): EventDisplayItem[] {
  if (events.length === 0) return [];

  const result: EventDisplayItem[] = [];
  let currentGroup: IssueEvent[] = [events[0]];

  for (let i = 1; i < events.length; i++) {
    if (sameGroupKey(events[i - 1], events[i])) {
      currentGroup.push(events[i]);
    } else {
      result.push(
        currentGroup.length >= 2
          ? { type: "grouped", events: currentGroup }
          : { type: "single", event: currentGroup[0] }
      );
      currentGroup = [events[i]];
    }
  }

  result.push(
    currentGroup.length >= 2
      ? { type: "grouped", events: currentGroup }
      : { type: "single", event: currentGroup[0] }
  );

  return result;
}
