"use client";
import { CodeBlock } from "@/components/ui/CodeBlock";
import { DownloadButton } from "@/components/ui/DownloadButton";
import { Select } from "@/components/ui/Select";
import { CodeEditor } from "@/components/ui/CodeEditor";
import { Fragment, useEffect, useState, type FormEvent } from "react";
import { request } from "@/lib/api";
import { FormLock, useHeldFocus, usePlacedFeedback } from "@/features/shared/View";
import { useOnScreen } from "@/lib/lateFailure";
import { Logs } from "./Logs";
import { ExecutionGraph } from "./ExecutionGraph";
import {
  can,
  has,
  date,
  Detail,
  encode,
  Facts,
  items,
  Modal,
  projectNames,
  scoped,
  State,
  Status,
  Table,
  useAction,
  useResource,
  type OperationsProps,
  type RecordData,
} from "./shared";
const triggerLabels: Record<string, string> = {
  manual: "Manual",
  schedule: "Schedule",
  api: "API",
  event: "Event",
  retry: "Retry",
  sample: "Sample record",
};
/** The example a new installation starts with. No engine executed it. */
export const isSampleRun = (run?: RecordData | null) => run?.trigger === "sample";
/** A run's steps. Those of the example carry no result, because none ran. */
export const runSteps = (run: RecordData): RecordData[] =>
  (run.steps || []).map((step: RecordData) =>
    isSampleRun(run)
      ? { ...step, status: "sample", progress: null, started_at: null, ended_at: null }
      : step,
  );
/** How a run started. Runs recorded before triggers existed show "Unknown". */
export function triggerLabel(value: unknown): string {
  const key = typeof value === "string" ? value.trim() : "";
  return key ? (triggerLabels[key] ?? key) : "Unknown";
}
/** When a step started or ended, or why there is no such time yet. */
export function stepTime(step: RecordData, key: "started_at" | "ended_at"): string {
  if (date(step[key]) !== "Not recorded") return date(step[key]);
  const status = step.status || "pending";
  if (["pending", "queued"].includes(status)) return key === "started_at" ? "Not started yet" : "—";
  return status === "running" && key === "ended_at" ? "Not ended yet" : "Not recorded";
}
/** What carries out the jobs, named as in the pipeline editor. */
const engineLabel = (mode?: string) =>
  ({ prefect: "Containers / pipeline runner", functions: "Functions / OpenFaaS" })[mode || "prefect"] ??
  mode;
/**
 * Who started a run. The gateway's owner_label wins when present: it resolves
 * the owner to an email only for callers allowed to see it (administrators,
 * operators and the owner) and is the subject for everyone else. Gateways that
 * do not send it fall back to the signed-in identity's own email, then the
 * subject. Runs those gateways recorded may store the submitter's token email
 * as the owner, so the signed-in identity's email also counts as theirs.
 * Missing owner shows "Unknown".
 */
export function ownerLabel(
  subject: unknown,
  identity?: { subject?: string; email?: string } | null,
  label?: unknown,
): string {
  const resolved = typeof label === "string" ? label.trim() : "";
  if (resolved) return resolved;
  const owner = typeof subject === "string" ? subject.trim() : "";
  if (!owner) return "Unknown";
  const email = identity?.email?.trim() ?? "";
  const mine =
    identity?.subject === owner ||
    (email !== "" && email.toLowerCase() === owner.toLowerCase());
  return mine && email ? email : owner;
}
const unfinished = (run?: RecordData) =>
  ["queued", "running"].includes(run?.status);
/** Refusals and missing runs are final; anything else may pass. */
const passing = (status?: number) => !status || status === 429 || status >= 500;
/** How long a run may wait for its first step before the page says why. */
const SLOW_START_MS = 60_000;
/** What to tell someone whose run is queued and has not started for a while. */
export function slowStart(run: RecordData, now = Date.now()): string {
  const waited = now - new Date(run.created_at).getTime();
  if (run.status !== "queued" || !(waited >= SLOW_START_MS)) return "";
  const minutes = Math.floor(waited / 60_000);
  const time =
    minutes >= 120
      ? `${Math.floor(minutes / 60)} hours`
      : `${minutes} ${minutes === 1 ? "minute" : "minutes"}`;
  const since = `No step has started in ${time}.`;
  return run.engine_run_id
    ? `${since} The pipeline engine has this run, but the pipeline runner has not reported a step. Check that the runner is running and can sign in to the gateway (KIONGA_TOKEN), or cancel the run.`
    : `${since} The run may be waiting for free capacity. Check the pipeline engine, or cancel the run.`;
}
export function Pipelines({
  identity,
  project,
  resource,
  onNavigate,
}: OperationsProps) {
  const runs = useResource("/api/v1/pipelines/runs"),
    definitions = useResource("/api/v1/pipelines/definitions"),
    projects = useResource("/api/v1/project-options");
  const projectName = projectNames(projects.data);
  const [runConfig, setRunConfig] = useState<RecordData | null>(null),
    [definition, setDefinition] = useState<RecordData | null>(null),
    [revision, setRevision] = useState<unknown>(),
    [step, setStep] = useState("");
  const run = useResource<RecordData>(
    resource ? `/api/v1/pipelines/runs/${encode(resource)}` : null,
  );
  const revisions = useResource(
    definition
      ? `/api/v1/pipelines/definitions/${encode(definition.id)}/revisions`
      : null,
  );
  useEffect(() => {
    setStep("");
  }, [resource]);
  // The last known state stays on screen while it refreshes, but never for
  // another run or after access to this one was refused.
  const shown =
    run.data?.id === resource && (!run.error || passing(run.status))
      ? run.data
      : undefined;
  // One failed refresh must not end the refreshing, so this follows every
  // completed request, not only the ones that brought new data.
  useEffect(() => {
    if (run.loading || !shown || !unfinished(shown)) return;
    const timer = setTimeout(run.reload, run.error ? 5000 : 2000);
    return () => clearTimeout(timer);
  }, [run.loading, run.answers, shown]);
  const listed =
    !runs.error || passing(runs.status) ? runs.data : undefined;
  useEffect(() => {
    if (runs.loading || !items(listed).some(unfinished)) return;
    const timer = setTimeout(runs.reload, 10000);
    return () => clearTimeout(timer);
  }, [runs.loading, runs.answers, listed]);
  const activeDefinition = items(definitions.data).find(
    (item) => item.id === run.data?.definition_id,
  );
  function resumeFromNode() {
    if (!run.data || !step) return;
    const nodes = run.data.steps || [],
      descendants = new Set([step]);
    for (let pass = 0; pass < nodes.length; pass++)
      for (const node of nodes)
        if (
          (node.depends_on || []).some((name: string) => descendants.has(name))
        )
          descendants.add(node.name);
    setRunConfig({
      definition_id: run.data.definition_id,
      project_id: run.data.project_id,
      rerun_from: run.data.id,
      parameters: run.data.parameters,
      selected_nodes: [...descendants],
    });
    onNavigate("pipelines", "");
  }
  // The run or flow whose dialog is open. Its messages go when it closes.
  const subject = `${resource}|${definition?.id || ""}`;
  const action = useAction(() => {
    runs.reload();
    definitions.reload();
    revisions.reload();
    run.reload();
  }, subject);
  const read = (path: string, place: string) =>
    void action.read(
      () => request(`/api/v1/pipelines/definitions/${path}`),
      place,
      setRevision,
    );
  // The document below a flow is a part of that flow, so both close together.
  function closeDefinition() {
    setDefinition(null);
    setRevision(undefined);
  }
  return (
    <>
      {action.feedback}
      <header className="page-header">
        <p>Reusable flows, execution history and schedules.</p>
        <div className="button-row">
          {has(identity, "langflow") && (
            <button onClick={() => onNavigate("langflow", "datasets")}>Project datasets</button>
          )}
          <button
            disabled={!can(identity, "pipelines_write")}
            onClick={() => onNavigate("pipeline-editor")}
          >
            Define flow
          </button>
          <button
            className="primary"
            disabled={!can(identity, "pipelines_write")}
            onClick={() => setRunConfig({ project_id: project })}
          >
            Run pipeline
          </button>
        </div>
      </header>
      <section className="panel">
        <h2>Flow definitions</h2>
        <State {...definitions} retry={definitions.reload}>
          <Table
            rows={scoped(items(definitions.data), project)}
            columns={[
              { key: "name", label: "Flow" },
              {
                key: "execution_mode",
                label: "Execution",
                render: (row) => engineLabel(row.execution_mode),
              },
              { key: "version", label: "Version" },
              {
                key: "jobs",
                label: "Jobs",
                render: (row) => (row.jobs || row.nodes || []).length,
              },
              {
                key: "triggers",
                label: "Schedule",
                render: (row) =>
                  (row.triggers || [])
                    .filter(
                      (trigger: RecordData) => trigger.type === "schedule",
                    )
                    .map((trigger: RecordData, index: number) => (
                      <p key={index}>
                        {trigger.paused ? "Paused" : "Active"}{" "}
                        <code>{trigger.cron}</code> {trigger.timezone || "UTC"}
                        <small>{trigger.paused ? "No runs while paused" : `Next ${date(trigger.next_run_at)}`}</small>
                      </p>
                    )),
              },
            ]}
            actions={(row) => (
              <>
                <button onClick={() => setDefinition(row)}>Details</button>
                <button
                  disabled={!can(identity, "pipelines_write")}
                  onClick={() => onNavigate("pipeline-editor", row.id)}
                >
                  Edit
                </button>
                <button
                  disabled={!can(identity, "pipelines_write")}
                  onClick={() =>
                    setRunConfig({
                      definition_id: row.id,
                      project_id: row.project_id,
                    })
                  }
                >
                  Run
                </button>
              </>
            )}
          />
        </State>
      </section>
      <section className="panel">
        <h2>Run history</h2>
        <State
          loading={runs.loading && !listed}
          error={listed ? "" : runs.error}
          retry={runs.reload}
        >
          <Table
            rows={scoped(items(listed), project)}
            columns={[
              { key: "name", label: "Run", render: (row) => <span className="run-name">{row.name}</span> },
              {
                key: "project_id",
                label: "Project",
                render: (row) => projectName(row.project_id) || "—",
              },
              {
                key: "trigger",
                label: "Trigger",
                render: (row) => triggerLabel(row.trigger),
              },
              {
                key: "status",
                label: "Status",
                render: (row) =>
                  isSampleRun(row) ? "Sample" : <Status value={row.status} />,
              },
              {
                key: "progress",
                label: "Progress",
                render: (row) => isSampleRun(row) ? "" : (
                  <>
                    <progress
                      max={100}
                      value={Number(row.progress) || 0}
                      aria-label={`${row.name} progress`}
                    />
                    {Number(row.progress) || 0}%
                  </>
                ),
              },
              {
                key: "created_at",
                label: "Started",
                render: (row) => date(row.created_at),
              },
            ]}
            actions={(row) => (
              <button onClick={() => onNavigate("pipelines", row.id)}>
                Open run
              </button>
            )}
          />
        </State>
      </section>
      {resource && (
        <Modal
          title={shown?.name || "Pipeline run"}
          onClose={() => onNavigate("pipelines", "")}
        >
          <State
            loading={run.loading && !shown}
            error={shown ? "" : run.error}
            retry={run.reload}
          >
            {shown && (
              <>
                {isSampleRun(shown) && (
                  <p role="note">
                    This is a sample record that shows what a run looks like.
                    Nothing was executed and no model was trained.
                  </p>
                )}
                {run.error && (
                  <p role="status" className="feedback">
                    Could not refresh this run: {run.error} Showing its last
                    known state.
                  </p>
                )}
                {slowStart(shown) && (
                  <p role="status" className="feedback">
                    {slowStart(shown)}
                  </p>
                )}
                {shown.end_reason && (
                  <p
                    className={
                      shown.status === "failed" ? "feedback error" : "feedback"
                    }
                  >
                    {shown.end_reason}
                  </p>
                )}
                <Facts
                  value={{
                    status: isSampleRun(shown) ? undefined : shown.status,
                    run_id: shown.id,
                    project: projectName(shown.project_id),
                    owner: ownerLabel(
                      shown.owner_subject,
                      identity,
                      shown.owner_label,
                    ),
                    trigger: triggerLabel(shown.trigger),
                    engine_run_id: shown.engine_run_id,
                    execution: engineLabel(shown.execution_mode),
                    progress: isSampleRun(shown) ? undefined : shown.progress,
                    ended: unfinished(shown)
                      ? "Not ended yet"
                      : date(shown.ended_at),
                    provenance: shown.provenance,
                  }}
                />
                <h3>Execution graph</h3>
                <ExecutionGraph
                  jobs={runSteps(shown)}
                  selected={step}
                  onSelect={setStep}
                />
                <Table
                  rows={runSteps(shown)}
                  columns={[
                    { key: "name", label: "Node" },
                    {
                      key: "status",
                      label: "Status",
                      render: (row) => <Status value={row.status} />,
                    },
                    { key: "depends_on", label: "Dependencies" },
                    { key: "attempt", label: "Attempt" },
                    {
                      key: "started_at",
                      label: "Started",
                      render: (row) => stepTime(row, "started_at"),
                    },
                    {
                      key: "ended_at",
                      label: "Ended",
                      render: (row) => stepTime(row, "ended_at"),
                    },
                  ]}
                  actions={(row) => (
                    <button onClick={() => setStep(row.name)}>
                      Inspect node
                    </button>
                  )}
                />
                {step ? (
                  <section
                    className="pipeline-node-inspector"
                    aria-label="Selected pipeline node"
                  >
                    <header className="page-header">
                      <h3>{step}</h3>
                      <button onClick={() => setStep("")}>
                        Show all run logs
                      </button>
                    </header>
                    <Facts
                      value={
                        runSteps(shown).find(
                          (item: RecordData) => item.name === step,
                        ) || {}
                      }
                    />
                    {can(identity, "pipelines_write") &&
                      shown.definition_id &&
                      ["failed", "cancelled"].includes(shown.status) && (
                        <div className="stack">
                          <p>
                            Resume with recorded successful outputs from this
                            run. The selected node and its downstream nodes are
                            included; required ancestors are resolved by
                            preflight.
                          </p>
                          <button
                            disabled={
                              !activeDefinition?.overridable?.nodes ||
                              action.busy
                            }
                            onClick={resumeFromNode}
                          >
                            {(shown.steps || []).find(
                              (item: RecordData) => item.name === step,
                            )?.status === "succeeded"
                              ? "Resume after"
                              : "Resume from"}{" "}
                            {step}
                          </button>
                          {!activeDefinition?.overridable?.nodes && (
                            <small>
                              This flow locks node selection. Enable node
                              overrides in the definition before resuming a
                              subset.
                            </small>
                          )}
                        </div>
                      )}
                    <h4>Node logs</h4>
                    <Logs
                      project={shown.project_id}
                      run={shown.id}
                      node={step}
                      refresh={shown}
                    />
                  </section>
                ) : (
                  <section className="pipeline-node-inspector">
                    <h3>Run logs</h3>
                    <p>
                      Select a graph node for its details and filtered logs.
                    </p>
                    <Logs
                      project={shown.project_id}
                      run={shown.id}
                      refresh={shown}
                    />
                  </section>
                )}
                <div className="button-row">
                  {can(identity, "pipelines_write") && (
                    <>
                      {["queued", "running"].includes(shown.status) && (
                        <button
                          className="danger"
                          disabled={action.busy}
                          onClick={() => {
                            if (
                              window.confirm(
                                "Stop running jobs and cancel this run?",
                              )
                            )
                              void action
                                .run(
                                  () =>
                                    request(
                                      `/api/v1/pipelines/runs/${encode(resource)}/cancel`,
                                      { method: "POST", body: {} },
                                    ),
                                  "Cancellation requested.",
                                  "run",
                                )
                                .catch(() => {});
                          }}
                        >
                          Cancel run
                        </button>
                      )}
                      {/* Another try next to a run that still waits or works would do the work twice. */}
                      {!["queued", "running"].includes(shown.status) && (
                        <button
                          disabled={action.busy}
                          onClick={() =>
                            void action
                              .run(
                                () =>
                                  request(
                                    `/api/v1/pipelines/runs/${encode(resource)}/retry`,
                                    { method: "POST", body: {} },
                                  ),
                                "Retry submitted.",
                                "run",
                              )
                              .catch(() => {})
                          }
                        >
                          Retry whole run
                        </button>
                      )}
                      {["failed", "cancelled"].includes(shown.status) &&
                        shown.definition_id && (
                          <button
                            onClick={() => {
                              setRunConfig({
                                definition_id: shown.definition_id,
                                project_id: shown.project_id,
                                rerun_from: shown.id,
                                parameters: shown.parameters,
                              });
                              onNavigate("pipelines", "");
                            }}
                          >
                            Rerun from failure
                          </button>
                        )}
                    </>
                  )}
                </div>
                {action.feedbackAt("run")}
              </>
            )}
          </State>
        </Modal>
      )}
      {definition && (
        <Modal
          title={definition.name}
          onClose={closeDefinition}
        >
          <Facts
            value={{
              id: definition.id,
              project: projectName(definition.project_id),
              version: definition.version,
              execution: engineLabel(definition.execution_mode),
            }}
          />
          <h3>Jobs</h3>
          <ExecutionGraph
            jobs={definition.jobs || []}
            // Read like the other documents, so an answer that was asked for before
            // this choice does not replace it.
            onSelect={(name) =>
              void action.read(
                async () =>
                  (definition.jobs || []).find(
                    (job: RecordData) => job.name === name,
                  ),
                "job",
                setRevision,
              )
            }
          />
          <Table
            rows={definition.jobs || []}
            columns={[
              { key: "name", label: "Job" },
              { key: "kind", label: "Kind" },
              {
                key: "image",
                label: "Image / function",
                render: (row) => row.image || row.function,
              },
              { key: "depends_on", label: "Depends on" },
            ]}
          />
          <h3>Schedule</h3>
          {(definition.triggers || []).map(
            (trigger: RecordData, index: number) =>
              trigger.type === "schedule" && (
                <Fragment key={index}>
                <Facts
                  value={{
                    schedule: <code>{trigger.cron}</code>,
                    time_zone: trigger.timezone || "UTC",
                    status: trigger.paused ? "paused" : "active",
                    next_run: trigger.paused ? "None while paused" : date(trigger.next_run_at),
                  }}
                />
                <div className="button-row">
                  <button
                    disabled={!can(identity, "pipelines_write") || action.busy}
                    onClick={() =>
                      void action
                        .run(
                          () =>
                            request<RecordData>(
                              `/api/v1/pipelines/definitions/${encode(definition.id)}/triggers/${index}/${trigger.paused ? "resume" : "pause"}`,
                              { method: "POST", body: {} },
                            ),
                          "Schedule updated.",
                          `schedule:${index}`,
                          setDefinition,
                        )
                        .catch(() => {})
                    }
                  >
                    {trigger.paused ? "Resume" : "Pause"}
                  </button>
                </div>
                {action.feedbackAt(`schedule:${index}`)}
                </Fragment>
              ),
          )}
          <h3>Revision history</h3>
          <State {...revisions} retry={revisions.reload}>
            <Table
              rows={items(revisions.data)}
              note={({ revision }) => action.feedbackAt(`revision:${revision}`)}
              columns={[
                { key: "revision", label: "Revision" },
                { key: "message", label: "Message" },
                { key: "author", label: "Author" },
                {
                  key: "created_at",
                  label: "Saved",
                  render: (row) => date(row.created_at),
                },
              ]}
              actions={(row) => (
                <>
                  <button
                    disabled={action.busy}
                    onClick={() =>
                      read(
                        `${encode(definition.id)}/revisions/${row.revision}`,
                        `revision:${row.revision}`,
                      )
                    }
                  >
                    View revision
                  </button>
                  <button
                    disabled={!can(identity, "pipelines_write") || action.busy}
                    onClick={() => {
                      if (
                        window.confirm(
                          `Restore revision ${row.revision} as a new revision?`,
                        )
                      )
                        void action
                          .run(
                            () =>
                              request(
                                `/api/v1/pipelines/definitions/${encode(definition.id)}/revisions/${row.revision}/rollback`,
                                { method: "POST", body: {} },
                              ),
                            "Revision restored.",
                            `revision:${row.revision}`,
                            closeDefinition,
                          )
                          .catch(() => {});
                    }}
                  >
                    Restore revision
                  </button>
                </>
              )}
            />
          </State>
          {revision !== undefined && (
            <>
              {typeof (revision as RecordData)?.yaml === "string" ? (
                <div className="stack">
                  <DownloadButton
                    filename={`${definition.name}.kionga.yaml`}
                    content={(revision as RecordData).yaml}
                    language="yaml"
                  >
                    Download YAML
                  </DownloadButton>
                  <CodeBlock
                    language="yaml"
                    filename={`${definition.name}.kionga.yaml`}
                  >
                    {(revision as RecordData).yaml}
                  </CodeBlock>
                </div>
              ) : (
                <Detail value={revision} />
              )}
            </>
          )}
          <button
            onClick={() => read(`${encode(definition.id)}/yaml`, "yaml")}
          >
            View YAML
          </button>
          {action.feedbackAt("yaml")}
        </Modal>
      )}
      {runConfig && (
        <RunConfiguration
          initial={runConfig}
          definitions={items(definitions.data)}
          projects={items(projects.data)}
          onClose={() => setRunConfig(null)}
          onSubmitted={runs.reload}
          onSaved={(id) => {
            setRunConfig(null);
            onNavigate("pipelines", id);
          }}
        />
      )}
    </>
  );
}

function RunConfiguration({
  initial,
  definitions,
  projects,
  onClose,
  onSubmitted,
  onSaved,
}: {
  initial: RecordData;
  definitions: RecordData[];
  projects: RecordData[];
  onClose: () => void;
  onSubmitted: () => void;
  /** Opens the new run. It is not called once the person has left the dialog. */
  onSaved: (id: string) => void;
}) {
  const [values, setValues] = useState({
      project_id: initial.project_id || "",
      name: "",
      definition_id: initial.definition_id || "",
      parameters: JSON.stringify(initial.parameters || {}),
      overrides: "{}",
    }),
    [checked, setChecked] = useState<RecordData | null>(null),
    [checkedKey, setCheckedKey] = useState(""),
    [busy, setBusy] = useState(false);
  const definition = definitions.find(
    (item) => item.id === values.definition_id,
  );
  // What the flow does not allow to change is said once, not field by field.
  const allowed = definition?.overridable || {},
    names = Object.keys(definition?.parameters || {}),
    fixedParameters =
      names.length > 0 && !names.some((name) => allowed.parameters?.includes(name)),
    fixedNodes =
      !allowed.nodes && !allowed.resources && !allowed.retries && !allowed.timeout &&
      !(allowed.image && definition?.jobs?.some((job: RecordData) => job.kind === "container")),
    fixedFields = [
      !allowed.image && "the image",
      !allowed.resources && "CPU and memory",
      !allowed.retries && "the retries",
      !allowed.timeout && "the timeout",
    ].filter(Boolean),
    /** Whether one run can change anything of this node. */
    changeable = (job: RecordData) =>
      allowed.nodes || allowed.resources || allowed.retries || allowed.timeout ||
      (allowed.image && job.kind === "container");
  const [parameters, setParameters] = useState<RecordData>({}),
    [nodes, setNodes] = useState<RecordData>({}),
    [selected, setSelected] = useState<string[]>([]),
    [parallelism, setParallelism] = useState("");
  useEffect(() => {
    // Results are reused only with the parameters that they were made with.
    const earlier = Object.entries(
      (definition?.id === initial.definition_id && initial.parameters) || {},
    ).filter(
      ([name, value]) =>
        definition?.overridable?.parameters?.includes(name) &&
        JSON.stringify(value) !== JSON.stringify(definition.parameters?.[name]),
    );
    setParameters(
      Object.fromEntries(
        earlier.map(([name, value]) => [
          name,
          typeof value === "string" && value.trim() && loose(value) === value
            ? value
            : JSON.stringify(value),
        ]),
      ),
    );
    setNodes({});
    setSelected(
      initial.selected_nodes ||
        (definition?.jobs || []).map((job: RecordData) => job.name),
    );
    setChecked(null);
    setCheckedKey("");
    if (definition)
      setValues((old) => ({ ...old, project_id: definition.project_id }));
  }, [definition?.id]);
  const loose = (value: string) => {
    try {
      return JSON.parse(value);
    } catch {
      return value;
    }
  };
  function body() {
    const data: RecordData = {
      project_id: values.project_id,
      name: values.name.trim(),
    };
    if (values.definition_id) data.definition_id = values.definition_id;
    // The built-in pipeline discards parameters and refuses overrides.
    if (!values.definition_id) return data;
    if (!Object.keys(definition?.parameters || {}).length)
      data.parameters = JSON.parse(values.parameters || "{}");
    const overrides: RecordData = { ...JSON.parse(values.overrides || "{}") };
    if (Object.keys(parameters).length)
      overrides.parameters = Object.fromEntries(
        Object.entries(parameters)
          .filter(([, value]) => String(value).trim())
          .map(([key, value]) => [key, loose(String(value))]),
      );
    if (Object.keys(nodes).length)
      overrides.nodes = Object.fromEntries(
        Object.entries(nodes).map(([name, node]) => {
          const { cpu, memory, ...rest } = node;
          const cleaned = Object.fromEntries(
            Object.entries(rest)
              .filter(([, value]) => String(value).trim())
              .map(([key, value]) => [
                key,
                ["retries", "timeout_seconds"].includes(key)
                  ? Number(value)
                  : value,
              ]),
          );
          if (cpu || memory)
            cleaned.resources = {
              ...(cpu ? { cpu } : {}),
              ...(memory ? { memory } : {}),
            };
          return [name, cleaned];
        }),
      );
    if (
      definition?.overridable?.nodes &&
      selected.length !== definition.jobs.length
    )
      overrides.selected_nodes = selected;
    if (parallelism) overrides.max_parallelism = Number(parallelism);
    if (initial.rerun_from) overrides.rerun_from_run_id = initial.rerun_from;
    if (Object.keys(overrides).length) data.overrides = overrides;
    return data;
  }
  async function check() {
    const payload = body();
    const result = await request<RecordData>("/api/v1/pipelines/preflight", {
      method: "POST",
      body: payload,
    });
    setChecked(result);
    setCheckedKey(result.allowed ? JSON.stringify(payload) : "");
    return result;
  }
  useHeldFocus(busy);
  const notes = usePlacedFeedback(),
    onScreen = useOnScreen();
  async function submit(event: FormEvent) {
    event.preventDefault();
    notes.clear();
    setBusy(true);
    try {
      const payload = body();
      if (checkedKey !== JSON.stringify(payload)) {
        const result = await check();
        if (!result.allowed) return;
      }
      const run = await request<RecordData>("/api/v1/pipelines/submit", {
        method: "POST",
        body: payload,
      });
      onSubmitted();
      if (onScreen.current) onSaved(run.id);
    } catch (failure) {
      notes.fail("", failure);
    } finally {
      setBusy(false);
    }
  }
  const changed = () => {
    setChecked(null);
    setCheckedKey("");
  };
  return (
    <Modal title="Run pipeline" onClose={onClose}>
      <form className="stack" onSubmit={submit} onChange={changed} aria-busy={busy}>
        <FormLock busy={busy}>
        <div className="form-grid">
          <label>
            Project
            <Select
              required
              value={values.project_id}
              disabled={!!definition}
              onChange={(event) =>
                setValues({ ...values, project_id: event.target.value })
              }
            >
              <option value="">Choose project</option>
              {projects.map((project) => (
                <option key={project.id} value={project.id}>
                  {project.name}
                </option>
              ))}
            </Select>
          </label>
          <label>
            Run name
            <input
              required
              value={values.name}
              onChange={(event) =>
                setValues({ ...values, name: event.target.value })
              }
            />
          </label>
          <label>
            Flow definition
            <Select
              value={values.definition_id}
              disabled={!!initial.rerun_from}
              onChange={(event) =>
                setValues({ ...values, definition_id: event.target.value })
              }
            >
              <option value="">Built-in training pipeline (sample data)</option>
              {definitions.map((item) => (
                <option key={item.id} value={item.id}>
                  {item.name} v{item.version}
                </option>
              ))}
            </Select>
          </label>
        </div>
        {initial.rerun_from && (
          <p>
            Reuse succeeded nodes from {initial.rerun_from}; run failed and
            downstream nodes again. A rerun keeps its flow.
          </p>
        )}
        {!values.definition_id ? (
          <p role="note">
            This pipeline trains on sample data that it generates. It does not
            read your project datasets and has no settings. To train on your own
            data, close this dialog and select Define flow.
          </p>
        ) : fixedParameters ? (
          <section>
            <h3>Parameters</h3>
            <p>
              This flow runs with its own parameters:{" "}
              {Object.entries(definition!.parameters)
                .map(([name, value]) => `${name} = ${JSON.stringify(value)}`)
                .join(", ")}
              . They cannot be changed for one run.
            </p>
          </section>
        ) : definition && Object.keys(definition.parameters || {}).length ? (
          <section>
            <h3>Parameters</h3>
            {Object.entries(definition.parameters).map(([name, value]) => (
              <label key={name}>
                {name} <small>Default: {JSON.stringify(value)}</small>
                <input
                  disabled={!definition.overridable?.parameters?.includes(name)}
                  value={parameters[name] || ""}
                  placeholder={JSON.stringify(value)}
                  onChange={(event) =>
                    setParameters({ ...parameters, [name]: event.target.value })
                  }
                />
                {!definition.overridable?.parameters?.includes(name) && (
                  <small>Not overridable in this flow.</small>
                )}
              </label>
            ))}
          </section>
        ) : (
          <div className="field">
            <span className="field-caption">Parameters JSON</span>
            <CodeEditor
              language="json"
              label="Parameters JSON"
              rows={4}
              value={values.parameters}
              onChange={(event) =>
                setValues({ ...values, parameters: event.target.value })
              }
            />
          </div>
        )}
        {definition && (
          <section>
            <h3>Node overrides</h3>
            {fixedNodes && (
              <p>This flow does not allow changes to its nodes for one run.</p>
            )}
            {!fixedNodes && fixedFields.length > 0 && (
              <p>
                For its nodes this flow sets: {fixedFields.join(", ")}. That cannot be changed for one run.
              </p>
            )}
            {(definition.jobs || []).filter(changeable).map((job: RecordData) => (
              <fieldset key={job.name}>
                <legend>{job.name}</legend>
                {definition.overridable?.nodes && (
                  <label>
                    <input
                      type="checkbox"
                      checked={selected.includes(job.name)}
                      onChange={(event) =>
                        setSelected(
                          event.target.checked
                            ? [...selected, job.name]
                            : selected.filter((name) => name !== job.name),
                        )
                      }
                    />
                    Run {job.name}
                  </label>
                )}
                <div className="form-grid">
                  {[
                    [
                      "image",
                      "Image digest",
                      definition.overridable?.image && job.kind === "container",
                    ],
                    ["cpu", "CPU", definition.overridable?.resources],
                    ["memory", "Memory", definition.overridable?.resources],
                    ["retries", "Retries", definition.overridable?.retries],
                    [
                      "timeout_seconds",
                      "Timeout seconds",
                      definition.overridable?.timeout,
                    ],
                  ].filter(([, , allowed]) => allowed).map(([field, label]) => (
                    <label key={String(field)}>
                      {String(label)}
                      <input
                        value={nodes[job.name]?.[String(field)] || ""}
                        placeholder={String(
                          job[String(field)] ||
                            job.resources?.[String(field)] ||
                            "Definition default",
                        )}
                        onChange={(event) =>
                          setNodes({
                            ...nodes,
                            [job.name]: {
                              ...nodes[job.name],
                              [String(field)]: event.target.value,
                            },
                          })
                        }
                      />
                    </label>
                  ))}
                </div>
              </fieldset>
            ))}
            {definition.overridable?.parallelism && (
              <label>
                Maximum parallelism
                <input
                  type="number"
                  min={1}
                  value={parallelism}
                  onChange={(event) => setParallelism(event.target.value)}
                />
              </label>
            )}
          </section>
        )}
        {values.definition_id && !(definition && fixedNodes && !allowed.parallelism && !allowed.parameters?.length) && <details>
          <summary>Additional permitted overrides</summary>
          <div className="field">
            <span className="field-caption">Overrides JSON</span>
            <CodeEditor
              language="json"
              label="Overrides JSON"
              value={values.overrides}
              rows={5}
              onChange={(event) =>
                setValues({ ...values, overrides: event.target.value })
              }
            />
          </div>
          <p>
            The server enforces override permissions during preflight and
            submission.
          </p>
        </details>}
        </FormLock>
        {notes.at("")}
        {checked && (
          <>
            <ul>
              {(checked.checks || []).map(
                (check: RecordData, index: number) => (
                  <li key={index}>
                    <Status value={check.status} />{" "}
                    {check.node && <strong>{check.node}: </strong>}
                    {check.message}
                  </li>
                ),
              )}
            </ul>
            {!!checked.fields?.length && (
              <section aria-label="Effective run fields">
                <h3>Effective run configuration</h3>
                <Table
                  rows={checked.fields}
                  columns={[
                    { key: "field", label: "Field" },
                    { key: "default", label: "Default" },
                    { key: "effective", label: "Effective value" },
                    {
                      key: "overridden",
                      label: "Overridden",
                      render: (field) => (field.overridden ? "Yes" : "No"),
                    },
                    {
                      key: "locked",
                      label: "Permission",
                      render: (field) => (field.locked ? "Locked" : "Editable"),
                    },
                    { key: "reason", label: "Reason" },
                  ]}
                />
              </section>
            )}
            {checked.policy_decision && (
              <p>
                Policy decision: <code>{checked.policy_decision}</code>
              </p>
            )}
            {checked.reused_nodes?.length > 0 && (
              <p>Reusing {checked.reused_nodes.join(", ")}</p>
            )}
          </>
        )}
        <div className="button-row">
          <button
            type="button"
            disabled={busy}
            onClick={() => {
              notes.clear();
              setBusy(true);
              void check()
                .catch((failure) => {
                  // A check changes nothing, so it is silent once the dialog is closed.
                  if (onScreen.current) notes.fail("", failure);
                })
                .finally(() => setBusy(false));
            }}
          >
            Check run
          </button>
          <button
            type="submit"
            className="primary"
            disabled={busy || !checked?.allowed || !checkedKey}
          >
            {busy ? "Working…" : "Submit run"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
