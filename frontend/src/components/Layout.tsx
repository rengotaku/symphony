import { Outlet, NavLink } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { cn } from "@/lib/utils";
import { getBuildInfo } from "@/api/buildInfo";

const navLinkClass = ({ isActive }: { isActive: boolean }) =>
  cn(
    "rounded-md px-3 py-2 text-sm font-medium transition-colors",
    isActive
      ? "bg-primary-foreground/15 text-primary-foreground"
      : "text-primary-foreground/80 hover:bg-primary-foreground/10 hover:text-primary-foreground"
  );

export function Layout() {
  const { data: buildInfo } = useQuery({
    queryKey: ["buildinfo"],
    queryFn: getBuildInfo,
    staleTime: Infinity,
  });

  const shortCommit =
    buildInfo && buildInfo.commit !== "dev"
      ? buildInfo.commit.slice(0, 7)
      : (buildInfo?.commit ?? "");

  return (
    <div className="flex min-h-screen flex-col bg-background">
      <header className="bg-primary text-primary-foreground shadow">
        <div className="mx-auto flex h-14 max-w-5xl items-center px-4">
          <img
            src="/symphony-icon.png"
            alt="Symphony"
            className="mr-6 h-8 w-8 rounded-full"
          />
          <nav className="flex items-center gap-1">
            <NavLink to="/issues" className={navLinkClass}>
              Issues
            </NavLink>
            <NavLink to="/runs" className={navLinkClass}>
              Runs
            </NavLink>
            <NavLink to="/charts" className={navLinkClass}>
              Charts
            </NavLink>
            <NavLink to="/worktrees" className={navLinkClass}>
              Worktrees
            </NavLink>
            <NavLink to="/system-log" className={navLinkClass}>
              System Log
            </NavLink>
            <NavLink to="/crash-log" className={navLinkClass}>
              Crash Log
            </NavLink>
            <NavLink to="/detection-log" className={navLinkClass}>
              Detection Log
            </NavLink>
            <NavLink to="/config" className={navLinkClass}>
              Config
            </NavLink>
            <NavLink to="/projects" className={navLinkClass}>
              Projects
            </NavLink>
            <NavLink to="/docs" className={navLinkClass}>
              Docs
            </NavLink>
          </nav>
          {shortCommit && (
            <span className="ml-auto font-mono text-xs text-primary-foreground/60">
              {shortCommit}
            </span>
          )}
        </div>
      </header>
      <main className="mx-auto w-full max-w-5xl flex-1 px-4 py-8">
        <Outlet />
      </main>
    </div>
  );
}
