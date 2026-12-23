import React, { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { House, Layers, LoaderCircle, LogOut, Rows3, Settings2 } from "lucide-react";
import { Brand } from "@/components/ui/brand";
import { RouteErrorBoundary } from "@/components/ui/route-error-boundary";
import { cn } from "@/lib/utils";
import { redirectFor, routeFromHash, settingsHref } from "@/routes";
import { createStatusLoader } from "@/status-loader";
import { api, SignedOutError } from "./api.js";
import { clearSettingsCache, defaultSettingsPage } from "./settings.js";
import { settingsNeedAttention, shouldOpenSetup } from "./setup.js";
import { isNewJobShortcut } from "./shortcuts.js";
import { SignIn } from "./sign-in.jsx";
import { JobSearch } from "./job-search.jsx";
import "./styles.css";

const WorkstreamsPage = lazy(() => import("./workstreams-page.jsx"));
const AutomationsPage = lazy(() => import("./automations-view.jsx").then(m => ({ default: m.AutomationsPage })));
const DashboardPage = lazy(() => import("./dashboard-page.jsx").then(m => ({ default: m.DashboardPage })));
const JobPage = lazy(() => import("./job-page.jsx").then(m => ({ default: m.JobPage })));
const JobsPage = lazy(() => import("./jobs-page.jsx").then(m => ({ default: m.JobsPage })));
const NewJobPage = lazy(() => import("./new-job-page.jsx").then(m => ({ default: m.NewJobPage })));
const RunnersPage = lazy(() => import("./runners.jsx").then(m => ({ default: m.RunnersPage })));
const SettingsPage = lazy(() => import("./settings-page.jsx").then(m => ({ default: m.SettingsPage })));

const pollMillis = 2000;
const emptyStatus = { runners: [], queue: null };
const defaultAuthStatus = { methods: [], token_signin_enabled: true };
const navigation = [["overview", House, "Overview"], ["workstreams", Layers, "Workstreams"], ["jobs", Rows3, "Board"]];

// followRedirect moves an old address, such as #/setup, to where it lives now,
// in place, so Back does not return to it. It returns the hash to show.
function followRedirect(role = "admin") {
  const moved = redirectFor(window.location.hash, role);
  if (moved) window.history.replaceState(null, "", moved);
  return window.location.hash;
}

async function loadStatus() {
  const runners = await api("/api/v1/runners");
  return { runners: runners.runners, queue: runners.queue };
}

const bootNavWidths = ["74px", "86px", "42px"];

function AppBootSkeleton() {
  return <div className="app-shell">
    <aside className="app-sidebar" aria-hidden="true">
      <Brand />
      <div className="primary-nav">
        {bootNavWidths.map((width, index) => <div key={index} className="boot-nav-item">
          <span className="skeleton skeleton-nav-icon" />
          <span className="skeleton skeleton-label" style={{ width }} />
        </div>)}
      </div>
      <div className="sidebar-foot">
        <div className="boot-user">
          <span className="skeleton skeleton-avatar-sm" />
          <span className="skeleton skeleton-label" style={{ width: "84px" }} />
        </div>
        <div className="boot-nav-item">
          <span className="skeleton skeleton-nav-icon" />
          <span className="skeleton skeleton-label" style={{ width: "56px" }} />
        </div>
      </div>
    </aside>
    <main className="app-main">
      <div className="page page-skeleton boot-skeleton" role="status" aria-busy="true">
        <span className="sr-only">Loading Machinist</span>
        <div className="page-head" aria-hidden="true">
          <span className="skeleton skeleton-page-title" />
          <div className="page-actions">
            <span className="skeleton skeleton-button" style={{ width: "120px" }} />
            <span className="skeleton skeleton-button" />
          </div>
        </div>
        <div className="board" aria-hidden="true">
          {[2, 2, 1, 1, 2].map((count, colIndex) => <div key={colIndex} className="board-column">
            <div className="board-column-head">
              <span className="skeleton skeleton-label" style={{ width: "68px" }} />
              <span className="skeleton skeleton-dot" />
            </div>
            <div className="board-cards">
              {Array.from({ length: count }, (_, cardIndex) => <div key={cardIndex} className="skeleton-board-card">
                <div className="board-card-top">
                  <span className="skeleton skeleton-meta" style={{ width: "96px" }} />
                  <span className="skeleton skeleton-meta" style={{ width: "36px" }} />
                </div>
                <span className="skeleton skeleton-title" style={{ width: cardIndex % 2 === 0 ? "88%" : "72%" }} />
                <div className="board-card-foot">
                  <span className="skeleton skeleton-pill" style={{ width: "58px" }} />
                </div>
              </div>)}
            </div>
          </div>)}
        </div>
      </div>
    </main>
  </div>;
}

function PageRouteSkeleton() {
  return <div className="page page-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading page</span>
    <div className="page-head" aria-hidden="true">
      <span className="skeleton skeleton-page-title" />
      <div className="page-actions">
        <span className="skeleton skeleton-button" />
      </div>
    </div>
  </div>;
}

function App() {
  const [session, setSession] = useState({ checked: false, signedIn: false, me: null });
  const [authStatus, setAuthStatus] = useState(defaultAuthStatus);
  const [status, setStatus] = useState(emptyStatus);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  const [bootError, setBootError] = useState("");
  const role = session.me?.role || "admin";
  const isAdmin = role === "admin";
  const [route, setRoute] = useState(() => routeFromHash(followRedirect("admin"), "admin"));
  const [setup, setSetup] = useState(null);
  const [signingOut, setSigningOut] = useState(false);
  const signedOut = useCallback(() => {
    clearSettingsCache();
    setSetup(null);
    setSession({ checked: true, signedIn: false, me: null });
    setStatus(emptyStatus);
    setLoaded(false);
    setBootError("");
  }, []);
  const loader = useRef(null);
  if (!loader.current) loader.current = createStatusLoader({
    request: loadStatus,
    apply: result => {
      if (result.kind === "success") {
        setStatus(result.status);
        setError("");
        setLoaded(true);
      } else if (result.message === new SignedOutError().message) signedOut();
      else setError(result.message);
    },
  });

  const checkSession = useCallback(async () => {
    setBootError("");
    try {
      const found = await api("/api/v1/auth/status");
      setAuthStatus({
        methods: Array.isArray(found.methods) ? found.methods : [],
        token_signin_enabled: Boolean(found.token_signin_enabled),
      });
      if (!found.authenticated) {
        signedOut();
        return;
      }
      const me = await api("/api/v1/me");
      const nextRole = me?.role || "admin";
      setSession({ checked: true, signedIn: true, me });
      setRoute(routeFromHash(followRedirect(nextRole), nextRole));
    } catch (failure) {
      if (failure instanceof SignedOutError) signedOut();
      else { setSession({ checked: true, signedIn: false, me: null }); setBootError(failure.message); }
    }
  }, [signedOut]);
  useEffect(() => { checkSession(); }, [checkSession]);

  useEffect(() => {
    const update = () => {
      setRoute(routeFromHash(followRedirect(role), role));
      document.documentElement.scrollTop = 0;
    };
    window.addEventListener("hashchange", update);
    return () => window.removeEventListener("hashchange", update);
  }, [role]);

  useEffect(() => {
    if (!session.signedIn || role === "viewer") return undefined;
    const onKeyDown = event => {
      if (!isNewJobShortcut(event, document)) return;
      if (window.location.hash === "#/new") return;
      event.preventDefault();
      window.location.hash = "#/new";
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [session.signedIn, role]);

  useEffect(() => {
    if (!session.signedIn) return undefined;
    let stopped = false;
    let timer;
    const load = async () => {
      await loader.current.refresh();
      if (!stopped) timer = window.setTimeout(load, pollMillis);
    };
    load();
    return () => { stopped = true; loader.current.cancel(); window.clearTimeout(timer); };
  }, [session.signedIn]);

  // A new install opens on the setup checklist until every required step is done.
  // Only admins can read /api/v1/setup.
  useEffect(() => {
    if (!session.signedIn || !isAdmin) return;
    let cancelled = false;
    api("/api/v1/setup").then(found => {
      if (cancelled) return;
      setSetup(found);
      if (shouldOpenSetup(found, window.location.hash)) window.location.hash = settingsHref("overview");
    }).catch(() => {});
    return () => { cancelled = true; };
  }, [session.signedIn, isAdmin]);

  async function signOut() {
    if (signingOut) return;
    setSigningOut(true);
    try {
      await api("/api/v1/session", { method: "DELETE" }).catch(() => {});
      signedOut();
    } finally {
      setSigningOut(false);
    }
  }

  if (!session.checked) return <AppBootSkeleton />;
  if (!session.signedIn) return <SignIn authStatus={authStatus} error={bootError} onRetry={checkSession} onSignedIn={checkSession} />;
  const active = ({ job: "jobs", new: "jobs", automations: "workstreams", dashboard: "overview", runners: "settings" })[route.view] || route.view;
  const user = session.me?.user;
  const handle = user ? `@${user.github_login}` : session.me?.token_name;

  return <div className="app-shell">
    <aside className="app-sidebar">
      <Brand />
      <JobSearch onSignedOut={signedOut} />
      <nav className="primary-nav" aria-label="Primary">
        {navigation.map(([page, Icon, label]) => <a key={page} href={`#/${page}`} aria-current={active === page ? "page" : undefined} className={cn("nav-item", active === page && "nav-item-active")}><Icon aria-hidden="true" /><span>{label}</span></a>)}
      </nav>
      <div className="sidebar-foot">
        <a className={cn("nav-item", active === "settings" && "nav-item-active")} href={settingsHref(defaultSettingsPage(role))} aria-current={active === "settings" ? "page" : undefined} aria-label="Settings">
          <Settings2 aria-hidden="true" /><span>Settings</span>
          {isAdmin && settingsNeedAttention(setup) && <span className="nav-dot" aria-label="Settings need attention" />}
        </a>
        {handle && <a className="sidebar-user" href={settingsHref("account")}>
          {user?.avatar_url && <img className="sidebar-avatar" src={user.avatar_url} alt="" width="20" height="20" />}
          <span className="sidebar-user-name">{handle}</span>
          <span className="sidebar-user-role">{role}</span>
        </a>}
        <button type="button" className="nav-item" onClick={signOut} disabled={signingOut} aria-busy={signingOut || undefined} aria-label={signingOut ? "Signing out" : "Sign out"}>
          {signingOut ? <LoaderCircle className="state-working" aria-hidden="true" /> : <LogOut aria-hidden="true" />}
          <span>{signingOut ? "Signing out" : "Sign out"}</span>
        </button>
      </div>
    </aside>
    <main className="app-main">
      <RouteErrorBoundary resetKey={`${route.view}:${route.jobID || route.page || ""}`}>
        <Suspense fallback={<PageRouteSkeleton />}>
          {(route.view === "workstreams" || route.view === "overview") && <WorkstreamsPage key={route.view + "/" + (route.page || "")} home={route.view === "overview"} runners={status.runners} name={route.page} role={role} onSignedOut={signedOut} />}
          {route.view === "jobs" && <JobsPage key={route.workstream || ""} workstream={route.workstream} runners={status.runners} role={role} onSignedOut={signedOut} />}
          {route.view === "automations" && <AutomationsPage runners={status.runners} role={role} onSignedOut={signedOut} />}
          {route.view === "new" && role !== "viewer" && <NewJobPage key={route.retryID || "new"} role={role} retryID={route.retryID} onSignedOut={signedOut} />}
          {route.view === "job" && <JobPage key={route.jobID} jobID={route.jobID} role={role} onSignedOut={signedOut} />}
          {route.view === "dashboard" && <DashboardPage role={role} onSignedOut={signedOut} />}
          {route.view === "settings" && <SettingsPage page={route.page} setup={setup} me={session.me} role={role} onSignedOut={signedOut} onSetupChange={setSetup} />}
          {route.view === "runners" && <RunnersPage runners={status.runners} queue={status.queue} loaded={loaded} error={error} role={role} onChange={() => loader.current.refresh()} onSignedOut={signedOut} />}
        </Suspense>
      </RouteErrorBoundary>
    </main>
  </div>;
}

export const appRoot = createRoot(document.getElementById("root"));
appRoot.render(<App />);
