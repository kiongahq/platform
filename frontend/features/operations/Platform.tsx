"use client";
import { useState } from "react";
import { APIError, request } from "@/lib/api";
import {
  admin,
  can,
  Detail,
  encode,
  Facts,
  has,
  items,
  Modal,
  State,
  Status,
  Table,
  useAction,
  useResource,
  type OperationsProps,
  type RecordData,
} from "./shared";
import { ConfirmDialog } from "@/features/teams/shared";
import { StorageConnectionDialog } from "./StorageConnectionDialog";
import { FeatureStoreDialog } from "./FeatureStoreDialog";
import { InfrastructureConnectionDialog } from "./InfrastructureConnectionDialog";
/** Whether new operations use this connection. The gateway takes the one of its
 * service that was activated last; earlier ones keep their activation time. */
export const isActiveRuntime = (row: RecordData, connections: RecordData[]) =>
  Boolean(row.activated_at) &&
  !connections.some(
    (other) =>
      other.type === row.type &&
      Date.parse(other.activated_at || "") > Date.parse(row.activated_at),
  );
/** Passes a finished check on. A failed one is thrown, so that it is shown as
 * an error and not as a completed action. */
function passed(checked: RecordData): RecordData {
  const state = checked.health?.state ?? checked.status;
  if (["unhealthy", "unavailable"].includes(state))
    throw new Error(
      `${checked.name} failed its check. ${checked.health?.detail || checked.message || ""}`.trim(),
    );
  return checked;
}
/** What somebody else changed between two readings of a connection. The
 * credential reference is only said to differ: its name is not shown here. */
function connectionChanges(before: RecordData, now: RecordData): string[] {
  const changes = [["name", "Name"], ["type", "Service"], ["endpoint", "Address"], ["status", "Status"]]
    .filter(([key]) => before[key] !== now[key])
    .map(([key, label]) => `${label}: ${before[key] || "none"}, now ${now[key] || "none"}`);
  if (before.secret_ref !== now.secret_ref) changes.push("The credential reference is a different one.");
  if (before.activated_at !== now.activated_at) changes.push("It was selected for new operations.");
  return changes;
}
/** Confirms the removal of the connection as it is shown. The gateway removes
 * nothing when the record changed since. The dialog then shows the current
 * record and what changed, and the person decides again. */
function RemoveConnectionDialog({
  connection,
  onClose,
  onRemoved,
  onRefused,
}: {
  connection: RecordData;
  onClose: () => void;
  onRemoved: (removed: RecordData) => Promise<unknown>;
  onRefused: () => void;
}) {
  const [shown, setShown] = useState(connection),
    [changes, setChanges] = useState<string[]>([]);
  return (
    <ConfirmDialog
      title={`Remove ${shown.name}`}
      confirm="Remove connection"
      danger
      onClose={onClose}
      onConfirm={async () => {
        try {
          await request(
            `/api/v1/connections/${encode(shown.id)}?version=${encode(shown.version ?? "")}`,
            { method: "DELETE" },
          );
        } catch (failure) {
          if (failure instanceof APIError && failure.code === "connection_changed" && failure.latest) {
            setChanges(connectionChanges(shown, failure.latest));
            setShown(failure.latest);
          }
          onRefused();
          throw failure;
        }
        await onRemoved(shown);
      }}
    >
      {changes.length > 0 && (
        <section aria-label="What changed">
          <p>What changed since you opened this:</p>
          <ul>
            {changes.map((change) => (
              <li key={change}>{change}</li>
            ))}
          </ul>
          <p>Remove it only if you still want to.</p>
        </section>
      )}
      <p>
        Kionga forgets this {shown.type} connection to{" "}
        {shown.endpoint || "no address"} and stops showing its health. This
        cannot be undone, but you can add it again.
      </p>
      <p>
        The service itself is not changed.
        {shown.secret_ref !== "none" &&
          " The credential stays on the gateway. Delete it there if nothing else uses it."}
      </p>
    </ConfirmDialog>
  );
}
/** How an operator starts the services that the checks above look for. */
export function SetupGuide({ runtime }: { runtime?: string }) {
  if (runtime === "kubernetes")
    return (
      <details>
        <summary>Start the missing services</summary>
        <p>
          The Helm chart in the Kionga deploy repository installs these services.
          The built-in training pipeline also needs Prefect and a pipeline
          runner. Then add each service under Add connection and select Test.
          For Prefect, also select Use for new operations. A run needs an
          active engine.
        </p>
      </details>
    );
  if (runtime !== "compose") return null;
  return (
    <details>
      <summary>Start the missing services</summary>
      <p>
        Run these in your copy of the Kionga deploy repository. They need a
        running container engine.
      </p>
      <dl className="facts">
        <dt><code>make local-start</code></dt>
        <dd>Starts the stack from images you already have. Downloads nothing.</dd>
        <dt><code>make local-up</code></dt>
        <dd>Starts the stack, and downloads or builds what is missing.</dd>
        <dt><code>make local-status</code></dt>
        <dd>Lists every service and its state.</dd>
        <dt><code>make preflight</code></dt>
        <dd>Checks the training services before you submit a run.</dd>
        <dt><code>make first-model</code></dt>
        <dd>Trains the built-in sample model and serves it.</dd>
      </dl>
      <p>
        Then add each service under Add connection and select Test. For
        Prefect, also select Use for new operations. A run needs an active
        engine. A gateway started outside this stack needs addresses that it
        can reach.
      </p>
    </details>
  );
}
export function Platform({ identity }: OperationsProps) {
  const components = useResource("/api/v1/components"),
    connections = useResource("/api/v1/connections"),
    readiness = useResource(
      has(identity, "overview") ? "/api/v1/onboarding/readiness" : null,
    ),
    exporter = useResource("/api/v1/observability/log-export"),
    stores = useResource(
      admin(identity) ? "/api/v1/admin/feature-stores" : null,
    ),
    storage = useResource(
      admin(identity) ? "/api/v1/admin/storage-connections" : null,
    ),
    providers = useResource(
      admin(identity) ? "/api/v1/admin/feature-store-providers" : null,
    );
  const [connectionDialog, setConnectionDialog] = useState<{
      connection: RecordData | null;
      initial?: RecordData;
    } | null>(null),
    [detail, setDetail] = useState<RecordData | null>(null),
    [removing, setRemoving] = useState<RecordData | null>(null),
    [storageDialog, setStorageDialog] = useState<{
      connection: RecordData | null;
    } | null>(null),
    [featureDialog, setFeatureDialog] = useState<{
      connection: RecordData | null;
    } | null>(null);
  const manage = can(identity, "connections_write");
  const reload = () => {
    components.reload();
    connections.reload();
    readiness.reload();
    stores.reload();
    storage.reload();
  };
  const action = useAction(reload);
  // The result of a check is stored whether it passed or not, so the tables
  // are read again in both cases.
  const report = (check: () => Promise<RecordData>, message: string) =>
    action.run(async () => passed(await check()), message).catch((failure) => {
      reload();
      throw failure;
    });
  return (
    <>
      {action.feedback}
      <section className="panel">
        <header className="page-header">
          <h2>Components</h2>
          {manage && (
            <button
              onClick={() =>
                setConnectionDialog({
                  connection: null,
                  initial: { type: "prefect", secret_ref: "none" },
                })
              }
            >
              Add connection
            </button>
          )}
        </header>
        <State {...components} retry={components.reload}>
          <Table
            rows={items(components.data)}
            columns={[
              { key: "name", label: "Component" },
              { key: "category", label: "Category" },
              {
                key: "status",
                label: "Status",
                render: (row) => <Status value={row.status} />,
              },
              { key: "description", label: "Description" },
            ]}
            actions={(row) => (
              <button onClick={() => setDetail(row)}>Details</button>
            )}
          />
        </State>
      </section>
      <section className="panel">
        <h2>Connected infrastructure</h2>
        <State {...connections} retry={connections.reload}>
          <Table
            rows={items(connections.data)}
            columns={[
              { key: "name", label: "Name" },
              { key: "type", label: "Service" },
              { key: "endpoint", label: "Endpoint" },
              {
                key: "status",
                label: "Status",
                render: (row) => <Status value={row.status} />,
              },
              { key: "message", label: "Last check" },
              {
                key: "activated_at",
                label: "Active runtime",
                render: (row) =>
                  isActiveRuntime(row, items(connections.data)) ? "Yes" : "No",
              },
            ]}
            actions={manage ? (row) => (
              <>
                <button
                  disabled={action.busy}
                  onClick={() => setConnectionDialog({ connection: row })}
                >
                  Edit
                </button>
                <button
                  disabled={action.busy}
                  onClick={() =>
                    void report(
                      () =>
                        request(
                          `/api/v1/connections/${encode(row.id)}/test`,
                          { method: "POST", body: {} },
                        ),
                      "Connection checked.",
                    )
                      .then(setDetail)
                      .catch(() => {})
                  }
                >
                  Test
                </button>
                {["prefect", "openfaas"].includes(row.type) && (
                  <button
                    disabled={action.busy}
                    onClick={() =>
                      void action
                        .run(
                          () =>
                            request(
                              `/api/v1/connections/${encode(row.id)}/activate`,
                              { method: "POST", body: {} },
                            ),
                          "Runtime activated for new operations.",
                        )
                        .catch(() => {})
                    }
                  >
                    Use for new operations
                  </button>
                )}
                {isActiveRuntime(row, items(connections.data)) ? (
                  <small>
                    New operations use this connection. To remove it, first
                    select Use for new operations on another one.
                  </small>
                ) : (
                  <button
                    className="danger"
                    disabled={action.busy}
                    onClick={() => setRemoving(row)}
                  >
                    Remove
                  </button>
                )}
              </>
            ) : undefined}
          />
        </State>
      </section>
      <section className="panel">
        <h2>Production readiness</h2>
        <State {...readiness} retry={readiness.reload}>
          <p>{readiness.data?.percent ?? 0}% of checks ready</p>
          <Table
            rows={items(readiness.data)}
            columns={[
              { key: "label", label: "Check" },
              {
                key: "status",
                label: "Status",
                render: (row) => <Status value={row.status} />,
              },
              { key: "description", label: "Detail" },
            ]}
          />
          {admin(identity) && readiness.data && !readiness.data.ready && (
            <SetupGuide runtime={readiness.data.runtime} />
          )}
        </State>
      </section>
      <section className="panel">
        <h2>Log export</h2>
        <State {...exporter} retry={exporter.reload}>
          {exporter.data && <Facts value={exporter.data} />}
        </State>
      </section>
      {admin(identity) && (
        <>
          <section className="panel">
            <header className="page-header">
              <h2>Feature store connections</h2>
              <button onClick={() => setFeatureDialog({ connection: null })}>
                Add feature store
              </button>
            </header>
            <State {...stores} retry={stores.reload}>
              <Table
                rows={items(stores.data)}
                columns={[
                  { key: "name", label: "Store" },
                  { key: "provider", label: "Provider" },
                  { key: "config", label: "Configuration" },
                  {
                    key: "allowed_projects",
                    label: "Projects",
                    render: (row) =>
                      (row.allowed_projects || []).join(", ") || "All projects",
                  },
                  {
                    key: "health",
                    label: "Health",
                    render: (row) => (
                      <>
                        <Status value={row.health?.state} />
                        <small>{row.health?.detail}</small>
                      </>
                    ),
                  },
                ]}
                actions={(row) => (
                  <>
                    {/* The internal store is configured by the platform
                        environment; the API refuses to replace it. */}
                    {row.id !== "internal" && (
                      <button
                        disabled={action.busy}
                        onClick={() => setFeatureDialog({ connection: row })}
                      >
                        Edit
                      </button>
                    )}
                    <button
                      disabled={action.busy}
                      onClick={() =>
                        void report(
                          () =>
                            request(
                              `/api/v1/admin/feature-stores/${encode(row.id)}/test`,
                              { method: "POST", body: {} },
                            ),
                          "Store checked.",
                        )
                          .then(setDetail)
                          .catch(() => {})
                      }
                    >
                      Test
                    </button>
                    {row.id !== "internal" && (
                      <button
                        className="danger"
                        disabled={action.busy}
                        onClick={() => {
                          if (
                            window.confirm(
                              "Remove this store connection? Projects using it will lose access.",
                            )
                          )
                            void action
                              .run(
                                () =>
                                  request(
                                    `/api/v1/admin/feature-stores/${encode(row.id)}`,
                                    { method: "DELETE" },
                                  ),
                                "Feature store removed.",
                              )
                              .catch(() => {});
                        }}
                      >
                        Remove
                      </button>
                    )}
                  </>
                )}
              />
            </State>
          </section>
          <section className="panel">
            <header className="page-header">
              <h2>Object storage connections</h2>
              <button onClick={() => setStorageDialog({ connection: null })}>
                Add object storage
              </button>
            </header>
            <State {...storage} retry={storage.reload}>
              <Table
                rows={items(storage.data)}
                columns={[
                  { key: "name", label: "Connection" },
                  { key: "endpoint", label: "Endpoint" },
                  { key: "bucket", label: "Bucket" },
                  { key: "region", label: "Region" },
                  {
                    key: "health",
                    label: "Health",
                    render: (row) => (
                      <>
                        <Status value={row.health?.state} />
                        <small>{row.health?.detail}</small>
                      </>
                    ),
                  },
                ]}
                actions={(row) => (
                  <>
                    <button
                      disabled={action.busy}
                      onClick={() => setStorageDialog({ connection: row })}
                    >
                      Edit
                    </button>
                    <button
                      disabled={action.busy}
                      onClick={() =>
                        void report(
                          () =>
                            request(
                              `/api/v1/admin/storage-connections/${encode(row.id)}/test`,
                              { method: "POST", body: {} },
                            ),
                          "Storage checked.",
                        )
                          .then(setDetail)
                          .catch(() => {})
                      }
                    >
                      Test
                    </button>
                    <button
                      className="danger"
                      disabled={action.busy}
                      onClick={() => {
                        if (
                          window.confirm(
                            "Remove this storage connection? Projects using it will lose access.",
                          )
                        )
                          void action
                            .run(
                              () =>
                                request(
                                  `/api/v1/admin/storage-connections/${encode(row.id)}`,
                                  { method: "DELETE" },
                                ),
                              "Storage connection removed.",
                            )
                            .catch(() => {});
                      }}
                    >
                      Remove
                    </button>
                  </>
                )}
              />
            </State>
          </section>
        </>
      )}
      {removing && (
        <RemoveConnectionDialog
          connection={removing}
          onClose={() => setRemoving(null)}
          onRemoved={(removed) =>
            action.run(async () => null, `Removed ${removed.name}.`)
          }
          onRefused={reload}
        />
      )}
      {connectionDialog && (
        <InfrastructureConnectionDialog
          connection={connectionDialog.connection}
          initial={connectionDialog.initial}
          onClose={() => setConnectionDialog(null)}
          onSaved={(checked) => {
            setConnectionDialog(null);
            report(
              async () => checked,
              checked.message || "Connection checked.",
            ).catch(() => {});
          }}
        />
      )}
      {featureDialog && (
        <FeatureStoreDialog
          connection={featureDialog.connection}
          providers={items(providers.data)}
          onClose={() => setFeatureDialog(null)}
          onSaved={(checked) => {
            setFeatureDialog(null);
            report(
              async () => checked,
              checked.health?.detail || "Store checked.",
            ).catch(() => {});
          }}
        />
      )}
      {storageDialog && (
        <StorageConnectionDialog
          connection={storageDialog.connection}
          onClose={() => setStorageDialog(null)}
          onSaved={(checked) => {
            setStorageDialog(null);
            report(
              async () => checked,
              checked.health?.detail || checked.message || "Connection checked.",
            ).catch(() => {});
          }}
        />
      )}
      {detail && (
        <Modal
          title={detail.name || "Connection check"}
          onClose={() => setDetail(null)}
        >
          <Facts value={detail} />
          {detail.name &&
            detail.category &&
            can(identity, "connections_write") && (
              <button
                onClick={() => {
                  const presets: Record<string, RecordData> = {
                    "API Gateway": {
                      type: "kubernetes",
                      endpoint: `${location.origin}/api/v1/health`,
                    },
                    "Pipeline Engine": {
                      type: "prefect",
                      endpoint: "http://prefect-server:4200/api",
                    },
                    "Experiment Tracker": {
                      type: "mlflow",
                      endpoint: "http://mlflow:5000/health",
                    },
                    "Feature Store": {
                      type: "redis",
                      endpoint: "http://feature-gateway:8083/healthz",
                    },
                    "Object Store": {
                      type: "rustfs",
                      endpoint: "http://objectstore:9000/health",
                    },
                    "Inference Engine": {
                      type: "kubernetes",
                      endpoint: "http://serving-manager:8085/healthz",
                    },
                    "Agent Observability": {
                      type: "langfuse",
                      endpoint: "http://langfuse:3000/api/public/health",
                    },
                    "Streaming Broker": {
                      type: "kafka",
                      endpoint: "http://kafka-rest:8082",
                    },
                    Kubernetes: {
                      type: "kubernetes",
                      endpoint: "https://kubernetes.default.svc/version",
                    },
                  };
                  setConnectionDialog({
                    connection: null,
                    initial: {
                      type: "kubernetes",
                      endpoint: "",
                      ...presets[detail.name],
                      name: detail.name.toLowerCase().replaceAll(" ", "-"),
                      secret_ref: "none",
                    },
                  });
                  setDetail(null);
                }}
              >
                Configure connection
              </button>
            )}
        </Modal>
      )}
    </>
  );
}
