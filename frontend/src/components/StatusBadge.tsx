import { cn } from "@/lib/utils";

interface StatusBadgeProps {
  status: string;
}

function classify(status: string): "success" | "failure" | "running" | "other" {
  const normalized = status.toLowerCase();
  if (
    normalized === "failed" ||
    normalized === "failure" ||
    normalized === "error"
  ) {
    return "failure";
  }
  if (
    normalized === "running" ||
    normalized === "in_progress" ||
    normalized === "in progress"
  ) {
    return "running";
  }
  if (
    normalized === "in review" ||
    normalized === "done" ||
    normalized === "completed" ||
    normalized === "success" ||
    normalized === "succeeded"
  ) {
    return "success";
  }
  return "other";
}

const variantClass: Record<ReturnType<typeof classify>, string> = {
  success: "bg-green-100 text-green-800 ring-green-600/20",
  failure: "bg-red-100 text-red-800 ring-red-600/20",
  running: "bg-blue-100 text-blue-800 ring-blue-600/20",
  other: "bg-gray-100 text-gray-700 ring-gray-500/20",
};

export function StatusBadge({ status }: StatusBadgeProps) {
  const variant = classify(status);
  return (
    <span
      className={cn(
        "inline-flex items-center rounded-md px-2 py-0.5 text-xs font-medium ring-1 ring-inset",
        variantClass[variant]
      )}
    >
      {status || "—"}
    </span>
  );
}
