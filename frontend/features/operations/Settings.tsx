"use client";
import { opensWorkspace } from "@/lib/types";
import { readConsolePreferences } from "@/lib/preferences";
import { connectionsOffMessage, GitHubConnection } from "@/components/console/GitHubConnection";
import { Select } from "@/components/ui/Select";
import { CodeBlock } from "@/components/ui/CodeBlock";
import { useEffect, useState } from "react";
import { request } from "@/lib/api";
import { statusText, valueLabel } from "@/lib/labels";
import { pagesOf, serviceLabel, titles } from "@/lib/navigation";
import { ResourceAllocation } from "./ResourceAllocation";
import {
  admin,
  can,
  csv,
  date,
  Facts,
  Form,
  has,
  items,
  Modal,
  services,
  State,
  Status,
  Table,
  useAction,
  useResource,
  type OperationsProps,
  type RecordData,
} from "./shared";
const serviceOption = (value: string) => ({ value, label: serviceLabel(value) });
/** Whether this person can use the console. Every role but "user" opens it without a
 * stored profile. That is how someone who signs in through an identity provider can
 * arrive. */
const roleOpens = (identity: OperationsProps["identity"]) =>
  admin(identity) ||
  (identity.roles?.length > 0 && !identity.roles.includes("user"));
/** Who is signed in, how, and what they are. */
function AccountFacts({ identity }: Pick<OperationsProps, "identity">) {
  const { mode, roles = [], provisioned } = identity;
  return (
    <Facts
      value={{
        account: identity.email || identity.subject,
        signed_in_with: mode === "local" ? "Local account" : "Single sign-on",
        [roles.length > 1 ? "roles" : "role"]: roles.map(valueLabel).join(", ") || "None yet",
        access: <Status value={provisioned || roleOpens(identity) ? "active" : "not set up"} />,
      }}
    />
  );
}
export function Settings({ identity }: OperationsProps) {
  const tokens = useResource("/api/v1/settings/tokens"),
    account = useResource("/api/v1/settings/huggingface"),
    workspaces = useResource("/api/v1/workspaces");
  const [create, setCreate] = useState(false),
    // Keys that are shown once. Each waits until the one before it was closed.
    [secrets, setSecrets] = useState<{ name: string; secret: string }[]>([]),
    [token, setToken] = useState(""),
    [preferences, setPreferences] = useState<RecordData>({
      theme: "light",
      compact: false,
      reduceMotion: false,
      live: true,
      startView: "overview",
    }),
    [saved, setSaved] = useState("");
  const action = useAction(() => {
    tokens.reload();
    account.reload();
  });
  useEffect(() => {
    try {
      const stored = readConsolePreferences();
      setPreferences((old) => ({
        ...old,
        ...stored,
        theme: stored?.theme === "dark" ? "dark" : "light",
      }));
    } catch {
      /* defaults */
    }
  }, []);
  function preference(name: string, value: unknown) {
    const next = { ...preferences, [name]: value, themeVersion: 1 };
    setPreferences(next);
    try {
      localStorage.setItem("kionga.console.preferences", JSON.stringify(next));
      document.documentElement.dataset.theme =
        next.theme === "dark" ? "dark" : "light";
      document.body.classList.toggle("compact-ui", !!next.compact);
      document.documentElement.dataset.reduceMotion = String(
        !!next.reduceMotion,
      );
      window.dispatchEvent(new Event("kionga:preferences"));
      setSaved("Preferences saved in this browser.");
    } catch {
      setSaved("Browser preferences could not be saved.");
    }
  }
  return (
    <>
      {action.feedback}
      <section className="panel">
        <h2>Profile and session</h2>
        <AccountFacts identity={identity} />
        <a className="standalone-link" href="/auth/logout">Sign out</a>
      </section>
      <section className="panel">
        <h2>Preferences</h2>
        <div className="form-grid">
          <label>
            Theme
            <Select
              value={preferences.theme}
              onChange={(event) => preference("theme", event.target.value)}
            >
              {["light", "dark"].map((value) => (
                <option key={value} value={value}>
                  {value[0].toUpperCase() + value.slice(1)}
                </option>
              ))}
            </Select>
          </label>
          <label>
            Start page
            <Select
              value={preferences.startView}
              onChange={(event) => preference("startView", event.target.value)}
            >
              {services
                .filter(
                  (service) =>
                    !["git", "workbench", "ide"].includes(service) &&
                    has(identity, service),
                )
                .map((value) => (
                  <option value={value} key={value}>
                    {titles[value] || valueLabel(value)}
                  </option>
                ))}
            </Select>
          </label>
          {[
            ["compact", "Compact density"],
            ["reduceMotion", "Reduce motion"],
            ["live", "Live updates"],
          ].map(([key, label]) => (
            <label key={key}>
              <input
                type="checkbox"
                checked={!!preferences[key]}
                onChange={(event) => preference(key, event.target.checked)}
              />
              {label}
            </label>
          ))}
        </div>
        {saved && <p role="status">{saved}</p>}
      </section>
      <section className="panel">
        <header className="page-header">
          <h2>Personal API keys</h2>
          <button className="primary" onClick={() => setCreate(true)}>
            Create API key
          </button>
        </header>
        <State {...tokens} retry={tokens.reload}>
          <Table
            rows={items(tokens.data)}
            note={(row) => action.feedbackAt(row.id)}
            columns={[
              { key: "name", label: "Name" },
              { key: "prefix", label: "Prefix" },
              {
                key: "services",
                label: "Services",
                render: (row) => (row.services || []).map(serviceLabel).join(", "),
              },
              {
                key: "project_ids",
                label: "Projects",
                render: (row) =>
                  (row.project_ids || []).join(", ") || "Granted projects",
              },
              {
                key: "expires_at",
                label: "Expires",
                render: (row) => date(row.expires_at),
              },
              {
                key: "last_used_at",
                label: "Last used",
                render: (row) => date(row.last_used_at),
              },
            ]}
            actions={(row) =>
              row.revoked_at ? (
                <Status value="revoked" />
              ) : (
                <button
                  className="danger"
                  disabled={action.busy}
                  onClick={() => {
                    if (
                      window.confirm(
                        "Revoke this key? Tools using it immediately lose access.",
                      )
                    )
                      void action
                        .run(
                          () =>
                            request(
                              `/api/v1/settings/tokens/${encodeURIComponent(row.id)}`,
                              { method: "DELETE" },
                            ),
                          "API key revoked.",
                          row.id,
                        )
                        .catch(() => {});
                  }}
                >
                  Revoke
                </button>
              )
            }
          />
        </State>
      </section>
      <GitHubConnection
        canConfigure={admin(identity)}
        canImport={
          can(identity, "projects_write") && can(identity, "git_write")
        }
      />
      <section className="panel">
        <h2>Hugging Face account</h2>
        <div className="button-row">
          <a
            href="https://huggingface.co/join"
            target="_blank"
            rel="noopener noreferrer"
          >
            Create a Hugging Face account
          </a>
          <a
            href="https://huggingface.co/settings/tokens"
            target="_blank"
            rel="noopener noreferrer"
          >
            Manage access tokens
          </a>
          {account.data?.connected && (
            <a
              href={`https://huggingface.co/${encodeURIComponent(account.data.username)}`}
              target="_blank"
              rel="noopener noreferrer"
            >
              View connected account
            </a>
          )}
        </div>
        <State {...account} retry={account.reload}>
          {account.data?.connected ? (
            <Facts
              value={{ account: account.data.username, connection: <Status value="connected" /> }}
            />
          ) : (
            <p>
              {account.data?.configured
                ? "Public discovery is available without an account. Connect to access private or gated models."
                : connectionsOffMessage(admin(identity))}
            </p>
          )}
          <form
            onSubmit={(event) => {
              event.preventDefault();
              const value = token.trim();
              setToken("");
              void action
                .run(
                  () =>
                    request("/api/v1/settings/huggingface", {
                      method: "PUT",
                      body: { token: value },
                    }),
                  "Account connected.",
                  "huggingface",
                )
                .catch(() => {});
            }}
          >
            <label>
              Access token
              <input
                type="password"
                autoComplete="new-password"
                value={token}
                onChange={(event) => setToken(event.target.value)}
                required
              />
            </label>
            <div className="button-row">
              <button
                className="primary"
                disabled={!account.data?.configured || action.busy}
              >
                Connect account
              </button>
              {account.data?.connected && (
                <button
                  type="button"
                  disabled={action.busy}
                  onClick={() =>
                    void action
                      .run(
                        () =>
                          request("/api/v1/settings/huggingface", {
                            method: "DELETE",
                          }),
                        "Account disconnected.",
                        "huggingface",
                      )
                      .catch(() => {})
                  }
                >
                  Disconnect
                </button>
              )}
            </div>
            {action.feedbackAt("huggingface")}
          </form>
        </State>
      </section>
      <section className="panel">
        <h2>Developer workspaces</h2>
        <State {...workspaces} retry={workspaces.reload}>
          <DeveloperWorkspaces
            identity={identity}
            initial={items(workspaces.data)}
          />
        </State>
      </section>
      {create && (
        <Modal title="Create personal API key" onClose={() => setCreate(false)}>
          <Form
            fields={[
              { name: "name", label: "Key name", required: true },
              {
                name: "expires_in_days",
                label: "Expires in days",
                type: "number",
                required: true,
                min: 1,
                max: 365,
              },
              {
                name: "services",
                label: "Service scopes",
                type: "multiselect",
                options: services
                  .filter(
                    (service) =>
                      !["workbench", "ide"].includes(service) &&
                      has(identity, service),
                  )
                  .map(serviceOption),
              },
              {
                name: "project_ids",
                label: "Project IDs",
                help: "Comma-separated. Empty uses your assigned projects.",
              },
            ]}
            initial={{ expires_in_days: 30, services: [] }}
            submit="Create key"
            onSubmit={async (value) => {
              if (!value.services?.length)
                throw new Error("Choose at least one service scope.");
              const created = await request<RecordData>(
                "/api/v1/settings/tokens",
                {
                  method: "POST",
                  body: { ...value, project_ids: csv(value.project_ids) },
                },
              );
              // Shown once, so it opens even when the form is closed by then.
              setSecrets((old) => [...old, { name: value.name, secret: created.secret }]);
              tokens.reload();
            }}
            onDone={() => setCreate(false)}
          />
        </Modal>
      )}
      {secrets[0] && (
        <Modal
          key={secrets[0].secret}
          title="Copy your API key"
          onClose={() => setSecrets((old) => old.slice(1))}
        >
          <p>
            The key <strong>{secrets[0].name}</strong> is shown once. Store it
            securely before closing.
          </p>
          <CodeBlock copy={false}>{secrets[0].secret}</CodeBlock>
          <button onClick={() => void navigator.clipboard.writeText(secrets[0].secret)}>
            Copy API key
          </button>
        </Modal>
      )}
    </>
  );
}

export function Profile({ identity, onNavigate }: OperationsProps) {
  const requests = useResource("/api/v1/access-requests");
  const [open, setOpen] = useState(false);
  return (
    <>
      <section className="panel">
        <h2>Your account</h2>
        <AccountFacts identity={identity} />
        {!identity.provisioned && !roleOpens(identity) && (
          <p>Your access has not been set up yet. Request access below.</p>
        )}
      </section>
      <section className="panel">
        <h2>Assigned services</h2>
        <div className="button-row">
          {services
            .filter((service) =>
              ["workbench", "ide"].includes(service)
                ? opensWorkspace(identity, service)
                : has(identity, service) &&
                  // A service identity has no account settings to connect a repository in.
                  !(service === "git" && identity.roles.includes("service")),
            )
            .map((service) =>
              ["workbench", "ide"].includes(service) ? (
                <a key={service} className="button-link" href={`/workspace?tool=${service}`}>
                  {serviceLabel(service)}
                </a>
              ) : service === "git" ? (
                // Repositories are connected with the account in Settings.
                <button key={service} onClick={() => onNavigate("settings")}>{serviceLabel(service)}</button>
              ) : (
                pagesOf(service).map((page) => (
                  <button key={page} onClick={() => onNavigate(page)}>
                    {titles[page]}
                  </button>
                ))
              ),
            )}
        </div>
      </section>
      <section className="panel">
        <h2>Resource allocation</h2>
        {identity.entitlements ? (
          <ResourceAllocation identity={identity} />
        ) : (
          <p>
            {admin(identity)
              ? "Administrators are not constrained by user workspace quotas."
              : roleOpens(identity)
                ? identity.roles.includes("viewer")
                  ? "Your role is read-only. It does not open workspaces, so it needs no capacity."
                  : "No workspace capacity has been assigned. Your role works without it, except for starting a Langflow workspace."
                : "No workspace capacity has been assigned. Request access below."}
          </p>
        )}
      </section>
      <section className="panel">
        <header className="page-header">
          <h2>Access requests</h2>
          <button
            disabled={items(requests.data)[0]?.status === "pending"}
            onClick={() => setOpen(true)}
          >
            {items(requests.data)[0]?.status === "pending"
              ? "Request pending"
              : "Request access"}
          </button>
        </header>
        <State {...requests} retry={requests.reload}>
          <Table
            rows={items(requests.data)}
            columns={[
              {
                key: "requested_services",
                label: "Services",
                render: (row) => (row.requested_services || []).map(serviceLabel).join(", "),
              },
              { key: "reason", label: "Reason" },
              {
                key: "status",
                label: "Status",
                render: (row) => <Status value={row.status} />,
              },
              { key: "note", label: "Decision" },
              {
                key: "created_at",
                label: "Requested",
                render: (row) => date(row.created_at),
              },
            ]}
          />
        </State>
      </section>
      {open && (
        <Modal title="Request platform access" onClose={() => setOpen(false)}>
          <Form
            fields={[
              {
                name: "requested_services",
                label: "Requested services",
                type: "multiselect",
                options: services.map(serviceOption),
              },
              {
                name: "reason",
                label: "Reason",
                type: "textarea",
                required: true,
              },
            ]}
            initial={{ requested_services: [] }}
            submit="Submit request"
            onSubmit={async (value) => {
              if (!value.requested_services.length)
                throw new Error("Choose at least one service.");
              await request("/api/v1/access-requests", {
                method: "POST",
                body: value,
              });
              requests.reload();
            }}
            onDone={() => setOpen(false)}
          />
        </Modal>
      )}
    </>
  );
}

const WORKSPACE_POLL_MS = 3000;
const startable = ["stopped"];
const stoppable = ["ready", "starting", "failed"];
/**
 * JupyterLab and the IDE share one pod and one volume per person. Start and
 * stop apply to both; stopping keeps every file. Compose installs run them
 * as stack services, so the controls give way to an explanation there.
 */
export function DeveloperWorkspaces({
  identity,
  initial,
}: {
  identity: OperationsProps["identity"];
  initial: RecordData[];
}) {
  const [rows, setRows] = useState<RecordData[]>(initial),
    action = useAction();
  useEffect(() => setRows(initial), [initial]);
  const transitioning = rows.some((item) => item.lifecycle?.transitioning);
  useEffect(() => {
    if (!transitioning) return;
    let live = true;
    const timer = setTimeout(() => {
      request("/api/v1/workspaces")
        .then((data) => live && setRows(items(data)))
        .catch(() => {});
    }, WORKSPACE_POLL_MS);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [transitioning, rows]);
  async function change(item: RecordData, verb: "start" | "stop") {
    await action
      .run(
        async () => {
          await request(`/api/v1/workspaces/${encodeURIComponent(item.id)}/${verb}`, {
            method: "POST",
          });
          setRows(items(await request("/api/v1/workspaces")));
        },
        verb === "start" ? `${item.name} is starting.` : `${item.name} is stopping.`,
      )
      .catch(() => {});
  }
  const visible = rows.filter((item) => has(identity, item.id));
  const managed = visible.filter(
    (item) => item.id !== "langflow" && item.lifecycle,
  );
  return (
    <>
      <div className="button-row">
        {visible
          .filter((item) => !managed.includes(item))
          .map((item) =>
            item.id === "langflow" ? (
              <a key={item.id} href="/console/langflow">
                Langflow workspaces
              </a>
            ) : item.available ? (
              <a
                key={item.id}
                href={`/workspace?tool=${encodeURIComponent(item.id)}`}
              >
                {item.name}
              </a>
            ) : (
              <button key={item.id} disabled title={item.message}>
                {item.name}: {statusText(item.state || "unavailable")}
              </button>
            ),
          )}
        <a href="/api-docs">API reference</a>
      </div>
      {managed.length > 0 && (
        <div className="resource-list" aria-label="Workspace controls">
          {managed.map((item) => {
            const lifecycle = item.lifecycle as RecordData;
            if (!lifecycle.managed && lifecycle.state === undefined)
              return (
                <article key={item.id}>
                  <strong>{item.name}</strong> <Status value={item.state} />
                  <p>{lifecycle.message}</p>
                  {item.available && (
                    <div className="button-row">
                      <a href={`/workspace?tool=${encodeURIComponent(item.id)}`}>
                        Open {item.name}
                      </a>
                    </div>
                  )}
                </article>
              );
            const state = String(lifecycle.state || item.state || "");
            const shared =
              Array.isArray(lifecycle.services) && lifecycle.services.length > 1;
            return (
              <article key={item.id}>
                <strong>{item.name}</strong> <Status value={state || "unknown"} />
                <p>{lifecycle.message || item.message}</p>
                {shared && (
                  <p>
                    JupyterLab and the IDE run in one workspace. Starting or
                    stopping either one applies to both. Files are kept when
                    stopped.
                  </p>
                )}
                <div className="button-row">
                  {item.available && (
                    <a href={`/workspace?tool=${encodeURIComponent(item.id)}`}>
                      Open {item.name}
                    </a>
                  )}
                  {lifecycle.managed && (
                    <>
                      <button
                        type="button"
                        aria-label={`Start ${item.name}`}
                        disabled={
                          action.busy || !startable.includes(state)
                        }
                        onClick={() => void change(item, "start")}
                      >
                        Start
                      </button>
                      <button
                        type="button"
                        aria-label={`Stop ${item.name}`}
                        disabled={action.busy || !stoppable.includes(state)}
                        onClick={() => void change(item, "stop")}
                      >
                        Stop
                      </button>
                    </>
                  )}
                </div>
              </article>
            );
          })}
        </div>
      )}
      <div aria-live="polite">{action.feedback}</div>
    </>
  );
}
