import { cn } from "@/lib/utils";

export type ChartType = "stacked-bar" | "line";

const OPTIONS: Array<{ value: ChartType; label: string }> = [
  { value: "stacked-bar", label: "Bar" },
  { value: "line", label: "Line" },
];

interface ChartTypeToggleProps {
  value: ChartType;
  onChange: (next: ChartType) => void;
  disabled?: boolean;
}

export function ChartTypeToggle({ value, onChange, disabled }: ChartTypeToggleProps) {
  return (
    <div
      role="radiogroup"
      aria-label="Chart type"
      className="inline-flex rounded-md border border-input bg-card p-1 text-sm"
    >
      {OPTIONS.map((option) => {
        const active = option.value === value;
        return (
          <button
            key={option.value}
            type="button"
            role="radio"
            aria-checked={active}
            disabled={disabled}
            onClick={() => onChange(option.value)}
            className={cn(
              "rounded px-3 py-1 font-medium transition-colors",
              active
                ? "bg-primary text-primary-foreground"
                : "text-muted-foreground hover:text-foreground",
              disabled && "cursor-not-allowed opacity-50"
            )}
          >
            {option.label}
          </button>
        );
      })}
    </div>
  );
}
