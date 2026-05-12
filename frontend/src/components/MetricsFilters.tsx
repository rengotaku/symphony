import { Input } from "@/components/ui/input";

export interface MetricsFiltersValue {
  repo: string;
  issue_kind: string;
  model: string;
  from: string;
  to: string;
}

export interface MetricsFiltersOptions {
  repos: string[];
  issueKinds: string[];
  models: string[];
}

interface MetricsFiltersProps {
  value: MetricsFiltersValue;
  onChange: (next: MetricsFiltersValue) => void;
  options: MetricsFiltersOptions;
  disabled?: boolean;
}

function isoFromDateInput(value: string, end: boolean): string {
  if (!value) return "";
  const suffix = end ? "T23:59:59" : "T00:00:00";
  const local = new Date(`${value}${suffix}`);
  if (Number.isNaN(local.getTime())) return "";
  return local.toISOString();
}

function dateInputFromIso(iso: string): string {
  if (!iso) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const year = date.getFullYear();
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${year}-${month}-${day}`;
}

export function MetricsFilters({
  value,
  onChange,
  options,
  disabled,
}: MetricsFiltersProps) {
  const handleSelectChange =
    (field: keyof MetricsFiltersValue) =>
    (event: React.ChangeEvent<HTMLSelectElement>) => {
      onChange({ ...value, [field]: event.target.value });
    };

  const handleDateChange =
    (field: "from" | "to") => (event: React.ChangeEvent<HTMLInputElement>) => {
      const iso = isoFromDateInput(event.target.value, field === "to");
      onChange({ ...value, [field]: iso });
    };

  const reset = () => {
    onChange({ repo: "", issue_kind: "", model: "", from: "", to: "" });
  };

  return (
    <div className="grid grid-cols-1 gap-3 rounded-md border bg-card p-4 sm:grid-cols-2 lg:grid-cols-5">
      <FilterField label="Repo">
        <select
          className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm"
          value={value.repo}
          onChange={handleSelectChange("repo")}
          disabled={disabled}
        >
          <option value="">All</option>
          {options.repos.map((repo) => (
            <option key={repo} value={repo}>
              {repo}
            </option>
          ))}
        </select>
      </FilterField>
      <FilterField label="Issue kind">
        <select
          className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm"
          value={value.issue_kind}
          onChange={handleSelectChange("issue_kind")}
          disabled={disabled}
        >
          <option value="">All</option>
          {options.issueKinds.map((kind) => (
            <option key={kind} value={kind}>
              {kind}
            </option>
          ))}
        </select>
      </FilterField>
      <FilterField label="Model">
        <select
          className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm"
          value={value.model}
          onChange={handleSelectChange("model")}
          disabled={disabled}
        >
          <option value="">All</option>
          {options.models.map((model) => (
            <option key={model} value={model}>
              {model}
            </option>
          ))}
        </select>
      </FilterField>
      <FilterField label="From">
        <Input
          type="date"
          value={dateInputFromIso(value.from)}
          onChange={handleDateChange("from")}
          disabled={disabled}
        />
      </FilterField>
      <FilterField label="To">
        <div className="flex items-end gap-2">
          <Input
            type="date"
            value={dateInputFromIso(value.to)}
            onChange={handleDateChange("to")}
            disabled={disabled}
          />
          <button
            type="button"
            onClick={reset}
            className="h-9 shrink-0 rounded-md border border-input px-3 text-xs font-medium text-muted-foreground hover:bg-muted"
            disabled={disabled}
          >
            Reset
          </button>
        </div>
      </FilterField>
    </div>
  );
}

function FilterField({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}) {
  return (
    <label className="flex flex-col gap-1 text-xs font-medium text-muted-foreground">
      <span>{label}</span>
      {children}
    </label>
  );
}
