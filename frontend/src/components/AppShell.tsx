import type { ReactNode } from "react";
import { Link, NavLink, Navigate, Outlet, useLocation } from "react-router";
import { useProviderAccounts } from "../api/hooks";
import { UploadProvider } from "../upload/UploadContext";
import { UploadPanel } from "../upload/UploadPanel";
import { Logo } from "./Logo";
import { ReauthBanner } from "./ReauthBanner";
import { FullPageSpinner } from "./Spinner";

/** Layout for the app. Without linked storage it sends you to connect some. */
export function AppShell() {
  const accounts = useProviderAccounts();
  const location = useLocation();

  if (accounts.isPending) return <FullPageSpinner />;
  if (accounts.data?.length === 0 && location.pathname.startsWith("/library")) {
    return <Navigate to={`/connect${location.search}`} replace />;
  }

  return (
    <UploadProvider>
      <div className="min-h-screen">
        <header className="sticky top-0 z-30 px-3 pt-3 sm:px-5">
          <div className="glass mx-auto flex h-[68px] max-w-[1800px] items-center gap-4 rounded-[18px] pr-2 pl-5 sm:pr-2.5 sm:pl-6">
            <Link
              to="/library"
              aria-label="Photos"
              className="text-[20px] sm:text-[23px]"
            >
              <Logo />
            </Link>
            <nav className="ml-auto flex items-center rounded-xl bg-ink-950/50 p-1 text-[14px] sm:text-[15px]">
              <Tab to="/library">Media</Tab>
              <Tab to="/storage">Storage</Tab>
              <Tab to="/settings">Settings</Tab>
              <a href="/auth/logout" className="rounded-[9px] px-3 py-2 font-medium tracking-tight text-ink-300 hover:text-ink-100 sm:px-5">
                Log out
              </a>
            </nav>
          </div>
          <ReauthBanner />
        </header>
        <Outlet />
        <UploadPanel />
      </div>
    </UploadProvider>
  );
}

function Tab({ to, children }: { to: string; children: ReactNode }) {
  return (
    <NavLink
      to={to}
      className={({ isActive }) =>
        `rounded-[9px] px-3 py-2 font-medium tracking-tight transition-colors sm:px-5 ${
          isActive
            ? "bg-ink-100 text-ink-950"
            : "text-ink-300 hover:text-ink-100"
        }`
      }
    >
      {children}
    </NavLink>
  );
}
