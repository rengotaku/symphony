import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import {
  PRESET_OPTIONS,
  presetRange,
  type PeriodPreset,
  type PeriodValue,
} from "./PeriodPicker.helpers";

function dateInputFromIso(iso: string): string {
  if (!iso) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const year = date.getFullYear();
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${year}-${month}-${day}`;
}

function isoFromDateInput(value: string, end: boolean): string {
  if (!value) return "";
  const suffix = end ? "T23:59:59" : "T00:00:00";
  const local = new Date(`${value}${suffix}`);
  if (Number.isNaN(local.getTime())) return "";
  return local.toISOString();
}

interface PeriodPickerProps {
  value: PeriodValue;
  onChange: (next: PeriodValue) => void;
  disabled?: boolean;
}

export function PeriodPicker({ value, onChange, disabled }: PeriodPickerProps) {
  const handlePresetClick = (preset: PeriodPreset) => {
    if (preset === "custom") {
      onChange({ preset, from: value.from, to: value.to });
      return;
    }
    const { from, to } = presetRange(preset);
    onChange({ preset, from, to });
  };

  const handleDateChange =
    (field: "from" | "to") => (event: React.ChangeEvent<HTMLInputElement>) => {
      const iso = isoFromDateInput(event.target.value, field === "to");
      onChange({ ...value, preset: "custom", [field]: iso });
    };

  return (
    <div className="flex flex-wrap items-end gap-3">
      <div
        role="radiogroup"
        aria-label="Period preset"
        className="inline-flex rounded-md border border-input bg-card p-1 text-sm"
      >
        {PRESET_OPTIONS.map((option) => {
          const active = option.value === value.preset;
          return (
            <button
              key={option.value}
              type="button"
              role="radio"
              aria-checked={active}
              disabled={disabled}
              onClick={() => handlePresetClick(option.value)}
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
      {value.preset === "custom" && (
        <div className="flex items-end gap-2">
          <label className="flex flex-col gap-1 text-xs font-medium text-muted-foreground">
            <span>From</span>
            <Input
              type="date"
              value={dateInputFromIso(value.from)}
              onChange={handleDateChange("from")}
              disabled={disabled}
              aria-label="From"
            />
          </label>
          <label className="flex flex-col gap-1 text-xs font-medium text-muted-foreground">
            <span>To</span>
            <Input
              type="date"
              value={dateInputFromIso(value.to)}
              onChange={handleDateChange("to")}
              disabled={disabled}
              aria-label="To"
            />
          </label>
        </div>
      )}
    </div>
  );
}
