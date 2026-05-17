interface KindBadgeProps {
  // Accepts "bot"/"qa" for bot/QA runs and "flow"/"impl" for impl runs.
  kind: string;
  className?: string;
}

export function KindBadge({ kind, className }: KindBadgeProps) {
  const isBot = kind === "bot" || kind === "qa";
  return (
    <span
      className={[
        isBot
          ? "inline-flex rounded-md border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-amber-700 dark:text-amber-300"
          : "inline-flex rounded-md border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-sky-700 dark:text-sky-300",
        className,
      ]
        .filter(Boolean)
        .join(" ")}
      title={
        isBot
          ? "@symphony Q&A (bot mention)"
          : "implementation run (Project v2 dispatch)"
      }
    >
      {isBot ? "QA" : "impl"}
    </span>
  );
}
