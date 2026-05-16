import { cn } from "@/lib/utils";
import { formatAbsoluteTime, formatRelativeTime } from "@/lib/format";
import type { Heartbeat } from "@/schemas";

interface HeartbeatPanelProps {
  heartbeat: Heartbeat | undefined;
  loading?: boolean;
  errorMessage?: string | null;
}

const PHASE_ORDER = ["idle", "thinking", "reading", "writing"] as const;

type Phase = (typeof PHASE_ORDER)[number] | "unknown";

const PHASE_CLASS: Record<Phase, string> = {
  idle: "bg-gray-100 text-gray-700 ring-gray-500/20",
  thinking: "bg-purple-100 text-purple-800 ring-purple-600/20",
  reading: "bg-blue-100 text-blue-800 ring-blue-600/20",
  writing: "bg-green-100 text-green-800 ring-green-600/20",
  unknown: "bg-gray-100 text-gray-600 ring-gray-500/20",
};

function classifyPhase(phase: string): Phase {
  return (PHASE_ORDER as readonly string[]).includes(phase)
    ? (phase as Phase)
    : "unknown";
}

function phaseProgress(phase: string): number {
  const idx = PHASE_ORDER.indexOf(phase as (typeof PHASE_ORDER)[number]);
  if (idx < 0) return 0;
  return ((idx + 1) / PHASE_ORDER.length) * 100;
}

interface StatCellProps {
  label: string;
  value: string | number;
  hint?: string;
}

function StatCell({ label, value, hint }: StatCellProps) {
  return (
    <div className="rounded-md border bg-card p-3">
      <div className="text-xs uppercase tracking-wide text-muted-foreground">{label}</div>
      <div className="mt-1 text-2xl font-semibold tabular-nums">{value}</div>
      {hint ? <div className="mt-0.5 text-xs text-muted-foreground">{hint}</div> : null}
    </div>
  );
}

export function HeartbeatPanel({
  heartbeat,
  loading = false,
  errorMessage = null,
}: HeartbeatPanelProps) {
  if (errorMessage) {
    return (
      <div
        role="status"
        className="rounded-md border border-dashed p-4 text-sm text-muted-foreground"
      >
        Heartbeat 未取得: {errorMessage}
      </div>
    );
  }
  if (loading && !heartbeat) {
    return (
      <div
        role="status"
        className="rounded-md border border-dashed p-4 text-sm text-muted-foreground"
      >
        Heartbeat 取得中…
      </div>
    );
  }
  if (!heartbeat) {
    return (
      <div
        role="status"
        className="rounded-md border border-dashed p-4 text-sm text-muted-foreground"
      >
        Heartbeat 未記録
      </div>
    );
  }

  const phase = classifyPhase(heartbeat.phase);
  const progress = phaseProgress(heartbeat.phase);

  return (
    <section aria-label="Heartbeat" className="space-y-3" data-testid="heartbeat-panel">
      <header className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span
            className={cn(
              "inline-flex items-center rounded-md px-2 py-0.5 text-xs font-medium ring-1 ring-inset",
              PHASE_CLASS[phase]
            )}
            data-testid="phase-badge"
          >
            phase: {heartbeat.phase || "—"}
          </span>
          <span className="text-xs text-muted-foreground">
            elapsed {heartbeat.elapsed_min}m
          </span>
        </div>
        <span
          className="text-xs text-muted-foreground"
          title={formatRelativeTime(heartbeat.ts)}
        >
          {formatAbsoluteTime(heartbeat.ts)}
        </span>
      </header>

      <div
        className="h-1.5 w-full overflow-hidden rounded-full bg-muted"
        aria-label="phase progress"
      >
        <div
          className="h-full bg-primary transition-all"
          style={{ width: `${progress}%` }}
        />
      </div>

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <StatCell
          label="Tools"
          value={heartbeat.tools}
          hint={heartbeat.last_tool ? `last: ${heartbeat.last_tool}` : undefined}
        />
        <StatCell label="API calls" value={heartbeat.api} />
        <StatCell label="Modified" value={heartbeat.modified} />
        <StatCell label="Phase" value={heartbeat.phase || "—"} />
      </div>

      {(heartbeat.ci_grace || heartbeat.compact_grace) && (
        <div className="space-y-1 text-xs text-muted-foreground">
          {heartbeat.ci_grace && (
            <div data-testid="ci-grace">
              CI grace until: <span className="font-mono">{heartbeat.ci_grace}</span>
            </div>
          )}
          {heartbeat.compact_grace && (
            <div data-testid="compact-grace">
              Compact grace until:{" "}
              <span className="font-mono">{heartbeat.compact_grace}</span>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
