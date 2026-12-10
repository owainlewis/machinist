import React, { useEffect, useRef, useState } from "react";
import { Check, Copy, LoaderCircle, RefreshCw, Shield, Trash2, UserPlus, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { Select } from "@/components/ui/select";
import { copyText } from "@/lib/clipboard";
import { api, SignedOutError } from "./api.js";
import { relativeTime } from "./display.jsx";
import { dayLabel } from "./settings.js";
import { useResource } from "./settings-pages.jsx";
import { SettingsHead } from "./setup-page.jsx";

function roleBadgeClass(role) {
  if (role === "admin") return "pill pill-info";
  if (role === "member") return "pill pill-success";
  return "pill";
}

function displayRole(role) {
  if (role === "admin") return "Admin";
  if (role === "member") return "Member";
  if (role === "viewer") return "Viewer";
  return role || "";
}

function SessionsSkeleton() {
  return <div className="settings-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading sessions</span>
    <ul className="list" aria-hidden="true">
      {[["168px", "236px", true], ["144px", "212px", false]].map(([titleWidth, metaWidth, hasBadge], index) => <li key={index} className="skeleton-session-row">
        <div className="skeleton-stack skeleton-grow">
          <div className="session-title">
            <span className="skeleton skeleton-title" style={{ width: titleWidth }} />
            {hasBadge && <span className="skeleton skeleton-pill" style={{ width: "60px" }} />}
          </div>
          <span className="skeleton skeleton-meta" style={{ width: metaWidth }} />
        </div>
        <span className="skeleton skeleton-button-sm" />
      </li>)}
    </ul>
  </div>;
}

function TeamMembersSkeleton() {
  return <div className="settings-skeleton team-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading members</span>
    <div className="skeleton-team-list" aria-hidden="true">
      {[["118px", "164px"], ["96px", "148px"], ["132px", "156px"]].map(([nameWidth, metaWidth], index) => <div key={index} className="skeleton-team-row">
        <div className="team-member-cell">
          <span className="skeleton skeleton-avatar" />
          <div className="skeleton-stack">
            <span className="skeleton skeleton-title" style={{ width: nameWidth }} />
            <span className="skeleton skeleton-meta" style={{ width: metaWidth }} />
          </div>
        </div>
        <span className="skeleton skeleton-button-sm skeleton-hide-mobile" style={{ width: "108px" }} />
        <span className="skeleton skeleton-pill skeleton-hide-mobile" style={{ width: "62px" }} />
        <span className="skeleton skeleton-meta skeleton-hide-mobile" style={{ width: "74px" }} />
        <span className="skeleton skeleton-button-sm" style={{ width: "72px" }} />
      </div>)}
    </div>
  </div>;
}

function TeamInvitesSkeleton() {
  return <div className="settings-skeleton team-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading invites</span>
    <div className="skeleton-team-list" aria-hidden="true">
      {["148px", "176px"].map((targetWidth, index) => <div key={index} className="skeleton-invite-row">
        <span className="skeleton skeleton-title" style={{ width: targetWidth }} />
        <span className="skeleton skeleton-pill skeleton-hide-mobile" style={{ width: "66px" }} />
        <span className="skeleton skeleton-meta skeleton-hide-mobile" style={{ width: "78px" }} />
        <div className="team-actions">
          <span className="skeleton skeleton-button-sm" style={{ width: "104px" }} />
          <span className="skeleton skeleton-button-sm" style={{ width: "68px" }} />
        </div>
      </div>)}
    </div>
  </div>;
}

export function AccountPage({ me, onSignedOut }) {
  const { data, error: loadError, refreshing, retrying, retry, reload } = useResource(["/api/v1/me/sessions"], onSignedOut, { formatError: msg => msg });
  const sessions = data ? (data[0]?.sessions || []) : null;
  const loading = !sessions && !loadError;
  const [actionError, setActionError] = useState("");
  const [busyID, setBusyID] = useState("");

  async function revoke(id, isCurrent) {
    setBusyID(id);
    setActionError("");
    try {
      await api(`/api/v1/me/sessions/${encodeURIComponent(id)}`, { method: "DELETE" });
      if (isCurrent) {
        onSignedOut?.();
        return;
      }
      await reload();
    } catch (failure) {
      if (failure instanceof SignedOutError) onSignedOut?.();
      else setActionError(failure.message);
    } finally {
      setBusyID("");
    }
  }

  const user = me?.user;
  const label = user ? (user.name || user.github_login) : (me?.token_name || "Signed-in session");

  return <>
    <SettingsHead
      title="My Account"
      sub="Your profile, role, and active browser sessions."
      refreshing={Boolean(sessions && refreshing)}
    />

    <section className="panel" aria-labelledby="account-profile-heading">
      <h2 id="account-profile-heading" className="label">Profile</h2>
      <div className="account-profile">
        {user?.avatar_url && <img className="account-avatar" src={user.avatar_url} alt="" width="40" height="40" />}
        <div className="account-meta">
          <div className="account-name-row">
            <strong>{label}</strong>
            <span className={roleBadgeClass(me?.role)}>{displayRole(me?.role)}</span>
          </div>
          {user && <p className="ticket-meta">@{user.github_login}{user.email ? ` · ${user.email}` : ""}</p>}
          {!user && <p className="ticket-meta">Signed in with workspace operator token <code>{me?.token_name}</code></p>}
        </div>
      </div>
    </section>

    <section className="panel" aria-labelledby="account-sessions-heading">
      <h2 id="account-sessions-heading" className="label">Active sessions</h2>
      {loadError && <ErrorBanner message={loadError} onRetry={retry} retrying={retrying} />}
      {actionError && <ErrorBanner message={actionError} />}
      {loading && <SessionsSkeleton />}
      {sessions && sessions.length === 0 && <p className="page-note">No active browser sessions.</p>}
      {sessions && sessions.length > 0 && <ul className="list session-list">
        {sessions.map(sess => {
          const revoking = busyID === sess.id;
          return <li key={sess.id} className="session-item">
            <div className="session-info">
              <div className="session-title">
                <strong>{sess.user_agent || "Browser session"}</strong>
                {sess.current && <span className="pill pill-success">Current</span>}
              </div>
              <p className="ticket-meta">
                {sess.ip_address ? `${sess.ip_address} · ` : ""}
                Last active <time dateTime={sess.last_seen_at}>{relativeTime(sess.last_seen_at)}</time>
                {" · "}Created {dayLabel(sess.created_at)}
              </p>
            </div>
            <Button variant="outline" size="sm" aria-label={`Revoke session ${sess.user_agent || "Browser session"}`} onClick={() => revoke(sess.id, sess.current)} disabled={Boolean(busyID)} aria-busy={revoking || undefined}>
              {revoking
                ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />
                : <Trash2 className="size-3.5" aria-hidden="true" />}
              {revoking ? "Revoking" : "Revoke"}
            </Button>
          </li>;
        })}
      </ul>}
    </section>
  </>;
}

export function TeamPage({ onSignedOut }) {
  const { data, error: loadError, refreshing, retrying, retry, reload } = useResource(
    ["/api/v1/team/members", "/api/v1/team/invites"],
    onSignedOut,
    { formatError: msg => msg },
  );
  const members = data ? (data[0]?.members || []) : null;
  const invites = data ? (data[1]?.invites || []) : null;
  const loading = !data && !loadError;
  const [actionError, setActionError] = useState("");
  const [busyAction, setBusyAction] = useState(null);
  const [targetType, setTargetType] = useState("github");
  const [targetValue, setTargetValue] = useState("");
  const [inviteRole, setInviteRole] = useState("member");
  const [creating, setCreating] = useState(false);
  const [inviteBanner, setInviteBanner] = useState(null);
  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState("");
  const copyTimer = useRef(null);

  useEffect(() => () => { window.clearTimeout(copyTimer.current); }, []);

  const activeAdminCount = (members || []).filter(m => m.role === "admin" && !m.disabled_at).length;
  const anyRowBusy = Boolean(busyAction);

  async function updateMember(id, patch, kind) {
    if (busyAction) return;
    setBusyAction({ id, kind });
    setActionError("");
    try {
      await api(`/api/v1/team/members/${encodeURIComponent(id)}`, { method: "PATCH", body: patch });
      await reload();
    } catch (failure) {
      if (failure instanceof SignedOutError) onSignedOut?.();
      else setActionError(failure.message);
    } finally {
      setBusyAction(null);
    }
  }

  async function createInvite(event) {
    event.preventDefault();
    const val = targetValue.trim();
    if (!val || creating) return;
    setCreating(true);
    setActionError("");
    window.clearTimeout(copyTimer.current);
    setCopied(false);
    setCopyError("");
    try {
      const body = targetType === "github"
        ? { role: inviteRole, github_login: val }
        : { role: inviteRole, email: val };
      const created = await api("/api/v1/team/invites", { method: "POST", body });
      setInviteBanner({ url: created.invite_url, invite: created.invite });
      setTargetValue("");
      await reload();
    } catch (failure) {
      if (failure instanceof SignedOutError) onSignedOut?.();
      else setActionError(failure.message);
    } finally {
      setCreating(false);
    }
  }

  async function regenerateInvite(id) {
    if (busyAction) return;
    setBusyAction({ id, kind: "regenerate" });
    setActionError("");
    window.clearTimeout(copyTimer.current);
    setCopied(false);
    setCopyError("");
    try {
      const regen = await api(`/api/v1/team/invites/${encodeURIComponent(id)}/regenerate`, { method: "POST" });
      setInviteBanner({ url: regen.invite_url, invite: regen.invite });
      await reload();
    } catch (failure) {
      if (failure instanceof SignedOutError) onSignedOut?.();
      else setActionError(failure.message);
    } finally {
      setBusyAction(null);
    }
  }

  async function revokeInvite(id) {
    if (busyAction) return;
    setBusyAction({ id, kind: "revoke" });
    setActionError("");
    try {
      await api(`/api/v1/team/invites/${encodeURIComponent(id)}`, { method: "DELETE" });
      await reload();
    } catch (failure) {
      if (failure instanceof SignedOutError) onSignedOut?.();
      else setActionError(failure.message);
    } finally {
      setBusyAction(null);
    }
  }

  async function copyInviteURL() {
    if (!inviteBanner?.url) return;
    setCopyError("");
    try {
      await copyText(inviteBanner.url);
      setCopied(true);
      window.clearTimeout(copyTimer.current);
      copyTimer.current = window.setTimeout(() => setCopied(false), 2000);
    } catch {
      setCopied(false);
      setCopyError("Could not copy automatically. Select the link and copy it.");
    }
  }

  function dismissInviteBanner() {
    window.clearTimeout(copyTimer.current);
    setInviteBanner(null);
    setCopied(false);
    setCopyError("");
  }

  return <>
    <SettingsHead
      title="Team"
      sub="Invite teammates, manage roles, and revoke access without redeploying."
      refreshing={Boolean(data && refreshing)}
    />

    {loadError && <ErrorBanner message={loadError} onRetry={retry} retrying={retrying} />}
    {actionError && <ErrorBanner message={actionError} />}

    <section className="panel" aria-labelledby="team-invite-heading">
      <h2 id="team-invite-heading" className="label"><UserPlus className="size-3.5" aria-hidden="true" /> Invite member</h2>
      <form className="team-invite-form" onSubmit={createInvite}>
        <div className="team-invite-fields">
          <label className="sr-only" htmlFor="invite-target-type">Target type</label>
          <Select id="invite-target-type" value={targetType} onChange={setTargetType} disabled={creating}>
            <option value="github">GitHub username</option>
            <option value="email">Email</option>
          </Select>
          <label className="sr-only" htmlFor="invite-target-value">{targetType === "github" ? "GitHub username" : "Email address"}</label>
          <input
            id="invite-target-value"
            className="field-control"
            type={targetType === "email" ? "email" : "text"}
            placeholder={targetType === "github" ? "octocat" : "alice@company.com"}
            value={targetValue}
            onChange={e => setTargetValue(e.target.value)}
            disabled={creating}
          />
          <label className="sr-only" htmlFor="invite-role">Role</label>
          <Select id="invite-role" value={inviteRole} onChange={setInviteRole} disabled={creating}>
            <option value="member">Member</option>
            <option value="viewer">Viewer</option>
            <option value="admin">Admin</option>
          </Select>
          <Button type="submit" disabled={creating || !targetValue.trim()} aria-busy={creating || undefined}>
            {creating && <LoaderCircle className="size-4 state-working" aria-hidden="true" />}
            {creating ? "Creating" : "Create invite"}
          </Button>
        </div>
      </form>
      {inviteBanner && <div className="team-invite-banner" role="status">
        <p><strong>One-time invite link</strong> — share this directly with the teammate. It will not be shown again.</p>
        <div className="team-invite-url-row">
          <code className="team-invite-url">{inviteBanner.url}</code>
          <Button type="button" variant="outline" size="sm" onClick={copyInviteURL}>
            {copied ? <Check className="size-3.5" aria-hidden="true" /> : <Copy className="size-3.5" aria-hidden="true" />}
            {copied ? "Copied" : "Copy link"}
          </Button>
          <Button type="button" variant="ghost" size="sm" onClick={dismissInviteBanner} aria-label="Dismiss invite link">
            <X className="size-3.5" aria-hidden="true" />
            Done
          </Button>
        </div>
        {copyError && <p className="form-error" role="alert">{copyError}</p>}
      </div>}
    </section>

    <section className="panel" aria-labelledby="team-members-heading">
      <h2 id="team-members-heading" className="label"><Shield className="size-3.5" aria-hidden="true" /> Members</h2>
      {loading && <TeamMembersSkeleton />}
      {members && members.length === 0 && <p className="page-note">No GitHub team members yet. Create an invite above or configure <code>auth.bootstrap_admin</code>.</p>}
      {members && members.length > 0 && <div className="table-scroll">
        <table className="data-table">
          <thead>
            <tr><th scope="col">Member</th><th scope="col">Role</th><th scope="col">Status</th><th scope="col">Last seen</th><th scope="col"><span className="sr-only">Actions</span></th></tr>
          </thead>
          <tbody>
            {members.map(member => {
              const isDisabled = Boolean(member.disabled_at);
              const isSoleAdmin = member.role === "admin" && !isDisabled && activeAdminCount <= 1;
              const rowBusy = busyAction?.id === member.id;
              const updatingRole = rowBusy && busyAction.kind === "role";
              const togglingStatus = rowBusy && (busyAction.kind === "disable" || busyAction.kind === "enable");
              return <tr key={member.id} data-member={member.github_login || member.id}>
                <td>
                  <div className="team-member-cell">
                    {member.avatar_url && <img className="team-avatar" src={member.avatar_url} alt="" width="24" height="24" />}
                    <div>
                      <strong>{member.name || member.github_login}</strong>
                      <div className="ticket-meta">@{member.github_login}{member.email ? ` · ${member.email}` : ""}</div>
                    </div>
                  </div>
                </td>
                <td>
                  <div className="team-role-cell">
                    <Select
                      aria-label={`Role for ${member.github_login || member.id}`}
                      aria-busy={updatingRole || undefined}
                      className="role-select"
                      value={member.role}
                      disabled={anyRowBusy || isSoleAdmin}
                      title={isSoleAdmin ? "At least one active admin is required" : undefined}
                      onChange={role => updateMember(member.id, { role }, "role")}
                    >
                      <option value="admin">Admin</option>
                      <option value="member">Member</option>
                      <option value="viewer">Viewer</option>
                    </Select>
                    {updatingRole && <LoaderCircle className="size-3.5 state-working text-muted-foreground" aria-hidden="true" />}
                  </div>
                </td>
                <td><span className={isDisabled ? "pill pill-warning" : "pill pill-success"}>{isDisabled ? "Disabled" : "Active"}</span></td>
                <td className="ticket-meta">{member.last_seen_at ? relativeTime(member.last_seen_at) : "Never"}</td>
                <td className="team-actions-cell">
                  <div className="team-actions">
                    {isDisabled
                      ? <Button variant="outline" size="sm" aria-label={`Re-enable ${member.github_login || member.id}`} disabled={anyRowBusy} aria-busy={togglingStatus || undefined} onClick={() => updateMember(member.id, { disabled: false }, "enable")}>
                        {togglingStatus && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}
                        {togglingStatus ? "Re-enabling" : "Re-enable"}
                      </Button>
                      : <Button variant="outline" size="sm" className="text-danger" aria-label={`Disable ${member.github_login || member.id}`} disabled={anyRowBusy || isSoleAdmin} aria-busy={togglingStatus || undefined} title={isSoleAdmin ? "At least one active admin is required" : undefined} onClick={() => updateMember(member.id, { disabled: true }, "disable")}>
                        {togglingStatus && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}
                        {togglingStatus ? "Disabling" : "Disable"}
                      </Button>}
                  </div>
                </td>
              </tr>;
            })}
          </tbody>
        </table>
      </div>}
    </section>

    <section className="panel" aria-labelledby="team-invites-heading">
      <h2 id="team-invites-heading" className="label">Pending invites</h2>
      {loading && <TeamInvitesSkeleton />}
      {invites && invites.length === 0 && <p className="page-note">No pending invites.</p>}
      {invites && invites.length > 0 && <div className="table-scroll">
        <table className="data-table">
          <thead>
            <tr><th scope="col">Target</th><th scope="col">Role</th><th scope="col">Expires</th><th scope="col"><span className="sr-only">Actions</span></th></tr>
          </thead>
          <tbody>
            {invites.map(inv => {
              const target = inv.github_login ? `github:${inv.github_login}` : inv.email;
              const rowBusy = busyAction?.id === inv.id;
              const regenerating = rowBusy && busyAction.kind === "regenerate";
              const revoking = rowBusy && busyAction.kind === "revoke";
              return <tr key={inv.id} data-invite={inv.id}>
                <td><code>{target}</code></td>
                <td><span className={roleBadgeClass(inv.role)}>{displayRole(inv.role)}</span></td>
                <td className="ticket-meta">{dayLabel(inv.expires_at)}</td>
                <td className="team-actions-cell">
                  <div className="team-actions">
                    <Button variant="ghost" size="sm" aria-label={`Regenerate invite link for ${target}`} disabled={anyRowBusy} aria-busy={regenerating || undefined} onClick={() => regenerateInvite(inv.id)}>
                      {regenerating
                        ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />
                        : <RefreshCw className="size-3.5" aria-hidden="true" />}
                      {regenerating ? "Regenerating" : "Regenerate link"}
                    </Button>
                    <Button variant="ghost" size="sm" className="text-danger" aria-label={`Revoke invite for ${target}`} disabled={anyRowBusy} aria-busy={revoking || undefined} onClick={() => revokeInvite(inv.id)}>
                      {revoking
                        ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />
                        : <Trash2 className="size-3.5" aria-hidden="true" />}
                      {revoking ? "Revoking" : "Revoke"}
                    </Button>
                  </div>
                </td>
              </tr>;
            })}
          </tbody>
        </table>
      </div>}
    </section>
  </>;
}
