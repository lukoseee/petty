import { type ReactNode, useEffect, useRef, useState } from "react";
import { Link, NavLink, Navigate, Outlet, useLocation } from "react-router";
import { useMe, useProviderAccounts } from "../api/hooks";
import { UploadProvider } from "../upload/UploadContext";
import { UploadPanel } from "../upload/UploadPanel";
import { Logo } from "./Logo";
import { ReauthBanner } from "./ReauthBanner";
import { SiteFooter } from "./SiteFooter";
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
      <div className="flex min-h-screen flex-col">
        <header className="sticky top-0 z-30 px-3 pt-3 sm:px-5">
          <div className="glass mx-auto flex h-[68px] max-w-[1800px] items-center gap-4 rounded-[18px] pr-2 pl-5 sm:pr-2.5 sm:pl-6">
            <Link
              to="/library"
              aria-label="Photos"
              className="text-[20px] sm:text-[23px]"
            >
              <Logo />
            </Link>
            <nav className="ml-auto flex items-center gap-2">
              <div className="flex items-center rounded-xl bg-ink-950/50 p-1 text-[14px] sm:text-[15px]">
                <Tab to="/library">Media</Tab>
                <Tab to="/storage">Storage</Tab>
                <Tab to="/settings">Settings</Tab>
              </div>
              <ProfileMenu />
            </nav>
          </div>
          <ReauthBanner />
        </header>
        <div className="flex-1">
          <Outlet />
        </div>
        <SiteFooter />
        <UploadPanel />
      </div>
    </UploadProvider>
  );
}

function ProfileMenu() {
  const me = useMe();
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const name = me.data?.name ?? "";
  const email = me.data?.email ?? "";
  const letter = (name.trim() || email.trim() || "?").charAt(0).toUpperCase();

  useEffect(() => {
    if (!open) return;
    const onPointer = (event: PointerEvent) => {
      if (!root.current?.contains(event.target as Node)) setOpen(false);
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") setOpen(false);
    };
    document.addEventListener("pointerdown", onPointer);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("pointerdown", onPointer);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  return (
    <div className="relative" ref={root}>
      <button
        type="button"
        aria-label="Profile"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        className="flex h-9 w-9 items-center justify-center rounded-full bg-ink-100 text-[15px] font-semibold text-ink-950"
      >
        {letter}
      </button>
      {open && (
        <div className="surface absolute right-0 top-[calc(100%+10px)] z-40 w-64 rounded-2xl p-4 text-left">
          {name ? <p className="font-medium tracking-tight text-ink-100">{name}</p> : null}
          {email ? <p className={`break-all text-[13px] text-ink-300 ${name ? "mt-0.5" : ""}`}>{email}</p> : null}
          <a href="/auth/logout" className="btn btn-ghost mt-4 w-full">
            Log out
          </a>
        </div>
      )}
    </div>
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
