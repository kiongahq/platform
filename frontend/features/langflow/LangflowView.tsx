"use client";
import {Select} from "@/components/ui/Select";
import { useEffect, useState } from "react";
import { request, errorMessage } from "@/lib/api";
import { useQuery } from "@/hooks/useQuery";
import { items, isAdministrator, hasService, opensWorkspace, type Entity } from "@/lib/types";
import {
  ActionForm,
  DataState,
  Feedback,
  Modal,
  ResourceTable,
  Status,
  type ViewProps,
  type Field,
} from "@/features/shared/View";
import { RecordDetails, useAction } from "@/features/operations/shared";
import { reportLateFailure, useOnScreen } from "@/lib/lateFailure";
import { StorageConnectionDialog } from "@/features/operations/StorageConnectionDialog";
export function LangflowView({ identity, project, resource, onNavigate }: ViewProps) {
  useEffect(() => {
    if (resource === "datasets") document.getElementById("project-datasets")?.focus();
  }, [resource]);
  const workspaces = useQuery<Entity>("/api/v1/langflow-workspaces"),
    snapshots = useQuery<Entity>("/api/v1/langflow-snapshots"),
    agents = useQuery<Entity>(
      hasService(identity, "agents") ? "/api/v1/agents" : null,
    ),
    projects = useQuery<Entity>("/api/v1/project-options");
  const [dialog, setDialog] = useState<{
      kind: string;
      item?: Entity;
      flows?: Entity[];
    } | null>(null);
  const managed = workspaces.data?.mode === "kubernetes",
    writable = identity.permissions.agents_write === true;
  const scope = (value: Entity[]) =>
    value.filter(
      (item) => !project || item.project_id === project || item.id === "local",
    );
  const listed = scope(items(workspaces.data));
  const projectOptions = items(projects.data).map((item) => ({
    value: item.id,
    label: item.name,
  }));
  // What a workspace or snapshot reports leaves with the project it was shown for.
  const action = useAction(() => {
    workspaces.reload();
    snapshots.reload();
  }, project);
  const workspacePath = (item: Entity) =>
    `/api/v1/langflow-workspaces/${encodeURIComponent(item.id)}`;
  function open(item: Entity) {
    location.assign(
      `/workspace?${new URLSearchParams({ tool: "langflow", instance: item.id, ...((item.project_id || project) ? { project: item.project_id || project } : {}) })}`,
    );
  }
  function capture(item: Entity) {
    void action.read(
      async () => {
        const flows = items(await request<Entity>(`${workspacePath(item)}/flows`));
        if (!flows.length)
          throw new Error(
            "Save a flow in the Langflow canvas before capturing it.",
          );
        return flows;
      },
      item.id,
      // A list that arrives late never replaces a dialog opened since.
      (flows) => setDialog((shown) => shown ?? { kind: "capture", item, flows }),
    );
  }
  function change(verb: "start" | "stop" | "restart" | "delete", item: Entity) {
    if (
      verb === "delete" &&
      !window.confirm(
        `Delete workspace ${item.name} and its stored flows permanently?`,
      )
    )
      return;
    void action
      .run(
        () =>
          request(`${workspacePath(item)}${verb === "delete" ? "" : `/${verb}`}`, {
            method: verb === "delete" ? "DELETE" : "POST",
          }),
        `Workspace ${item.name}: ${verb} requested.`,
        item.id,
      )
      .catch(() => {});
  }
  return (
    <section id="langflow" aria-label="Langflow workspaces">
      <div className="toolbar">
        <p>Build flows in persistent Langflow workspaces.</p>
        <div className="button-row">
          <button onClick={() => onNavigate("agent-designer")}>
            Native designer
          </button>
          {managed && !identity.roles.includes("viewer") && (
            <button
              className="primary"
              onClick={() => setDialog({ kind: "create" })}
            >
              Create workspace
            </button>
          )}
        </div>
      </div>
      {action.feedback}
      <DataState
        loading={workspaces.loading && !workspaces.data}
        error={workspaces.error}
        onRetry={workspaces.reload}
      >
        <div id="langflow-list">
          {listed.length > 0 && <ResourceTable
            rows={listed}
            columns={[
              { key: "name", label: "Workspace" },
              {
                key: "project_id",
                label: "Project",
                render: (item) =>
                  projectOptions.find((p) => p.value === item.project_id)
                    ?.label || "Local administrator",
              },
              {
                key: "state",
                label: "State",
                render: (item) => <Status value={item.state} />,
              },
              {
                key: "cpu",
                label: "Resources",
                render: (item) =>
                  item.id === "local"
                    ? "Shared local canvas"
                    : `${item.cpu} CPU / ${item.memory_gb} GB memory / ${item.storage_gb} GB storage`,
              },
            ]}
            actions={(item) => (
              <>
                {opensWorkspace(identity, "langflow") && (
                  <button
                    className="primary"
                    disabled={!["ready", "configured"].includes(item.state)}
                    onClick={() => open(item)}
                  >
                    Open canvas
                  </button>
                )}
                {!identity.roles.includes("viewer") && (
                  <button
                    disabled={!["ready", "configured"].includes(item.state) || action.busy}
                    onClick={() => capture(item)}
                  >
                    Capture flow
                  </button>
                )}
                {item.id !== "local" && !identity.roles.includes("viewer") && (
                  <>
                    <button
                      disabled={action.busy}
                      onClick={() =>
                        change(
                          item.state === "stopped" ? "start" : "stop",
                          item,
                        )
                      }
                    >
                      {item.state === "stopped" ? "Start" : "Stop"}
                    </button>
                    <button
                      disabled={item.state === "stopped" || action.busy}
                      onClick={() => change("restart", item)}
                    >
                      Restart
                    </button>
                    <button
                      className="danger"
                      disabled={action.busy}
                      onClick={() => change("delete", item)}
                    >
                      Delete
                    </button>
                  </>
                )}
              </>
            )}
            note={(item) => action.feedbackAt(item.id)}
          />}
        </div>
        {!listed.length && (
          <div className="empty-state">
            <h2>No Langflow workspaces</h2>
            <p>
              {managed
                ? "Create a workspace assigned to your project."
                : "The local canvas requires a running Langflow service, a gateway upstream configuration, and the local bootstrap administrator account."}
            </p>
            <a href="https://kiongahq.github.io/docs/guides/langflow/">
              Langflow setup guide
            </a>
          </div>
        )}
      </DataState>
      <section>
        <h2>Flow snapshots</h2>
        <DataState
          loading={snapshots.loading && !snapshots.data}
          error={snapshots.error}
          onRetry={snapshots.reload}
        >
          <ResourceTable
            rows={scope(items(snapshots.data))}
            columns={[
              { key: "name", label: "Flow" },
              { key: "revision", label: "Revision" },
              { key: "flow_id", label: "Flow ID" },
              {
                key: "invoke_path",
                label: "Stable API",
                render: (item) =>
                  item.invoke_path ? (
                    <code>{item.invoke_path}</code>
                  ) : (
                    "Not activated"
                  ),
              },
              {
                key: "deployments",
                label: "Deployments",
                render: (item) => (
                  <>
                    {items(agents.data)
                      .filter((agent) => agent.snapshot_id === item.id)
                      .map((agent) => (
                        <div key={agent.id}>
                          <span>
                            {agent.name} revision {agent.snapshot_revision}{" "}
                          </span>
                          <Status value={agent.status} />
                          {managed &&
                            item.owner_subject === identity.subject &&
                            writable && hasService(identity, "agents") &&
                            agent.status === "ready" &&
                            item.active_agent_id !== agent.id && (
                              <button
                                disabled={action.busy}
                                onClick={() =>
                                  void action
                                    .run(
                                      () =>
                                        request(
                                          `/api/v1/langflow-snapshots/${encodeURIComponent(item.id)}/activate`,
                                          {
                                            method: "POST",
                                            body: { agent_id: agent.id },
                                          },
                                        ),
                                      `${item.name}: revision ${agent.snapshot_revision} is active.`,
                                      `snapshot:${item.id}`,
                                    )
                                    .catch(() => {})
                                }
                              >
                                {item.active_agent_id && agent.snapshot_revision < item.active_revision ? "Roll back to" : "Activate"} revision {agent.snapshot_revision}
                              </button>
                            )}
                        </div>
                      ))}
                  </>
                ),
              },
            ]}
            actions={(item) => (
              <>
                {managed &&
                  item.owner_subject === identity.subject &&
                  writable && (
                    <button
                      onClick={() => setDialog({ kind: "publish", item })}
                    >
                      Publish
                    </button>
                  )}
              </>
            )}
            details={(item) => <RecordDetails value={item} />}
            note={(item) => action.feedbackAt(`snapshot:${item.id}`)}
          />
        </DataState>
      </section>
      <LangflowResources
        project={project}
        admin={isAdministrator(identity)}
        projectOptions={projectOptions}
      />
      {dialog && (
        <Modal
          title={
            dialog.kind === "create"
              ? "Create Langflow workspace"
              : dialog.kind === "capture"
                ? "Capture saved flow"
                : "Publish flow snapshot"
          }
          onClose={() => setDialog(null)}
        >
          {dialog.kind === "create" ? (
            <ActionForm
              fields={[
                { name: "name", label: "Name", required: true },
                {
                  name: "project_id",
                  label: "Project",
                  type: "select",
                  options: projectOptions,
                  value: project || projectOptions[0]?.value,
                  required: true,
                },
                {
                  name: "cpu",
                  label: "CPU",
                  type: "number",
                  value: 1,
                  min: 1,
                  max: 32,
                },
                {
                  name: "memory_gb",
                  label: "Memory (GB)",
                  type: "number",
                  value: 2,
                  min: 1,
                  max: 128,
                },
                {
                  name: "storage_gb",
                  label: "Storage (GB)",
                  type: "number",
                  value: 10,
                  min: 1,
                  max: 1000,
                },
              ]}
              submit="Create workspace"
              onSubmit={async (body) => {
                await request("/api/v1/langflow-workspaces", {
                  method: "POST",
                  body,
                });
                workspaces.reload();
              }}
              onDone={() => setDialog(null)}
            />
          ) : dialog.kind === "capture" ? (
            <CaptureFlowForm workspace={dialog.item!} flows={dialog.flows || []} snapshots={items(snapshots.data)} project={project} projectOptions={projectOptions} onSaved={() => { setDialog((shown) => (shown === dialog ? null : shown)); snapshots.reload(); }} />
          ) : (
            <ActionForm
              fields={[
                {
                  name: "revision",
                  label: "Revision",
                  type: "select",
                  value: String(dialog.item?.revision),
                  options: [
                    dialog.item?.revision,
                    ...(dialog.item?.history || []).map(
                      (item: Entity) => item.revision,
                    ),
                  ].map((revision) => String(revision)),
                },
                {
                  name: "min_replicas",
                  label: "Minimum replicas",
                  type: "number",
                  value: 1,
                  min: 1,
                },
                {
                  name: "max_replicas",
                  label: "Maximum replicas",
                  type: "number",
                  value: 1,
                  min: 1,
                },
                { name: "cpu", label: "CPU", value: "500m" },
                { name: "memory", label: "Memory", value: "1Gi" },
              ]}
              submit="Publish"
              onSubmit={async (values) => {
                if (!Number.isInteger(values.min_replicas) || !Number.isInteger(values.max_replicas) || values.min_replicas < 1 || values.max_replicas < values.min_replicas) throw new Error("Maximum replicas must be at least the positive minimum replicas.");
                await request(
                  `/api/v1/langflow-snapshots/${encodeURIComponent(dialog.item?.id)}/publish`,
                  {
                    method: "POST",
                    body: {
                      revision: Number(values.revision),
                      autoscaling: {
                        min_replicas: values.min_replicas,
                        max_replicas: values.max_replicas,
                      },
                      resources: { cpu: values.cpu, memory: values.memory },
                    },
                  },
                );
                agents.reload();
                snapshots.reload();
              }}
              onDone={() => setDialog(null)}
            />
          )}
        </Modal>
      )}
    </section>
  );
}
function LangflowResources({
  project,
  admin,
  projectOptions,
}: {
  project: string;
  admin: boolean;
  projectOptions: Array<{ value: string; label: string }>;
}) {
  const specs = [
    {
      key: "datasets",
      title: "Project datasets",
      path: "/api/v1/datasets",
      admin: "/api/v1/admin/datasets",
      fields: [
        { name: "name", label: "Name", required: true },
        { name: "bucket", label: "Bucket", required: true },
        { name: "prefix", label: "Object prefix" },
        { name: "description", label: "Description" },
      ],
    },
    {
      key: "registered-storage",
      title: "Registered storage",
      path: "/api/v1/registered-storage",
      storageDialog: true,
    },
    {
      key: "knowledge-bases",
      title: "Knowledge bases",
      path: "/api/v1/knowledge-bases",
      admin: "/api/v1/admin/knowledge-bases",
      fields: [
        { name: "name", label: "Name", required: true },
        {
          name: "backend",
          label: "Backend",
          type: "select",
          options: ["qdrant", "pgvector"],
          value: "qdrant",
        },
        { name: "endpoint", label: "Qdrant endpoint" },
        {
          name: "dimensions",
          label: "Dimensions",
          type: "number",
          value: 1536,
          min: 1,
        },
        { name: "secret_ref", label: "Qdrant secret reference" },
        { name: "dsn_ref", label: "PostgreSQL DSN reference" },
      ],
    },
    {
      key: "agent-api-connections",
      title: "Approved API connections",
      path: "/api/v1/agent-api-connections",
      admin: "/api/v1/admin/agent-api-connections",
      fields: [
        { name: "name", label: "Name", required: true },
        { name: "endpoint", label: "Endpoint", required: true },
        { name: "secret_ref", label: "Secret reference", required: true },
        { name: "description", label: "Description" },
      ],
    },
  ];
  return (
    <>
      {specs.map((spec) => (
        <ResourceSection
          key={spec.key}
          spec={spec}
          project={project}
          admin={admin}
          projectOptions={projectOptions}
        />
      ))}
    </>
  );
}
/** What a look at each dataset's location found. The table shows it under the row. */
function useDatasetChecks() {
  const [found, setFound] = useState<Record<string, { text: string; state?: "busy" | "failed" }>>({});
  async function check(id: string) {
    const setStatus = (text: string, state?: "busy" | "failed") =>
      setFound((old) => ({ ...old, [id]: { text, state } }));
    setStatus("Checking storage…", "busy");
    try {
      const listing = await request<Entity>(`/api/v1/datasets/${encodeURIComponent(id)}/objects`);
      if (listing?.objects?.length) setStatus("Objects listed. File contents have not been checked.");
      else if (listing?.prefixes?.length) setStatus("Subfolders listed. Files have not been checked.");
      else if (Array.isArray(listing?.objects) || Array.isArray(listing?.prefixes)) setStatus("No objects listed. Check the bucket and prefix.");
      else throw new Error();
    } catch {
      setStatus("Could not verify this location. Check storage setup, bucket access and prefix.", "failed");
    }
  }
  return {
    button: (id: string) => (
      <button disabled={found[id]?.state === "busy"} onClick={() => void check(id)}>Check location</button>
    ),
    note: (id: string) =>
      found[id] && (
        <p role="status" className={`feedback${found[id].state === "failed" ? " error" : ""}`}>{found[id].text}</p>
      ),
  };
}

function ResourceSection({
  spec,
  project,
  admin,
  projectOptions,
}: {
  spec: Entity;
  project: string;
  admin: boolean;
  projectOptions: Array<{ value: string; label: string }>;
}) {
  const query = useQuery<Entity>(spec.path),
    [open, setOpen] = useState(false), [backend, setBackend] = useState("qdrant"),
    [storageOpen, setStorageOpen] = useState(false);
  const checks = useDatasetChecks(),
    datasets = spec.key === "datasets";
  return (
    <section>
      <header className="toolbar">
        <h2 id={datasets ? "project-datasets" : undefined} tabIndex={-1}>{spec.title}</h2>
        {admin && spec.admin && (
          <button aria-label={`Register ${spec.title.toLowerCase()}`} onClick={() => setOpen(!open)}>Register</button>
        )}
        {admin && spec.storageDialog && (
          <button onClick={() => setStorageOpen(true)}>Register storage</button>
        )}
      </header>
      {datasets && (
        <p>{admin
          ? "Registration saves a bucket and prefix without uploading or verifying files. Use Check location to list what is there."
          : "An administrator registers datasets. Project users also need a storage allocation and access to the dataset bucket."}</p>
      )}
      <DataState
        loading={query.loading && !query.data}
        error={query.error}
        onRetry={query.reload}
      >
        <ResourceTable
          rows={items(query.data).filter(
            (item) =>
              !project ||
              (spec.storageDialog
                ? // A storage connection is granted to several projects; the
                  // gateway lists the ones this person can reach.
                  (item.project_ids || []).includes(project)
                : item.project_id === project),
          )}
          columns={[
            { key: "name", label: "Name" },
            { key: "id", label: "ID" },
            { key: "description", label: "Description" },
          ]}
          actions={datasets ? (item) => checks.button(item.id) : undefined}
          details={(item) => <RecordDetails value={item} />}
          note={datasets ? (item) => checks.note(item.id) : undefined}
        />
      </DataState>
      {storageOpen && (
        <StorageConnectionDialog
          defaultProjects={project ? [project] : projectOptions.length === 1 ? [projectOptions[0].value] : []}
          onClose={() => setStorageOpen(false)}
          onSaved={query.reload}
        />
      )}
      {open && (<div className="panel">
        {spec.key === "knowledge-bases" && <label className="field">Backend<Select value={backend} onChange={event => setBackend(event.target.value)}><option value="qdrant">Qdrant</option><option value="pgvector">PostgreSQL pgvector</option></Select></label>}
        <ActionForm
          fields={
            [
              {
                name: "project_id",
                label: "Project",
                type: "select",
                options: projectOptions,
                value: project || projectOptions[0]?.value,
                required: true,
              },
              ...spec.fields.filter((field: Field) => spec.key !== "knowledge-bases" || (field.name !== "backend" && (backend === "pgvector" ? !["endpoint", "secret_ref"].includes(field.name) : field.name !== "dsn_ref"))),
            ] as Field[]
          }
          submit="Register"
          onSubmit={async (body) => {
            if (spec.key === "knowledge-bases") body.backend = backend;
            if (body.backend === "qdrant") delete body.dsn_ref;
            else if (body.backend === "pgvector") {
              delete body.endpoint;
              delete body.secret_ref;
            }
            await request(spec.admin, { method: "POST", body });
            query.reload();
          }}
          onDone={() => setOpen(false)}
        />
      </div>)}
    </section>
  );
}

export function CaptureFlowForm({ workspace, flows, snapshots, project, projectOptions, onSaved }: { workspace: Entity; flows: Entity[]; snapshots: Entity[]; project: string; projectOptions: Array<{value:string;label:string}>; onSaved: () => void }) {
  const [flowID, setFlowID] = useState(flows[0]?.id || ''), [projectID, setProjectID] = useState(workspace.project_id || project || projectOptions[0]?.value || ''), [snapshotID,setSnapshotID] = useState(''), [busy,setBusy] = useState(false), [error,setError] = useState('');
  const onScreen = useOnScreen();
  const matching = snapshots.filter(item => item.workspace_id === workspace.id && item.flow_id === flowID && item.project_id === projectID);
  async function save(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault(); setBusy(true); setError('');
    try {
      const current = matching.find(item => item.id === snapshotID);
      if (snapshotID && !current) throw new Error('Select a snapshot for this flow and project.');
      await request(`/api/v1/langflow-workspaces/${encodeURIComponent(workspace.id)}/snapshots`, { method:'POST', body:{flow_id:flowID,project_id:projectID,snapshot_id:snapshotID,revision:current?.revision || 0} });
      onSaved();
    } catch(failure) { if (!onScreen.current) reportLateFailure(failure); setError(errorMessage(failure)); } finally { setBusy(false); }
  }
  return <form onSubmit={save} onChange={() => setError('')} aria-busy={busy}><label className="field">Saved flow<Select value={flowID} required disabled={busy} onChange={event => {setFlowID(event.target.value);setSnapshotID('');}}>{flows.map(flow=><option key={flow.id} value={flow.id}>{flow.name || flow.id}</option>)}</Select></label><label className="field">Project<Select value={projectID} required disabled={busy || !!workspace.project_id} onChange={event=>{setProjectID(event.target.value);setSnapshotID('');}}>{projectOptions.map(option=><option key={option.value} value={option.value}>{option.label}</option>)}</Select></label><label className="field">Snapshot<Select value={snapshotID} disabled={busy} onChange={event=>setSnapshotID(event.target.value)}><option value="">New snapshot</option>{matching.map(snapshot=><option key={snapshot.id} value={snapshot.id}>{snapshot.name} revision {snapshot.revision}</option>)}</Select></label><Feedback error={error}/><button type="submit" disabled={busy || !flowID || !projectID}>{busy ? 'Saving…' : 'Save snapshot revision'}</button></form>;
}
