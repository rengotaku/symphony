import type { PhaseSegment } from "@/hooks/useRunLogStream";

interface PhaseTimelineProps {
  segments: PhaseSegment[];
}

const PHASE_BAR_CLASS: Record<string, string> = {
  idle: "bg-gray-300",
  thinking: "bg-purple-400",
  reading: "bg-blue-400",
  writing: "bg-green-400",
};
const DEFAULT_PHASE_BAR_CLASS = "bg-gray-400";

function formatDuration(seconds: number): string {
  if (seconds < 60) return `${Math.round(seconds)}s`;
  const mins = Math.floor(seconds / 60);
  const secs = Math.round(seconds % 60);
  if (mins < 60) return secs > 0 ? `${mins}m${secs}s` : `${mins}m`;
  const hours = Math.floor(mins / 60);
  const remMins = mins % 60;
  return remMins > 0 ? `${hours}h${remMins}m` : `${hours}h`;
}

export function PhaseTimeline({ segments }: PhaseTimelineProps) {
  if (segments.length === 0) {
    return (
      <div
        role="status"
        data-testid="phase-timeline-empty"
        className="rounded-md border border-dashed p-4 text-center text-sm text-muted-foreground"
      >
        Phase 遷移は記録されていません
      </div>
    );
  }

  const totalDuration = segments.reduce((sum, s) => sum + s.durationSec, 0);

  return (
    <section
      aria-label="Phase timeline"
      data-testid="phase-timeline"
      className="space-y-2"
    >
      <div className="flex h-5 w-full overflow-hidden rounded">
        {segments.map((seg, i) => {
          const flex = totalDuration > 0 ? seg.durationSec : 1;
          const label = seg.endedAt
            ? `${seg.phase} (${formatDuration(seg.durationSec)})`
            : `${seg.phase} (${formatDuration(seg.durationSec)} 進行中)`;
          return (
            <div
              key={i}
              data-testid="phase-segment"
              data-phase={seg.phase}
              className={PHASE_BAR_CLASS[seg.phase] ?? DEFAULT_PHASE_BAR_CLASS}
              style={{ flex }}
              title={label}
            />
          );
        })}
      </div>
      <div className="flex flex-wrap gap-x-1 font-mono text-xs text-muted-foreground">
        {segments.map((seg, i) => (
          <span key={i} data-testid="phase-label">
            {i > 0 && <span className="mx-0.5 text-muted-foreground/50">→</span>}
            <span className="font-medium">{seg.phase}</span>{" "}
            {seg.endedAt ? (
              <span>{formatDuration(seg.durationSec)}</span>
            ) : (
              <span>
                {formatDuration(seg.durationSec)}{" "}
                <span className="text-muted-foreground/70">(進行中)</span>
              </span>
            )}
          </span>
        ))}
      </div>
    </section>
  );
}
