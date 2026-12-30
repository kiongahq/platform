"use client";
import { opensWorkspace } from "@/lib/types";
import { useQuery } from "@/hooks/useQuery";
import { runsApi } from "@/features/teams/api";
import type { List, TeamRun } from "@/features/teams/types";
import {CodeBlock} from "@/components/ui/CodeBlock";
import { useEffect, useRef, useState } from "react";
import { request } from "@/lib/api";
import { isSampleRun } from "./Pipelines";
import { shortRevision, valueLabel } from "@/lib/labels";
import { builtImagesHelp, useBuiltImages } from "./built-images";
import {
  can,
  date,
  Detail,
  encode,
  Facts,
  Form,
  has,
  items,
  Modal,
  option,
  projectField,
  scoped,
  State,
  Status,
  Table,
  useAction,
  useResource,
  type OperationsProps,
  type RecordData,
} from "./shared";

export function Overview({ identity, project, onNavigate, healthLabel }: OperationsProps) {
  const query = useResource(
    `/api/v1/dashboard${project ? `?project_id=${encode(project)}` : ""}`,
  );
  const data = query.data;
  const showTeams = has(identity, "agents");
  const runs = useQuery<List<TeamRun>>(showTeams ? runsApi.listPath() : null);
  const recent = (runs.data?.items || []).filter(row => !project || row.project_id === project)
    .sort((a,b) => Date.parse(b.created_at || "") - Date.parse(a.created_at || "")).slice(0,5);
  return (
    <State {...query} retry={query.reload}>
      {(["unhealthy", "inactive"].includes(data?.pipeline_status) || data?.missing_connections?.includes("Pipeline Engine")) && <section className="panel" style={{marginBottom:"1rem"}} aria-label="Training prerequisites">
        <h2>Pipeline training needs setup</h2>
        <p>{can(identity, "connections_write") ? "Connect Prefect or Kubernetes before starting a training pipeline." : "Pipeline training is not available yet. Ask an administrator to connect an engine."} Agent trials and checked plans use a separate runner.</p>
        {can(identity, "connections_write") && <>
          {data.pipeline_status === "unhealthy" && <p>The pipeline engine has not passed a check. Test its connection again on Platform. On Kubernetes, also check that the gateway can reach the cluster.</p>}
          {data.pipeline_status === "inactive" && <p>The pipeline connection passed its check but is not in use. On Platform, select Use for new operations on the Prefect connection.</p>}
          {!!data.missing_connections?.length && <p>Missing platform connections · {data.missing_connections.join(", ")}</p>}
          <button onClick={() => onNavigate("platform")}>Review connections</button>
        </>}
      </section>}
      <div className="stat-row">
        {[
          ["Projects", data?.projects, "projects"],
          ["Active pipeline runs", data?.active_runs, "pipelines"],
          [
            "System health",
            healthLabel ?? "Unavailable",
            "platform",
          ],
        ].filter(([, , view]) => view !== "platform" || has(identity, "platform")).map(([label, value, view]) => (
          <button
            key={label}
            className="stat"
            onClick={() => onNavigate(String(view))}
          >
            <span>{label}</span>
            <strong>{value ?? "—"}</strong>
          </button>
        ))}
      </div>
      {showTeams && <section className="panel">
        <header className="page-header">
          <h2>Recent team runs</h2>
          <div className="heading-actions">
            {can(identity, "agents_write") && (
              <button onClick={() => onNavigate("agent-definitions", "start")}>Create an agent</button>
            )}
            <button onClick={() => onNavigate("team-runs")}>View team runs</button>
          </div>
        </header>
        <State {...runs} retry={runs.reload}>
          <Table rows={recent} columns={[
            {key:"team_id", label:"Team", render: row => row.snapshot?.team?.name || row.team_id},
            {key:"status", label:"Status", render: row => <Status value={row.status}/>},
            {key:"created_at", label:"Started", render: row => date(row.created_at)}
          ]} actions={row => <button onClick={() => onNavigate("team-runs",row.id)}>Open team run</button>}/>
        </State>
      </section>}
      <section className="panel">
        <header className="page-header">
          <h2>Recent pipeline runs</h2>
          <button onClick={() => onNavigate("pipelines")}>
            View pipelines
          </button>
        </header>
        <Table
          rows={data?.recent_runs || []}
          columns={[
            { key: "name", label: "Run" },
            {
              key: "status",
              label: "Status",
              render: (row) =>
                isSampleRun(row) ? "Sample" : <Status value={row.status} />,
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
      </section>
    </State>
  );
}

// The function triggers the console offers. The gateway's function list
// reports which ones this install runs ("triggers"); the others stay in the
// list, disabled, so nobody configures a trigger that never fires. A gateway
// that reports nothing gets the two every runtime has.
const FUNCTION_TRIGGERS = ["http", "async", "cron", "kafka"];
const ALWAYS_AVAILABLE_TRIGGERS = ["http", "async"];
function availableTriggers(data: any): string[] {
  return Array.isArray(data?.triggers)
    ? data.triggers.filter((value: unknown) => typeof value === "string")
    : ALWAYS_AVAILABLE_TRIGGERS;
}
export function functionTriggerOptions(data: any) {
  const available = availableTriggers(data);
  return FUNCTION_TRIGGERS.map((value) =>
    available.includes(value)
      ? option(value)
      : {
          value,
          label: `${value} (not available on this install)`,
          disabled: true,
        },
  );
}
export function functionTriggerHelp(data: any): string | undefined {
  const missing = FUNCTION_TRIGGERS.filter(
    (value) => !availableTriggers(data).includes(value),
  );
  if (!missing.length) return undefined;
  return data?.runtime === "kubernetes" && missing.join() === "kafka"
    ? "Kafka triggers are not available on Kubernetes: nothing consumes topics there."
    : `Not available on this install: ${missing.join(", ")}.`;
}

export function Functions({ identity, project, onNavigate }: OperationsProps) {
  const query = useResource("/api/v1/functions"),
    projects = useResource("/api/v1/project-options");
  const [deploy, setDeploy] = useState(false),
    [formProject, setFormProject] = useState(project),
    [invoke, setInvoke] = useState<RecordData | null>(null);
  const images = useBuiltImages(identity, deploy ? formProject : "");
  const action = useAction(query.reload);
  const rows = scoped(items(query.data), project);
  return (
    <>
      <header className="page-header">
        <p>
          {query.data?.runtime === "kubernetes"
            ? "OCI functions on Kubernetes, scaled to zero when idle and woken by the first request."
            : "OCI functions deployed through faasd (OpenFaaS API)."}
        </p>
        <button
          className="primary"
          disabled={
            !can(identity, "functions_write") || !query.data?.configured
          }
          onClick={() => setDeploy(true)}
        >
          Deploy function
        </button>
      </header>
      {action.feedback}
      <State {...query} retry={query.reload}>
        <Facts
          value={{
            runtime:
              query.data?.runtime === "kubernetes" ? (
                "Kubernetes"
              ) : (
                <Status value={query.data?.configured ? "connected" : "not_configured"} />
              ),
          }}
        />
        {query.data?.configured === false && (
          can(identity, "connections_write") ? (
            <>
              <p>
                To deploy functions, add an OpenFaaS connection, test it, then
                select Use for new operations.
              </p>
              <div className="button-row">
                <button onClick={() => onNavigate("platform")}>Connect OpenFaaS</button>
              </div>
            </>
          ) : (
            <p>Functions cannot be deployed yet. Ask an administrator to connect OpenFaaS.</p>
          )
        )}
        <Table
          rows={rows}
          note={(row) => action.feedbackAt(row.name)}
          columns={[
            { key: "name", label: "Function" },
            { key: "image", label: "Image" },
            {
              key: "status",
              label: "Status",
              render: (row) => <Status value={row.status} />,
            },
            { key: "replicas", label: "Replicas" },
            {
              key: "message",
              label: "Detail",
              render: (row) => row.message || "—",
            },
            {
              key: "annotations",
              label: "Trigger",
              render: (row) =>
                row.annotations?.schedule
                  ? `Cron ${row.annotations.schedule}`
                  : row.annotations?.topic
                    ? `Kafka ${row.annotations.topic}`
                    : row.annotations?.["io.kionga.invocation"] === "async"
                      ? "Async queue"
                      : "HTTP / webhook",
            },
          ]}
          actions={(row) => (
            <>
              <button
                disabled={!can(identity, "functions_write")}
                onClick={() => setInvoke(row)}
              >
                Invoke
              </button>
              {row.project_id && (
                <button
                  className="danger"
                  disabled={!can(identity, "functions_write") || action.busy}
                  onClick={() => {
                    if (
                      window.confirm(
                        `Remove ${row.name}? Pipelines referencing it will no longer run.`,
                      )
                    )
                      void action
                        .run(
                          () =>
                            request(`/api/v1/functions/${encode(row.name)}`, {
                              method: "DELETE",
                            }),
                          "Function removed.",
                          row.name,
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
      {deploy && (
        <Modal title="Deploy function" onClose={() => setDeploy(false)}>
          <Form
            initial={{
              project_id: project,
              cpu: "500m",
              memory: "512Mi",
              env_vars: "{}",
              trigger_type: "http",
            }}
            fields={[
              projectField(items(projects.data)),
              { name: "name", label: "Name", required: true },
              { name: "image", label: "OCI image", required: true, images, help: builtImagesHelp(images) },
              { name: "cpu", label: "CPU" },
              { name: "memory", label: "Memory" },
              {
                name: "env_vars",
                label: "Environment variables",
                type: "json",
              },
              {
                name: "trigger_type",
                label: "Trigger",
                type: "select",
                options: functionTriggerOptions(query.data),
                help: functionTriggerHelp(query.data),
              },
              {
                name: "trigger_source",
                label: "Cron expression or Kafka topic",
                help: "Required for scheduled and Kafka triggers. Cron expressions have five fields and run in UTC.",
              },
            ]}
            onChange={(value) => setFormProject(value.project_id || "")}
            submit="Deploy function"
            onSubmit={async (value) => {
              const annotations: RecordData = {
                "io.kionga.invocation":
                  value.trigger_type === "async" ? "async" : "sync",
              };
              if (!availableTriggers(query.data).includes(value.trigger_type))
                throw new Error(
                  `The ${value.trigger_type} trigger is not available on this install.`,
                );
              if (value.trigger_type === "cron") {
                if (!value.trigger_source)
                  throw new Error("A cron expression is required.");
                Object.assign(annotations, {
                  topic: "cron-function",
                  schedule: value.trigger_source,
                });
              }
              if (value.trigger_type === "kafka") {
                if (!value.trigger_source)
                  throw new Error("A Kafka topic is required.");
                annotations.topic = value.trigger_source;
              }
              const { trigger_type, trigger_source, ...body } = value;
              await request("/api/v1/functions", {
                method: "POST",
                body: { ...body, annotations },
              });
              query.reload();
            }}
            onDone={() => setDeploy(false)}
          />
        </Modal>
      )}
      {invoke && (
        <Modal title={`Invoke ${invoke.name}`} onClose={() => setInvoke(null)}>
          <FunctionInvokeForm key={invoke.name} fn={invoke} />
        </Modal>
      )}
    </>
  );
}
/** Holds the result as well, so that one function's answer never shows for another. */
function FunctionInvokeForm({ fn }: { fn: RecordData }) {
  const [output, setOutput] = useState<unknown>();
  const queued = fn.annotations?.["io.kionga.invocation"] === "async";
  return (
    <>
      <Form
        initial={{ payload: "" }}
        fields={[{ name: "payload", label: "JSON payload", type: "json" }]}
        submit={queued ? "Queue invocation" : "Invoke"}
        // A result leaves when its payload changes. A queued one names its own invocation.
        onChange={queued ? undefined : () => setOutput(undefined)}
        onSubmit={async (value) => {
          // An earlier result never stands beside a request that is still running.
          setOutput(undefined);
          setOutput(
            await request(
              `/api/v1/functions/${encode(fn.name)}/${queued ? "invoke-async" : "invoke"}`,
              { method: "POST", body: value.payload },
            ),
          );
        }}
      />
      {output !== undefined && <Detail value={output} />}
    </>
  );
}

// The payload always starts empty. The placeholder is a labelled example,
// never a value that could be mistaken for what the user typed: the generic
// MLflow scoring format, or, when the gateway can read the model from MLflow,
// this model's own sample. "Use example" is the only thing that fills it in.
export const PREDICT_PLACEHOLDER = `Example of the MLflow scoring format only. Replace it with inputs that match this model's signature.\n{"dataframe_split": {"columns": ["feature_a", "feature_b"], "data": [[1.0, 2.0]]}}`;
export const PREDICT_HELP =
  "Sent to the model's /invocations endpoint. Accepted shapes: dataframe_split, dataframe_records, instances or inputs. Field names and types come from the model's signature in its MLmodel file.";
// Keyed by the source the input-example route reports.
export const PREDICT_SAMPLE_LABELS: Record<string, string> = {
  input_example: "This model's saved input example.",
  signature:
    "Derived from this model's signature: the field names and types are the model's, the values are placeholders. Replace them before you predict.",
};
type PredictSample = { source: string; text: string };
// Anything but a known source with an object payload counts as no sample.
function predictSample(body: any): PredictSample | null {
  const payload = body?.payload;
  if (!PREDICT_SAMPLE_LABELS[body?.source] || !payload || typeof payload !== "object" || Array.isArray(payload)) return null;
  return { source: body.source, text: JSON.stringify(payload, null, 2) };
}
export function ModelPredictForm({ model, onResult }: { model: RecordData; onResult: (value: unknown) => void }) {
  const [sample, setSample] = useState<PredictSample | null>(null),
    [filled, setFilled] = useState({ count: 0, payload: "" });
  // Predictions asked for so far. Only the last one, for the payload in the form, counts.
  const asked = useRef(0);
  useEffect(() => {
    const controller = new AbortController();
    setSample(null);
    // Not configured, no sample or unreachable: the generic example stays.
    request(`/api/v1/models/${encode(model.id)}/input-example`, { signal: controller.signal })
      .then((body) => { if (!controller.signal.aborted) setSample(predictSample(body)); })
      .catch(() => {});
    return () => controller.abort();
  }, [model.id]);
  return (
    <>
      {sample && (
        <div className="stack" data-testid="predict-sample">
          <small>{PREDICT_SAMPLE_LABELS[sample.source]}</small>
          <div className="button-row">
            <button type="button" onClick={() => {
              asked.current++;
              onResult(undefined);
              setFilled((previous) => ({ count: previous.count + 1, payload: sample.text }));
            }}>
              Use example
            </button>
          </div>
        </div>
      )}
      <Form
        key={filled.count}
        initial={{ payload: filled.payload }}
        fields={[
          {
            name: "payload",
            label: "Request payload",
            type: "json",
            required: true,
            placeholder: sample ? `${PREDICT_SAMPLE_LABELS[sample.source]}\n${sample.text}` : PREDICT_PLACEHOLDER,
            help: PREDICT_HELP,
          },
        ]}
        submit="Predict"
        // A prediction leaves when its payload changes.
        onChange={() => onResult(undefined)}
        onSubmit={async (value) => {
          const id = ++asked.current;
          onResult(undefined);
          const result = await request(`/api/v1/models/${encode(model.id)}/predict`, {
            method: "POST",
            body: value.payload,
          });
          if (asked.current === id) onResult(result);
        }}
      />
    </>
  );
}

/** Holds the result as well, so that one model's answer never shows for another. */
function ModelTest({ model }: { model: RecordData }) {
  const [output, setOutput] = useState<unknown>();
  return (
    <>
      <ModelPredictForm model={model} onResult={setOutput} />
      {output !== undefined && <Detail value={output} />}
    </>
  );
}

const isHubModel = (model: RecordData) => !!model.artifact_uri?.startsWith("hf://");
/** Registering, downloading and serving are separate steps. Say how far this version got. */
export function modelReadiness(model: RecordData): RecordData {
  const serving: Record<string, string> = {
    serving: "Reported ready. Requests go to its endpoint.",
    pending: "Starting. Not ready for requests.",
    deploying: "Starting. Not ready for requests.",
    failed: "Not ready. The last deployment failed.",
    not_deployed: "Not deployed. No model server runs for this version.",
  };
  return {
    registration: "Saved. Kionga holds the name, version and address.",
    weights: isHubModel(model)
      ? "On Hugging Face. Registering did not download them."
      : "Expected at the registered address. Registering did not check them.",
    serving: serving[model.deployment_status] || valueLabel(model.deployment_status),
  };
}

export function Models({ identity, project, resource, onNavigate }: OperationsProps) {
  const query = useResource("/api/v1/models"),
    projects = useResource("/api/v1/project-options");
  const [selected, setSelected] = useState<RecordData | null>(null),
    [predict, setPredict] = useState<RecordData | null>(null),
    // The repositories with the search they answer.
    [found, setFound] = useState<{ search: string; task: string; rows: RecordData[] } | null>(null),
    [notebook, setNotebook] = useState(""),
    [notebookProject, setNotebookProject] = useState(project),
    [deploying, setDeploying] = useState<RecordData | null>(null);
  const action = useAction(query.reload);
  // Older gateways do not report the capability. Offer only a full deployment
  // until the gateway confirms it can route requests to two versions.
  const canSplit = query.data?.canary_split === true;
  const bundled = query.data?.canary_split === false;
  const rows = scoped(items(query.data), project);
  useEffect(() => {
    if (resource) {
      setSelected(items(query.data).find((model) => model.id === resource) || null);
    } else {
      setSelected((previous) => previous?.hubImport ? previous : null);
    }
  }, [resource, query.data]);
  function code(model: RecordData) {
    return `from kionga.models import Model\nfrom kionga.huggingface import download_model\n\nmodel = Model.model_validate_json(${JSON.stringify(JSON.stringify(model))})\npath = download_model(model)\nprint(path)\n`;
  }
  return (
    <>
      <p>
        Registered model versions, quality gates and serving deployments.
        Registering saves a record. It downloads no weights and starts no model
        server.
      </p>
      {action.feedback}
      <section className="panel">
        <h2>Registry</h2>
        <State {...query} retry={query.reload}>
          <Table
            rows={rows}
            note={(row) => action.feedbackAt(row.id)}
            columns={[
              {
                key: "name",
                label: "Model",
                render: (row) => (
                  <button
                    className="text-button"
                    title={`${row.name} v${row.version}`}
                    onClick={() => { setSelected(row); onNavigate("models", row.id); }}
                  >
                    {row.name} v{shortRevision(row.version)}
                  </button>
                ),
              },
              { key: "stage", label: "Stage", render: (row) => valueLabel(row.stage) },
              {
                key: "gate_status",
                label: "Quality gate",
                render: (row) => <Status value={row.gate_status} />,
              },
              {
                key: "deployment_status",
                label: "Deployment",
                render: (row) => (
                  <>
                    <Status value={row.deployment_status} />
                    {row.canary_weight > 0 && row.canary_weight < 100 && (
                      <small>
                        {" "}{canSplit ? `canary target ${row.canary_weight}%`
                          : bundled ? `${row.canary_weight}% recorded only`
                          : `${row.canary_weight}% requested, routing unknown`}
                      </small>
                    )}
                    {row.deployment_message && (
                      <small className="deployment-message"> {row.deployment_message}</small>
                    )}
                  </>
                ),
              },
              {
                key: "artifact_uri",
                label: "Weights",
                render: (row) => isHubModel(row) ? "On Hugging Face, not downloaded by Kionga" : "At the registered address",
              },
              // Without any metric the column only takes room from the others.
              ...(rows.some((row) => Object.keys(row.metrics || {}).length) ? [{
                key: "metrics",
                label: "Metrics",
                render: (row: RecordData) => (
                  <dl>
                    {Object.entries(row.metrics || {}).map(([key, value]) => (
                      <div key={key}>
                        <dt>{key}</dt>
                        <dd>{String(value)}</dd>
                      </div>
                    ))}
                  </dl>
                ),
              }] : []),
            ]}
            actions={(row) =>
              row.artifact_uri?.startsWith("hf://") ? (
                <>
                  <button
                    onClick={() => {
                      setNotebookProject(row.project_id || project);
                      setNotebook(code(row));
                    }}
                  >
                    Download / notebook
                  </button>
                  <small>
                    No Deploy: the model server loads MLflow models, not Hugging
                    Face repositories.
                  </small>
                </>
              ) : (
                <>
                  {["promote", "deploy", "rollback"].map((operation) => (
                    <button
                      key={operation}
                      disabled={!can(identity, "models_write") || action.busy}
                      onClick={() =>
                        operation === "deploy" ? setDeploying(row) :
                        void action
                          .run(
                            () =>
                              request(
                                `/api/v1/models/${encode(row.id)}/${operation}`,
                                {
                                  method: "POST",
                                  body:
                                    operation === "promote"
                                      ? { stage: "production" }
                                      : operation === "deploy"
                                        ? { canary_weight: 0 }
                                        : {},
                                },
                              ),
                            `${operation} requested.`,
                            row.id,
                          )
                          .catch(() => {})
                      }
                    >
                      {operation[0].toUpperCase() + operation.slice(1)}
                    </button>
                  ))}
                  {row.endpoint_url?.startsWith("http") && (
                    <button
                      disabled={!can(identity, "models_write")}
                      onClick={() => setPredict(row)}
                    >
                      Test
                    </button>
                  )}
                </>
              )
            }
          />
        </State>
      </section>
      <section className="panel">
        <header className="page-header">
          <h2>Hugging Face discovery</h2>
          <button onClick={() => onNavigate("settings")}>
            Connect account
          </button>
        </header>
        <Form
          initial={{
            search: "",
            task: "",
            project_id: project,
            revision: "main",
          }}
          fields={[
            { name: "search", label: "Repository or search phrase" },
            {
              name: "task",
              label: "Task",
              type: "select",
              options: [
                "",
                "text-generation",
                "text-classification",
                "sentence-similarity",
                "image-classification",
                "automatic-speech-recognition",
              ].map((value) => ({ value, label: value || "All tasks" })),
            },
          ]}
          submit="Search models"
          onSubmit={async ({ search, task }) => {
            setFound(null);
            const rows = items(
              await request(
                `/api/v1/models/huggingface?${new URLSearchParams({ search, task })}`,
              ),
            );
            setFound({ search, task, rows });
          }}
        />
        {found && (
          <p role="status">
            {found.rows.length} {found.rows.length === 1 ? "repository" : "repositories"}
            {found.search && ` for “${found.search}”`}
            {found.task && ` with task ${found.task}`}
          </p>
        )}
        {!found ? (
          <p className="empty-state">
            Enter a repository or a phrase, or choose a task. The models that
            Hugging Face finds are then listed here.
          </p>
        ) : <Table
          rows={found.rows}
          columns={[
            { key: "id", label: "Repository" },
            { key: "pipeline_tag", label: "Task" },
            {
              key: "downloads",
              label: "Downloads",
              render: (row) => Number(row.downloads || 0).toLocaleString(),
            },
            {
              key: "tags",
              label: "License",
              render: (row) =>
                (row.tags || [])
                  .find((tag: string) => tag.startsWith("license:"))
                  ?.slice("license:".length) || "Not stated. Review the model card.",
            },
          ]}
          actions={(row) => (
            <>
              <a
                href={`https://huggingface.co/${encodeURI(row.id)}`}
                target="_blank"
                rel="noopener noreferrer"
              >
                Model card
              </a>
              <button
                disabled={!can(identity, "models_write")}
                onClick={() => setSelected({ ...row, hubImport: true })}
              >
                Register in project
              </button>
            </>
          )}
        />}
      </section>
      {selected && (
        <Modal
          title={
            selected.hubImport
              ? `Register ${selected.id}`
              : `${selected.name} v${shortRevision(selected.version)}`
          }
          onClose={() => { setSelected(null); if (!selected.hubImport) onNavigate("models", ""); }}
        >
          {selected.hubImport ? (
            <>
            <p>
              This saves the name, exact commit, task and license of{" "}
              <strong>{selected.id}</strong> in a project. It downloads no
              weights and starts no model server.
            </p>
            <p>
              Next, you get code that downloads the weights into a workspace.
              A Hugging Face model cannot be deployed from this page.
            </p>
            <Form
              key={selected.id}
              initial={{ project_id: project, revision: "main" }}
              fields={[
                projectField(items(projects.data)),
                { name: "revision", label: "Revision", required: true, help: "A branch, tag or commit. Kionga saves the exact commit it points to now." },
              ]}
              submit="Register model"
              onSubmit={async (value) => {
                const model = await request<RecordData>(
                  "/api/v1/models/huggingface/import",
                  { method: "POST", body: { ...value, repo_id: selected.id } },
                );
                query.reload();
                return { ...model, project_id: model.project_id || value.project_id };
              }}
              onDone={(model) => {
                setNotebookProject(model.project_id);
                setNotebook(code(model));
                setSelected(null);
              }}
            />
            </>
          ) : (
            <>
              <h3>What is ready</h3>
              <Facts value={modelReadiness(selected)} />
              <h3>Model record</h3>
              <Facts value={selected} />
            </>
          )}
        </Modal>
      )}
      {deploying && (
        <Modal title={`Deploy ${deploying.name} v${shortRevision(deploying.version)}`} onClose={() => setDeploying(null)}>
          {canSplit ? (
            <p>
              Once this version is ready, a canary weight from 1 to 99 sends that
              percentage of traffic to it. The rest goes to the stable version,
              which must already be serving.
            </p>
          ) : (
            <p>
              This deployment replaces any server for this model name and does not split traffic.
              {" "}{bundled
                ? "Bundled serving stops the previous server before starting this version. Requests may fail during the switch."
                : "The gateway did not confirm canary support. Only full deployment is available here."}
            </p>
          )}
          <Form
            key={deploying.id}
            initial={{ canary_weight: 0 }}
            fields={canSplit ? [
              { name: "canary_weight", label: "Canary weight (%)", type: "number", min: 0, max: 100, help: "0 or 100 replaces the serving version." },
            ] : []}
            submit="Deploy"
            onSubmit={(value) =>
              action.run(
                () =>
                  request(`/api/v1/models/${encode(deploying.id)}/deploy`, {
                    method: "POST",
                    body: { canary_weight: canSplit ? Number(value.canary_weight || 0) : 0 },
                  }),
                "Deployment requested; it shows serving once the model server is ready.",
                deploying.id,
              )
            }
            onDone={() => setDeploying(null)}
          />
        </Modal>
      )}
      {predict && (
        <Modal title={`Test ${predict.name}`} onClose={() => setPredict(null)}>
          <ModelTest key={predict.id} model={predict} />
        </Modal>
      )}
      {notebook && (
        <Modal title="Download model weights" onClose={() => setNotebook("")}>
          <p>
            Kionga does not download weights itself. Run this code in a workspace
            to download the pinned revision there. It does not execute repository
            code. Connect private accounts through Settings.
          </p>
          <CodeBlock language="python">{notebook}</CodeBlock>
          <div className="button-row">
            <button
              onClick={() => void navigator.clipboard.writeText(notebook)}
            >
              Copy code
            </button>
            <button
              onClick={() => {
                const doc = {
                  nbformat: 4,
                  nbformat_minor: 5,
                  metadata: {
                    kernelspec: {
                      display_name: "Python 3",
                      language: "python",
                      name: "python3",
                    },
                  },
                  cells: [
                    {
                      cell_type: "code",
                      id: "download-model",
                      metadata: {},
                      execution_count: null,
                      outputs: [],
                      source: notebook.split(/(?<=\n)/),
                    },
                  ],
                };
                const url = URL.createObjectURL(
                  new Blob([JSON.stringify(doc, null, 2)], {
                    type: "application/x-ipynb+json",
                  }),
                );
                const link = document.createElement("a");
                link.href = url;
                link.download = "huggingface-model.ipynb";
                link.click();
                URL.revokeObjectURL(url);
              }}
            >
              Download notebook
            </button>
            {opensWorkspace(identity, "workbench") && (
              <a
                href={`/workspace?tool=workbench&project=${encode(notebookProject)}`}
              >
                Open JupyterLab
              </a>
            )}
          </div>
        </Modal>
      )}
    </>
  );
}
