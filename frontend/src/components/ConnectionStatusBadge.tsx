import { cn } from "@/lib/utils";
import type { StreamStatus } from "@/hooks";

const STATUS_LABEL: Record<StreamStatus, string> = {
  connecting: "接続中…",
  open: "接続済み",
  reconnecting: "再接続中…",
  error: "切断",
  closed: "停止",
};

const STATUS_CLASS: Record<StreamStatus, string> = {
  connecting: "bg-amber-100 text-amber-800 ring-amber-600/20",
  open: "bg-green-100 text-green-800 ring-green-600/20",
  reconnecting: "bg-amber-100 text-amber-800 ring-amber-600/20",
  error: "bg-red-100 text-red-800 ring-red-600/20",
  closed: "bg-gray-100 text-gray-700 ring-gray-500/20",
};

interface ConnectionStatusBadgeProps {
  status: StreamStatus;
  attempt?: number;
}

export function ConnectionStatusBadge({
  status,
  attempt = 0,
}: ConnectionStatusBadgeProps) {
  const showAttempt = status === "reconnecting" && attempt > 0;
  return (
    <span
      aria-label={`SSE 接続状態: ${STATUS_LABEL[status]}`}
      className={cn(
        "inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-xs font-medium ring-1 ring-inset",
        STATUS_CLASS[status]
      )}
      data-testid="connection-status-badge"
      data-status={status}
    >
      <span
        aria-hidden
        className={cn(
          "inline-block h-1.5 w-1.5 rounded-full",
          status === "open"
            ? "bg-green-600"
            : status === "error"
              ? "bg-red-600"
              : status === "reconnecting" || status === "connecting"
                ? "bg-amber-500 animate-pulse"
                : "bg-gray-500"
        )}
      />
      {STATUS_LABEL[status]}
      {showAttempt ? ` (${attempt})` : ""}
    </span>
  );
}
