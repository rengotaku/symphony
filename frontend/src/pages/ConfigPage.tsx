import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  getConfig,
  getConfigSchema,
  getConfigStatus,
  postConfig,
  postProjectFromURL,
} from "@/api/config";
import type {
  ConfigSchemaResponse,
  ConfigStatus,
  ConfigValues,
  ProjectEntry,
  SchemaField,
} from "@/schemas/config";

// ── Types ────────────────────────────────────────────────────────────────────

type FieldType =
  | "string"
  | "duration"
  | "int"
  | "int64"
  | "bool"
  | "[]string"
  | "[]int"
  | "map[string]string";

type MapEntry = { k: string; v: string };
type FormValue = string | boolean | string[] | MapEntry[];
type FormData = Record<string, FormValue>;
type FieldErrors = Record<string, string>;

type SubmitPhase = "idle" | "submitting" | "restarting" | "timeout";

interface GroupDef {
  id: string;
  label: string;
  keys: string[];
}

// ── Helpers ──────────────────────────────────────────────────────────────────

const GROUP_ORDER = [
  "general",
  "log",
  "poller",
  "workspace",
  "metrics",
  "symphony",
  "github_app",
  "sandbox",
  "bot",
  "runner",
];

function sectionOf(key: string): string {
  const dot = key.indexOf(".");
  return dot < 0 ? "general" : key.slice(0, dot);
}

function groupLabel(id: string): string {
  if (id === "general") return "General";
  return id.replace(/_/g, " ").replace(/\b\w/g, (c) => c.toUpperCase());
}

function groupFields(schema: ConfigSchemaResponse): GroupDef[] {
  const map = new Map<string, string[]>();
  for (const key of Object.keys(schema)) {
    const sec = sectionOf(key);
    if (!map.has(sec)) map.set(sec, []);
    map.get(sec)!.push(key);
  }
  for (const keys of map.values()) keys.sort();

  const result: GroupDef[] = [];
  for (const id of GROUP_ORDER) {
    if (map.has(id)) {
      result.push({ id, label: groupLabel(id), keys: map.get(id)! });
      map.delete(id);
    }
  }
  for (const [id, keys] of map) {
    result.push({ id, label: groupLabel(id), keys });
  }
  return result;
}

function nanosecondsToGoString(ns: number): string {
  if (ns <= 0) return "";
  const h = Math.floor(ns / 3_600_000_000_000);
  const m = Math.floor((ns % 3_600_000_000_000) / 60_000_000_000);
  const s = (ns % 60_000_000_000) / 1_000_000_000;
  let result = "";
  if (h > 0) result += `${h}h`;
  if (m > 0) result += `${m}m`;
  if (s > 0) result += `${s}s`;
  return result || "0s";
}

const GO_DURATION_RE = /^(\d+(\.\d+)?(h|ms|us|µs|ns|m|s))+$/;

function isValidGoDuration(s: string): boolean {
  return GO_DURATION_RE.test(s);
}

const DEFAULT_CHIP_MAX_LEN = 60;

function formatDefaultValue(
  type: string,
  value: unknown
): { text: string; full: string } | null {
  if (value === undefined || value === null) return null;

  let full: string;
  switch (type) {
    case "bool":
      if (typeof value !== "boolean") return null;
      full = String(value);
      break;
    case "int":
    case "int64":
      if (typeof value !== "number") return null;
      full = String(value);
      break;
    case "duration":
      if (typeof value !== "number" || value <= 0) return null;
      full = nanosecondsToGoString(value);
      break;
    case "string":
      if (typeof value !== "string" || value === "") return null;
      full = value;
      break;
    case "[]string":
      if (!Array.isArray(value) || value.length === 0) return null;
      full = `[${(value as string[]).join(", ")}]`;
      break;
    case "map[string]string": {
      if (!value || typeof value !== "object" || Array.isArray(value)) return null;
      const pairs = Object.entries(value as Record<string, string>);
      if (pairs.length === 0) return null;
      full = `{${pairs.map(([k, v]) => `${k}: ${v}`).join(", ")}}`;
      break;
    }
    default:
      return null;
  }

  const text =
    full.length > DEFAULT_CHIP_MAX_LEN ? full.slice(0, DEFAULT_CHIP_MAX_LEN) + "…" : full;
  return { text, full };
}

function DefaultChip({ type, value }: { type: string; value: unknown }) {
  const fmt = formatDefaultValue(type, value);
  if (!fmt) return null;
  return (
    <span
      className="ml-1 inline-flex items-center rounded border bg-muted px-1 py-0.5 text-[10px] text-muted-foreground"
      title={fmt.full !== fmt.text ? fmt.full : undefined}
    >
      {"default: "}
      {fmt.text}
    </span>
  );
}

function initFormData(schema: ConfigSchemaResponse, values: ConfigValues): FormData {
  const data: FormData = {};
  for (const [key, meta] of Object.entries(schema)) {
    const raw = values[key];
    const ft = meta.type as FieldType;
    switch (ft) {
      case "string":
        data[key] =
          typeof raw === "string"
            ? raw
            : typeof meta.default === "string"
              ? meta.default
              : "";
        break;
      case "duration":
        if (typeof raw === "number" && raw > 0) {
          data[key] = nanosecondsToGoString(raw);
        } else if (typeof raw === "string" && raw !== "") {
          data[key] = raw;
        } else if (typeof meta.default === "number" && (meta.default as number) > 0) {
          data[key] = nanosecondsToGoString(meta.default as number);
        } else {
          data[key] = "";
        }
        break;
      case "int":
      case "int64":
        if (typeof raw === "number") {
          data[key] = String(raw);
        } else if (typeof meta.default === "number") {
          data[key] = String(meta.default);
        } else {
          data[key] = "";
        }
        break;
      case "bool":
        if (typeof raw === "boolean") {
          data[key] = raw;
        } else if (typeof meta.default === "boolean") {
          data[key] = meta.default;
        } else {
          data[key] = false;
        }
        break;
      case "[]string": {
        const arr = Array.isArray(raw) ? raw : [];
        data[key] = arr.filter((v): v is string => typeof v === "string");
        break;
      }
      case "[]int": {
        const arr = Array.isArray(raw) ? raw : [];
        data[key] = arr.map((v) => String(v));
        break;
      }
      case "map[string]string": {
        const src =
          raw && typeof raw === "object" && !Array.isArray(raw)
            ? (raw as Record<string, unknown>)
            : meta.default &&
                typeof meta.default === "object" &&
                !Array.isArray(meta.default)
              ? (meta.default as Record<string, unknown>)
              : {};
        data[key] = Object.entries(src).map(([k, v]) => ({ k, v: String(v) }));
        break;
      }
      default:
        data[key] = "";
    }
  }
  return data;
}

function validateFormData(schema: ConfigSchemaResponse, formData: FormData): FieldErrors {
  const errors: FieldErrors = {};
  for (const [key, meta] of Object.entries(schema)) {
    const val = formData[key];
    if (meta.required && typeof val === "string" && val.trim() === "") {
      errors[key] = "This field is required";
      continue;
    }
    if (meta.type === "duration" && typeof val === "string" && val !== "") {
      if (!isValidGoDuration(val)) {
        errors[key] = 'Invalid duration. Use Go format like "30s", "5m", "1h"';
      }
    }
    if (
      (meta.type === "int" || meta.type === "int64") &&
      typeof val === "string" &&
      val !== ""
    ) {
      if (isNaN(parseInt(val, 10))) {
        errors[key] = "Must be a valid integer";
      }
    }
  }
  return errors;
}

function buildPayload(
  schema: ConfigSchemaResponse,
  formData: FormData
): Record<string, unknown> {
  const payload: Record<string, unknown> = {};
  for (const [key, meta] of Object.entries(schema)) {
    const val = formData[key];
    const ft = meta.type as FieldType;
    switch (ft) {
      case "string":
        payload[key] = typeof val === "string" ? val : "";
        break;
      case "duration":
        if (typeof val === "string" && val !== "") {
          payload[key] = val;
        }
        break;
      case "int":
      case "int64": {
        const n = typeof val === "string" ? parseInt(val, 10) : NaN;
        if (!isNaN(n)) payload[key] = n;
        break;
      }
      case "bool":
        payload[key] = val === true;
        break;
      case "[]string":
        payload[key] = Array.isArray(val) ? val : [];
        break;
      case "[]int":
        payload[key] = Array.isArray(val)
          ? (val as string[]).map((s) => parseInt(s, 10)).filter((n) => !isNaN(n))
          : [];
        break;
      case "map[string]string": {
        const m: Record<string, string> = {};
        if (Array.isArray(val)) {
          for (const entry of val as MapEntry[]) {
            if (entry.k) m[entry.k] = entry.v;
          }
        }
        payload[key] = m;
        break;
      }
    }
  }
  return payload;
}

function isRecentRollback(ts: string): boolean {
  if (!ts) return false;
  const t = Date.parse(ts);
  return !isNaN(t) && Date.now() - t < 5 * 60 * 1000;
}

function emptyProjectEntry(): ProjectEntry {
  return {
    project_url: "",
    board_issue_url: "",
    repos: [],
    project_id: "",
    status_field_id: "",
  };
}

function initProjects(values: ConfigValues): ProjectEntry[] {
  const raw = values["projects"];
  if (!Array.isArray(raw) || raw.length === 0) return [];
  return raw.map((item: unknown) => {
    const p = item as Record<string, unknown>;
    return {
      project_url: typeof p.project_url === "string" ? p.project_url : "",
      board_issue_url: typeof p.board_issue_url === "string" ? p.board_issue_url : "",
      repos: Array.isArray(p.repos) ? (p.repos as string[]) : [],
      project_id: typeof p.project_id === "string" ? p.project_id : "",
      status_field_id: typeof p.status_field_id === "string" ? p.status_field_id : "",
    };
  });
}

function validateProjectsData(projects: ProjectEntry[]): Record<number, string> {
  const errors: Record<number, string> = {};
  for (let i = 0; i < projects.length; i++) {
    if (!projects[i].project_url.trim()) {
      errors[i] = "project_url は必須です";
    }
  }
  return errors;
}

function buildProjectsPayload(projects: ProjectEntry[]): Record<string, unknown>[] {
  return projects.map((p) => {
    const entry: Record<string, unknown> = { project_url: p.project_url };
    if (p.board_issue_url) entry.board_issue_url = p.board_issue_url;
    if (p.repos.length > 0) entry.repos = p.repos;
    if (p.project_id) entry.project_id = p.project_id;
    if (p.status_field_id) entry.status_field_id = p.status_field_id;
    return entry;
  });
}

// ── Sub-components ───────────────────────────────────────────────────────────

function StringListInput({
  fieldKey,
  items,
  onChange,
}: {
  fieldKey: string;
  items: string[];
  onChange: (next: string[]) => void;
}) {
  return (
    <div className="space-y-1">
      {items.map((item, idx) => (
        <div key={idx} className="flex items-center gap-2">
          <Input
            id={`${fieldKey}[${idx}]`}
            aria-label={`${fieldKey}[${idx}]`}
            type="text"
            value={item}
            onChange={(e) => {
              const next = [...items];
              next[idx] = e.target.value;
              onChange(next);
            }}
            className="max-w-sm"
          />
          <Button
            type="button"
            size="sm"
            variant="outline"
            aria-label={`remove ${fieldKey}[${idx}]`}
            onClick={() => onChange(items.filter((_, i) => i !== idx))}
          >
            ×
          </Button>
        </div>
      ))}
      <Button
        type="button"
        size="sm"
        variant="outline"
        aria-label={`add ${fieldKey}`}
        onClick={() => onChange([...items, ""])}
      >
        + Add
      </Button>
    </div>
  );
}

function IntListInput({
  fieldKey,
  items,
  onChange,
}: {
  fieldKey: string;
  items: string[];
  onChange: (next: string[]) => void;
}) {
  return (
    <div className="space-y-1">
      {items.map((item, idx) => (
        <div key={idx} className="flex items-center gap-2">
          <Input
            id={`${fieldKey}[${idx}]`}
            aria-label={`${fieldKey}[${idx}]`}
            type="number"
            step="1"
            value={item}
            onChange={(e) => {
              const next = [...items];
              next[idx] = e.target.value;
              onChange(next);
            }}
            className="max-w-xs"
          />
          <Button
            type="button"
            size="sm"
            variant="outline"
            aria-label={`remove ${fieldKey}[${idx}]`}
            onClick={() => onChange(items.filter((_, i) => i !== idx))}
          >
            ×
          </Button>
        </div>
      ))}
      <Button
        type="button"
        size="sm"
        variant="outline"
        aria-label={`add ${fieldKey}`}
        onClick={() => onChange([...items, ""])}
      >
        + Add
      </Button>
    </div>
  );
}

function StringMapInput({
  fieldKey,
  entries,
  onChange,
}: {
  fieldKey: string;
  entries: MapEntry[];
  onChange: (next: MapEntry[]) => void;
}) {
  return (
    <div className="space-y-1">
      {entries.map((entry, idx) => (
        <div key={idx} className="flex items-center gap-2">
          <Input
            type="text"
            aria-label={`${fieldKey}[${idx}].key`}
            placeholder="key"
            value={entry.k}
            onChange={(e) => {
              const next = entries.map((en, i) =>
                i === idx ? { ...en, k: e.target.value } : en
              );
              onChange(next);
            }}
            className="max-w-[160px]"
          />
          <span className="text-muted-foreground">:</span>
          <Input
            type="text"
            aria-label={`${fieldKey}[${idx}].value`}
            placeholder="value"
            value={entry.v}
            onChange={(e) => {
              const next = entries.map((en, i) =>
                i === idx ? { ...en, v: e.target.value } : en
              );
              onChange(next);
            }}
            className="max-w-sm"
          />
          <Button
            type="button"
            size="sm"
            variant="outline"
            aria-label={`remove ${fieldKey}[${idx}]`}
            onClick={() => onChange(entries.filter((_, i) => i !== idx))}
          >
            ×
          </Button>
        </div>
      ))}
      <Button
        type="button"
        size="sm"
        variant="outline"
        aria-label={`add ${fieldKey}`}
        onClick={() => onChange([...entries, { k: "", v: "" }])}
      >
        + Add
      </Button>
    </div>
  );
}

function FieldInput({
  fieldKey,
  meta,
  value,
  error,
  onChange,
  options,
}: {
  fieldKey: string;
  meta: SchemaField;
  value: FormValue;
  error?: string;
  onChange: (v: FormValue) => void;
  options?: string[];
}) {
  const ft = meta.type as FieldType;
  const inputId = fieldKey;
  const isComplex = ft === "[]string" || ft === "[]int" || ft === "map[string]string";

  const labelEl = isComplex ? (
    <span className="block text-sm font-medium leading-none">
      {fieldKey}
      {meta.required && <span className="ml-1 text-red-500">*</span>}
    </span>
  ) : (
    <label htmlFor={inputId} className="block text-sm font-medium leading-none">
      {fieldKey}
      {meta.required && <span className="ml-1 text-red-500">*</span>}
    </label>
  );

  let control: React.ReactNode;

  if (ft === "bool") {
    control = (
      <input
        id={inputId}
        type="checkbox"
        checked={value === true}
        onChange={(e) => onChange(e.target.checked)}
        className="h-4 w-4 rounded border"
      />
    );
  } else if (ft === "[]string") {
    control = (
      <div aria-label={fieldKey}>
        <StringListInput
          fieldKey={fieldKey}
          items={Array.isArray(value) ? (value as string[]) : []}
          onChange={onChange}
        />
      </div>
    );
  } else if (ft === "[]int") {
    control = (
      <div aria-label={fieldKey}>
        <IntListInput
          fieldKey={fieldKey}
          items={Array.isArray(value) ? (value as string[]) : []}
          onChange={onChange}
        />
      </div>
    );
  } else if (ft === "map[string]string") {
    control = (
      <div aria-label={fieldKey}>
        <StringMapInput
          fieldKey={fieldKey}
          entries={Array.isArray(value) ? (value as MapEntry[]) : []}
          onChange={onChange}
        />
      </div>
    );
  } else if (ft === "int" || ft === "int64") {
    control = (
      <Input
        id={inputId}
        type="number"
        step="1"
        value={typeof value === "string" ? value : ""}
        onChange={(e) => onChange(e.target.value)}
        className="max-w-xs"
        aria-label={fieldKey}
      />
    );
  } else if (options && options.length > 0 && ft === "string") {
    const datalistId = `${inputId}-list`;
    control = (
      <>
        <datalist id={datalistId}>
          {options.map((o) => (
            <option key={o} value={o} />
          ))}
        </datalist>
        <Input
          id={inputId}
          type="text"
          list={datalistId}
          value={typeof value === "string" ? value : ""}
          placeholder={options[0]}
          onChange={(e) => onChange(e.target.value)}
          className="max-w-sm"
          aria-label={fieldKey}
        />
      </>
    );
  } else {
    const placeholder =
      ft === "duration"
        ? 'e.g. "30s", "5m", "1h"'
        : typeof meta.default === "string"
          ? String(meta.default)
          : undefined;
    control = (
      <Input
        id={inputId}
        type="text"
        value={typeof value === "string" ? value : ""}
        placeholder={placeholder}
        onChange={(e) => onChange(e.target.value)}
        className="max-w-sm"
        aria-label={fieldKey}
      />
    );
  }

  return (
    <div className="space-y-1">
      <div className="flex items-center gap-2">
        {labelEl}
        <DefaultChip type={meta.type} value={meta.default} />
      </div>
      {meta.description && (
        <p className="text-xs text-muted-foreground">{meta.description}</p>
      )}
      {control}
      {error && <p className="text-xs text-red-500">{error}</p>}
    </div>
  );
}

function ProjectCard({
  index,
  entry,
  error,
  onChange,
  onDelete,
}: {
  index: number;
  entry: ProjectEntry;
  error?: string;
  onChange: (updated: ProjectEntry) => void;
  onDelete: () => void;
}) {
  return (
    <div className="rounded-md border p-4 space-y-3" aria-label={`project-card-${index}`}>
      <div className="flex items-center justify-between">
        <span className="text-sm font-medium">Project {index + 1}</span>
        <Button
          type="button"
          size="sm"
          variant="outline"
          aria-label={`delete project ${index}`}
          onClick={onDelete}
        >
          削除
        </Button>
      </div>

      <div className="space-y-1">
        <label
          htmlFor={`project-url-${index}`}
          className="block text-sm font-medium leading-none"
        >
          project_url
          <span className="ml-1 text-red-500">*</span>
        </label>
        <p className="text-xs text-muted-foreground">GitHub Projects v2 の URL</p>
        <Input
          id={`project-url-${index}`}
          aria-label={`projects[${index}].project_url`}
          type="text"
          value={entry.project_url}
          onChange={(e) => onChange({ ...entry, project_url: e.target.value })}
          placeholder="https://github.com/orgs/owner/projects/1"
          className="max-w-lg"
        />
        {error && <p className="text-xs text-red-500">{error}</p>}
      </div>

      <div className="space-y-1">
        <label
          htmlFor={`board-issue-url-${index}`}
          className="block text-sm font-medium leading-none"
        >
          board_issue_url
        </label>
        <p className="text-xs text-muted-foreground">
          Command Board として使う Issue の URL (任意)
        </p>
        <Input
          id={`board-issue-url-${index}`}
          aria-label={`projects[${index}].board_issue_url`}
          type="text"
          value={entry.board_issue_url}
          onChange={(e) => onChange({ ...entry, board_issue_url: e.target.value })}
          placeholder="https://github.com/owner/repo/issues/1"
          className="max-w-lg"
        />
      </div>

      <div className="space-y-1">
        <span className="block text-sm font-medium leading-none">repos</span>
        <p className="text-xs text-muted-foreground">
          この Project が対象とする repo (owner/repo 形式、任意)
        </p>
        <div aria-label={`projects[${index}].repos`}>
          <StringListInput
            fieldKey={`projects[${index}].repos`}
            items={entry.repos}
            onChange={(next) => onChange({ ...entry, repos: next })}
          />
        </div>
      </div>
    </div>
  );
}

function ProjectsSection({
  projects,
  errors,
  onChange,
}: {
  projects: ProjectEntry[];
  errors: Record<number, string>;
  onChange: (next: ProjectEntry[]) => void;
}) {
  const [showAddModal, setShowAddModal] = useState(false);

  function handleAddFromURL(discovered: {
    project_url: string;
    project_id: string;
    status_field_id: string;
  }) {
    const newEntry: ProjectEntry = {
      project_url: discovered.project_url,
      board_issue_url: "",
      repos: [],
      project_id: discovered.project_id,
      status_field_id: discovered.status_field_id,
    };
    onChange([...projects, newEntry]);
    setShowAddModal(false);
  }

  return (
    <section className="space-y-4" aria-label="projects-section">
      <h2 className="border-b pb-1 text-lg font-medium">Projects</h2>
      <p className="text-xs text-muted-foreground">
        GitHub Projects v2 の設定。複数プロジェクトを追加できます。
      </p>
      <div className="space-y-4">
        {projects.map((p, i) => (
          <ProjectCard
            key={i}
            index={i}
            entry={p}
            error={errors[i]}
            onChange={(updated) =>
              onChange(projects.map((ep, ei) => (ei === i ? updated : ep)))
            }
            onDelete={() => onChange(projects.filter((_, ei) => ei !== i))}
          />
        ))}
      </div>
      <div className="flex items-center gap-2">
        <Button
          type="button"
          size="sm"
          variant="outline"
          aria-label="add project"
          onClick={() => onChange([...projects, emptyProjectEntry()])}
        >
          + Project を追加
        </Button>
        <Button
          type="button"
          size="sm"
          variant="outline"
          aria-label="add project from url"
          onClick={() => setShowAddModal(true)}
        >
          + URL から追加
        </Button>
      </div>
      {showAddModal && (
        <AddProjectModal
          onClose={() => setShowAddModal(false)}
          onSuccess={handleAddFromURL}
        />
      )}
    </section>
  );
}

function RestartingModal() {
  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="restarting-title"
    >
      <div className="w-full max-w-sm space-y-4 rounded-md border bg-background p-6 shadow-lg text-center">
        <h3 id="restarting-title" className="text-lg font-semibold">
          再起動中...
        </h3>
        <p className="text-sm text-muted-foreground">
          サーバーを再起動しています。自動的にリロードされます。
        </p>
      </div>
    </div>
  );
}

// AddProjectModal opens a small dialog to discover a project from its URL and
// append it to config.toml via POST /api/config/projects.
function AddProjectModal({
  onClose,
  onSuccess,
}: {
  onClose: () => void;
  onSuccess: (project: {
    project_url: string;
    project_id: string;
    status_field_id: string;
  }) => void;
}) {
  const [url, setUrl] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [isSubmitting, setIsSubmitting] = useState(false);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    const trimmed = url.trim();
    if (!trimmed) return;
    setIsSubmitting(true);
    setError(null);
    try {
      const result = await postProjectFromURL(trimmed);
      onSuccess(result.project);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Unknown error");
    } finally {
      setIsSubmitting(false);
    }
  }

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="add-project-title"
    >
      <div className="w-full max-w-lg space-y-4 rounded-md border bg-background p-6 shadow-lg">
        <h3 id="add-project-title" className="text-lg font-semibold">
          Project を追加 (URL から)
        </h3>
        <form onSubmit={handleSubmit} className="space-y-4">
          <div className="space-y-1">
            <label
              htmlFor="add-project-url"
              className="block text-sm font-medium leading-none"
            >
              Project URL
              <span className="ml-1 text-red-500">*</span>
            </label>
            <p className="text-xs text-muted-foreground">
              例: https://github.com/orgs/owner/projects/1
            </p>
            <Input
              id="add-project-url"
              aria-label="add-project-url"
              type="text"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              placeholder="https://github.com/orgs/owner/projects/1"
              className="max-w-full"
              disabled={isSubmitting}
            />
          </div>
          {error && (
            <Alert variant="destructive">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          <div className="flex justify-end gap-2">
            <Button
              type="button"
              variant="outline"
              onClick={onClose}
              disabled={isSubmitting}
            >
              キャンセル
            </Button>
            <Button type="submit" disabled={isSubmitting || !url.trim()}>
              {isSubmitting ? "追加中..." : "追加"}
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}

// ── Inner form (rendered after data loads) ───────────────────────────────────

interface ConfigFormProps {
  schema: ConfigSchemaResponse;
  values: ConfigValues;
  statusData: ConfigStatus | undefined;
  reloadFn: () => void;
  pollIntervalMs: number;
}

const BOT_PHASE_MODEL_KEYS = new Set([
  "bot.model_qa",
  "bot.model_review",
  "bot.model_impl",
]);

function botModelAliases(formData: FormData): string[] {
  const entries = formData["bot.models"];
  if (!Array.isArray(entries)) return [];
  return (entries as MapEntry[]).map((e) => e.k).filter(Boolean);
}

function ConfigForm({
  schema,
  values,
  statusData,
  reloadFn,
  pollIntervalMs,
}: ConfigFormProps) {
  const [formData, setFormData] = useState<FormData>(() => initFormData(schema, values));
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [submitError, setSubmitError] = useState<string | null>(null);
  const [submitPhase, setSubmitPhase] = useState<SubmitPhase>("idle");
  const [projects, setProjects] = useState<ProjectEntry[]>(() => initProjects(values));
  const [projectErrors, setProjectErrors] = useState<Record<number, string>>({});
  const abortRef = useRef(false);

  const groups = groupFields(schema);
  const showRollbackBanner = statusData && isRecentRollback(statusData.last_rollback_at);

  function setField(key: string, value: FormValue) {
    setFormData((prev) => ({ ...prev, [key]: value }));
    setFieldErrors((prev) => {
      if (!prev[key]) return prev;
      const next = { ...prev };
      delete next[key];
      return next;
    });
  }

  async function pollUntilRestart() {
    let hasBeenDown = false;
    for (let i = 0; i < 60; i++) {
      if (abortRef.current) return;
      await new Promise<void>((r) => setTimeout(r, pollIntervalMs));
      if (abortRef.current) return;
      try {
        await getConfigStatus();
        if (hasBeenDown) {
          reloadFn();
          return;
        }
      } catch {
        hasBeenDown = true;
      }
    }
    if (!abortRef.current) {
      setSubmitPhase("timeout");
    }
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();

    const schemaErrors = validateFormData(schema, formData);
    const projErrors = validateProjectsData(projects);

    if (Object.keys(schemaErrors).length > 0 || Object.keys(projErrors).length > 0) {
      setFieldErrors(schemaErrors);
      setProjectErrors(projErrors);
      return;
    }

    setSubmitPhase("submitting");
    setSubmitError(null);

    try {
      const payload = buildPayload(schema, formData);
      if (projects.length > 0) {
        payload["projects"] = buildProjectsPayload(projects);
      }
      await postConfig(payload);
      setSubmitPhase("restarting");
      await pollUntilRestart();
    } catch (err) {
      setSubmitPhase("idle");
      const msg = err instanceof Error ? err.message : "Unknown error";
      setSubmitError(msg);
    }
  }

  return (
    <div className="space-y-8">
      {submitPhase === "restarting" && <RestartingModal />}

      <header>
        <h1 className="text-2xl font-semibold tracking-tight">Config</h1>
      </header>

      {showRollbackBanner && (
        <Alert variant="destructive">
          <AlertTitle>Rollback</AlertTitle>
          <AlertDescription>
            直前の反映は config エラーで rollback されました。設定を確認してください。
          </AlertDescription>
        </Alert>
      )}

      {submitPhase === "timeout" && (
        <Alert variant="destructive">
          <AlertTitle>Timeout</AlertTitle>
          <AlertDescription>
            サーバーが再起動しませんでした。手動でリロードしてください。
          </AlertDescription>
        </Alert>
      )}

      {submitError && (
        <Alert variant="destructive">
          <AlertTitle>Error</AlertTitle>
          <AlertDescription>{submitError}</AlertDescription>
        </Alert>
      )}

      <form onSubmit={handleSubmit} className="space-y-10">
        <ProjectsSection
          projects={projects}
          errors={projectErrors}
          onChange={(next) => {
            setProjects(next);
            setProjectErrors({});
          }}
        />

        {groups.map((group) => (
          <section key={group.id} className="space-y-6">
            <h2 className="border-b pb-1 text-lg font-medium">{group.label}</h2>
            <div className="grid gap-6">
              {group.keys.map((key) => (
                <FieldInput
                  key={key}
                  fieldKey={key}
                  meta={schema[key]}
                  value={formData[key] ?? ""}
                  error={fieldErrors[key]}
                  onChange={(v) => setField(key, v)}
                  options={
                    BOT_PHASE_MODEL_KEYS.has(key) ? botModelAliases(formData) : undefined
                  }
                />
              ))}
            </div>
          </section>
        ))}

        <div className="flex items-center gap-4 pt-4">
          <Button type="submit" disabled={submitPhase === "submitting"}>
            {submitPhase === "submitting" ? "送信中..." : "反映"}
          </Button>
          <p className="text-xs text-muted-foreground">
            反映するとサーバーが再起動されます。
          </p>
        </div>
      </form>
    </div>
  );
}

// ── Main component (data loader) ─────────────────────────────────────────────

interface ConfigPageProps {
  reloadFn?: () => void;
  pollIntervalMs?: number;
}

export function ConfigPage({
  reloadFn = () => window.location.reload(),
  pollIntervalMs = 1000,
}: ConfigPageProps) {
  const schemaQuery = useQuery({
    queryKey: ["config", "schema"],
    queryFn: getConfigSchema,
    staleTime: Infinity,
  });

  const configQuery = useQuery({
    queryKey: ["config", "values"],
    queryFn: getConfig,
    staleTime: 0,
  });

  const statusQuery = useQuery({
    queryKey: ["config", "status"],
    queryFn: getConfigStatus,
    staleTime: 0,
    retry: false,
  });

  if (schemaQuery.isLoading || configQuery.isLoading) {
    return (
      <p className="text-sm text-muted-foreground" role="status">
        Loading…
      </p>
    );
  }

  if (schemaQuery.isError || configQuery.isError) {
    return (
      <Alert variant="destructive">
        <AlertTitle>Failed to load config</AlertTitle>
        <AlertDescription>
          {schemaQuery.error instanceof Error
            ? schemaQuery.error.message
            : configQuery.error instanceof Error
              ? configQuery.error.message
              : "Unknown error"}
        </AlertDescription>
      </Alert>
    );
  }

  if (!schemaQuery.data || !configQuery.data) {
    return (
      <p className="text-sm text-muted-foreground" role="status">
        Loading…
      </p>
    );
  }

  return (
    <ConfigForm
      schema={schemaQuery.data}
      values={configQuery.data}
      statusData={statusQuery.data}
      reloadFn={reloadFn}
      pollIntervalMs={pollIntervalMs}
    />
  );
}
