// Project v2 Status option IDs → human-readable labels. Must mirror
// `internal/config/config.go` (StatusBacklog / StatusReady / … and the
// statusNames map). When the backend rolls out a new state, add the entry
// here too so the Issues page does not regress to a raw 8-char hash.
const STATUS_NAMES: Record<string, string> = {
  "132beccd": "Backlog",
  eb310bc8: "First thing",
  "4cc7ec45": "Discussion",
  // ecacfb03: "Tasks", // removed in #159 — Tasks is no longer an active flow status
  "61e5a76f": "Ready",
  "9df55632": "In progress",
  "5f7caced": "In review",
  efec2bce: "Done",
  "4d0d86c3": "Failed",
};

// statusLabel returns the friendly label for an option ID, or the raw ID
// when unknown (so an operator who customizes SYMPHONY_STATUS_*_ID still
// sees something rather than an empty cell).
export function statusLabel(id: string): string {
  if (!id) return "";
  return STATUS_NAMES[id] ?? id;
}
