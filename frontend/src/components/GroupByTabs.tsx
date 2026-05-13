import { cn } from "@/lib/utils";
import type { AggregateGroupBy } from "@/schemas";

const OPTIONS: Array<{ value: AggregateGroupBy; label: string }> = [
  { value: "day", label: "Day" },
  { value: "model", label: "Model" },
  { value: "repo", label: "Repo" },
];

interface GroupByTabsProps {
  value: AggregateGroupBy;
  onChange: (next: AggregateGroupBy) => void;
  disabled?: boolean;
}

export function GroupByTabs({ value, onChange, disabled }: GroupByTabsProps) {
  return (
    <div
      role="tablist"
      aria-label="Group by"
      className="inline-flex rounded-md border border-input bg-card p-1 text-sm"
    >
      {OPTIONS.map((option) => {
        const active = option.value === value;
        return (
          <button
            key={option.value}
            type="button"
            role="tab"
            aria-selected={active}
            disabled={disabled}
            onClick={() => onChange(option.value)}
            className={cn(
              "rounded px-3 py-1 font-medium transition-colors",
              active
                ? "bg-primary text-primary-foreground"
                : "text-muted-foreground hover:text-foreground",
              disabled && "opacity-50"
            )}
          >
            {option.label}
          </button>
        );
      })}
    </div>
  );
}
