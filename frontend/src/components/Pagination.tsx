import { Button } from "@/components/ui/button";

interface PaginationProps {
  limit: number;
  offset: number;
  total: number;
  pageSizeOptions: number[];
  onLimitChange: (limit: number) => void;
  onOffsetChange: (offset: number) => void;
}

export function Pagination({
  limit,
  offset,
  total,
  pageSizeOptions,
  onLimitChange,
  onOffsetChange,
}: PaginationProps) {
  const start = total === 0 ? 0 : offset + 1;
  const end = Math.min(offset + limit, total);
  const canPrev = offset > 0;
  const canNext = offset + limit < total;

  const handleLimit = (event: React.ChangeEvent<HTMLSelectElement>) => {
    const next = Number(event.target.value);
    onLimitChange(Number.isFinite(next) ? next : limit);
  };

  return (
    <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
      <div className="flex items-center gap-2 text-sm text-muted-foreground">
        <span>
          {start.toLocaleString()}–{end.toLocaleString()} / {total.toLocaleString()}
        </span>
        <label className="flex items-center gap-2">
          <span className="text-xs">Page size</span>
          <select
            value={limit}
            onChange={handleLimit}
            className="h-8 rounded-md border border-input bg-transparent px-2 text-sm"
          >
            {pageSizeOptions.map((option) => (
              <option key={option} value={option}>
                {option}
              </option>
            ))}
          </select>
        </label>
      </div>
      <div className="flex items-center gap-2">
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={!canPrev}
          onClick={() => onOffsetChange(Math.max(0, offset - limit))}
        >
          Previous
        </Button>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={!canNext}
          onClick={() => onOffsetChange(offset + limit)}
        >
          Next
        </Button>
      </div>
    </div>
  );
}
