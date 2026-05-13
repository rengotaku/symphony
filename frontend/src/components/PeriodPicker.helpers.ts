export type PeriodPreset = "7d" | "30d" | "90d" | "custom";

export interface PeriodValue {
  preset: PeriodPreset;
  from: string;
  to: string;
}

export const PRESET_OPTIONS: Array<{ value: PeriodPreset; label: string }> = [
  { value: "7d", label: "7d" },
  { value: "30d", label: "30d" },
  { value: "90d", label: "90d" },
  { value: "custom", label: "Custom" },
];

const PRESET_DAYS: Record<Exclude<PeriodPreset, "custom">, number> = {
  "7d": 7,
  "30d": 30,
  "90d": 90,
};

export function presetRange(
  preset: Exclude<PeriodPreset, "custom">,
  now: Date = new Date()
): { from: string; to: string } {
  const days = PRESET_DAYS[preset];
  const to = new Date(now);
  const from = new Date(now);
  from.setDate(from.getDate() - days);
  return { from: from.toISOString(), to: to.toISOString() };
}
