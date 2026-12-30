"use client";
import { useEffect, useRef, useState } from "react";
import { request } from "@/lib/api";
import {
  can,
  CopyButton,
  date,
  encode,
  Facts,
  Form,
  has,
  items,
  Modal,
  NotConfiguredPanel,
  projectField,
  scoped,
  State,
  Status,
  Table,
  useAction,
  useResource,
  type Field,
  type OperationsProps,
  type RecordData,
} from "./shared";

const PYTHON_TRAINING = `FROM python:3.12-slim

# Everything the training step imports.
RUN pip install --no-cache-dir scikit-learn==1.7.2 pandas==2.3.3

# Steps, functions and applications never run as root, and Kubernetes
# checks that by number.
USER 65534
`;
const WEB_SERVICE = `FROM python:3.12-slim

RUN pip install --no-cache-dir fastapi==0.118.0 uvicorn==0.37.0

# There is no repository to COPY from, so the code is written here.
COPY <<'EOF' /srv/main.py
from fastapi import FastAPI

app = FastAPI()


@app.get("/")
def home():
    return {"status": "ok"}
EOF

# Applications never run as root, and Kubernetes checks that by number.
USER 65534
EXPOSE 8080
CMD ["uvicorn", "main:app", "--app-dir", "/srv", "--host", "0.0.0.0", "--port", "8080"]
`;
export const DOCKERFILE_STARTERS = [
  { label: "Python training step", value: PYTHON_TRAINING },
  { label: "Web service", value: WEB_SERVICE },
];

/** Reads "NAME=value" lines. Everything after the first = is the value. */
export function parseBuildArgs(text: string): { name: string; value: string }[] {
  return String(text || "")
    .split(/\r?\n/)
    .filter((line) => line.trim() !== "")
    .map((line) => {
      const at = line.indexOf("=");
      if (at < 1) throw new Error(`Build argument "${line.trim()}" needs the form NAME=value.`);
      return { name: line.slice(0, at).trim(), value: line.slice(at + 1) };
    });
}

/** Turns the form's flat values into the API request. */
export function imageRequest(value: RecordData): RecordData {
  const body: RecordData = {
    name: String(value.name || "").trim(),
    project_id: value.project_id,
    description: String(value.description || "").trim(),
    build_args: parseBuildArgs(value.build_args),
  };
  if (value.source_type === "git") {
    body.source = { git: value.git, ref: value.ref, context_dir: value.context_dir, dockerfile: value.dockerfile };
    body.git_secret_ref = String(value.git_secret_ref || "").trim();
  } else body.inline_dockerfile = value.inline_dockerfile;
  return body;
}

/** Turns an image into the form's flat values, to edit it. */
export function imageFormValues(image: RecordData): RecordData {
  return {
    name: image.name,
    project_id: image.project_id,
    description: image.description || "",
    source_type: image.source ? "git" : "dockerfile",
    git: image.source?.git || "",
    ref: image.source?.ref || "",
    context_dir: image.source?.context_dir || "",
    dockerfile: image.source?.dockerfile || "Dockerfile",
    git_secret_ref: image.git_secret_ref || "",
    inline_dockerfile: image.inline_dockerfile || "",
    build_args: (image.build_args || []).map((arg: RecordData) => `${arg.name}=${arg.value}`).join("\n"),
  };
}

function imageFields(projects: RecordData[], sourceType: string, editing = false): Field[] {
  const source: Field[] =
    sourceType === "git"
      ? [
          { name: "git", label: "Git repository", required: true, placeholder: "https://github.com/acme/train.git" },
          { name: "ref", label: "Branch, tag or commit", placeholder: "The default branch" },
          { name: "context_dir", label: "Context directory", placeholder: "The top of the repository" },
          { name: "dockerfile", label: "Dockerfile", placeholder: "Dockerfile", help: "Path inside the context directory." },
          {
            name: "git_secret_ref",
            label: "Git credentials Secret",
            help: "Only for a private repository. The name of a Kubernetes Secret in the workload namespace, labelled kionga.dev/workload-secret=true, with an access token under the key token. Never enter the token itself here.",
          },
        ]
      : [
          {
            name: "inline_dockerfile",
            label: "Dockerfile",
            type: "code",
            language: "dockerfile",
            required: true,
            rows: 16,
            starters: DOCKERFILE_STARTERS,
            help: "At most 64 KiB. There are no files to COPY; write short ones in the Dockerfile, or build from a Git repository.",
          },
        ];
  const identity: Field[] = editing
    ? [{ name: "name", label: "Name", readOnly: true, help: "The name is part of the image address and cannot change." }]
    : [
        projectField(projects),
        { name: "name", label: "Name", required: true, help: "Lowercase letters, digits and hyphens. It becomes part of the image address." },
      ];
  return [
    ...identity,
    { name: "description", label: "Description" },
    {
      name: "source_type",
      label: "Build",
      type: "select",
      options: [
        { value: "dockerfile", label: "Write a Dockerfile" },
        { value: "git", label: "From a Git repository" },
      ],
    },
    ...source,
    {
      name: "build_args",
      label: "Build arguments",
      type: "textarea",
      rows: 3,
      placeholder: "PYTHON_VERSION=3.12",
      help: "One NAME=value per line, for the ARG lines of the Dockerfile. They are stored and shown in plain text and stay readable in the image: never enter a password or token.",
    },
  ];
}

const unfinished = (build?: RecordData) => build?.status === "pending" || build?.status === "running";
/** What a build is doing, in a word or two. */
const buildStatus = (build?: RecordData) =>
  !build ? "not_built" : unfinished(build) && build.cancel_requested ? "stopping" : build.status;
/** The first characters of an address's digest: enough to compare by eye. */
export const shortDigest = (address: unknown) => String(address || "").match(/@sha256:([0-9a-f]{12})/)?.[1] || "";

/** How long a build took, or has taken so far. */
export function buildDuration(build: RecordData, now = Date.now()): string {
  const started = Date.parse(build.started_at || "");
  const ended = build.completed_at ? Date.parse(build.completed_at) : unfinished(build) ? now : NaN;
  if (!Number.isFinite(started) || !Number.isFinite(ended)) return "—";
  const seconds = Math.max(0, Math.round((ended - started) / 1000));
  return seconds < 60 ? `${seconds} s` : `${Math.floor(seconds / 60)} min ${seconds % 60} s`;
}

function Address({ value, name }: { value?: string; name: string }) {
  if (!value) return <>—</>;
  return (
    <span className="image-address">
      <code title={value}>{shortDigest(value)}</code>
      <CopyButton value={value} label={`Copy the full address of ${name}`} />
    </span>
  );
}

export function Images({ identity, project, resource, onNavigate }: OperationsProps) {
  const query = useResource("/api/v1/images"),
    projects = useResource("/api/v1/project-options");
  const [creating, setCreating] = useState(false),
    [sourceType, setSourceType] = useState("dockerfile");
  const action = useAction(query.reload);
  const writable = can(identity, "images_write");
  const rows = scoped(items(query.data), project);
  const projectName = (id: string) => items(projects.data).find((item) => item.id === id)?.name || id;
  const building = rows.some((row) => unfinished(row.last_build));
  const { reload } = query;
  useEffect(() => {
    if (!building) return;
    const timer = setInterval(reload, 5000);
    return () => clearInterval(timer);
  }, [building, reload]);
  if (query.notConfigured) return <NotConfiguredPanel title="Image builds are not enabled on this install" value={query.notConfigured} identity={identity} />;
  return (
    <>
      <header className="page-header">
        <p>
          Container images built in the cluster and pushed to your registry. Run them by address in applications, functions, container
          agents and pipeline steps.
        </p>
        <button
          className="primary"
          id="create-image"
          disabled={!writable}
          onClick={() => {
            setSourceType("dockerfile");
            setCreating(true);
          }}
        >
          New image
        </button>
      </header>
      {!writable && <p className="feedback">You can see images and their builds. Your role does not allow you to create or build them.</p>}
      {action.feedback}
      <State loading={query.loading && !query.data} error={query.error} retry={query.reload}>
        {rows.length === 0 ? (
          <p className="empty-state">
            {project ? "This project has no images yet." : "There are no images in your projects yet."}
            {writable && " Choose New image to write a Dockerfile or build one from a Git repository."}
          </p>
        ) : (
          <Table
            rows={rows}
            rowKey={(row) => row.id}
            columns={[
              {
                key: "name",
                label: "Image",
                render: (row) => (
                  <button className="text-button" onClick={() => onNavigate("images", row.id)}>
                    {row.name}
                  </button>
                ),
              },
              { key: "project_id", label: "Project", render: (row) => projectName(row.project_id) },
              { key: "last_build", label: "Last build", render: (row) => <Status value={buildStatus(row.last_build)} /> },
              { key: "latest_image", label: "Digest", render: (row) => <Address value={row.latest_image} name={row.name} /> },
              { key: "updated_at", label: "Updated", render: (row) => date(row.updated_at) },
            ]}
            actions={(row) => (
              <>
                <button aria-label={`Details of ${row.name}`} onClick={() => onNavigate("images", row.id)}>
                  Details
                </button>
                <button
                  aria-label={`Build ${row.name} now`}
                  disabled={!writable || action.busy || row.deleting || unfinished(row.last_build)}
                  onClick={() =>
                    void action
                      .run(() => request(`/api/v1/images/${encode(row.id)}/builds`, { method: "POST" }), `Started a build of ${row.name}.`)
                      .catch(() => {})
                  }
                >
                  Build now
                </button>
              </>
            )}
          />
        )}
      </State>
      {creating && (
        <Modal title="New image" onClose={() => setCreating(false)}>
          <Form
            initial={{ project_id: project, source_type: "dockerfile", inline_dockerfile: PYTHON_TRAINING, dockerfile: "Dockerfile" }}
            fields={imageFields(items(projects.data), sourceType)}
            onChange={(value) => setSourceType(value.source_type || "dockerfile")}
            submit="Create image"
            onSubmit={async (value) => {
              const created = await request<RecordData>("/api/v1/images", { method: "POST", body: imageRequest(value) });
              setCreating(false);
              query.reload();
              onNavigate("images", created.id);
            }}
          />
        </Modal>
      )}
      {resource && !creating && (
        <ImageDetail
          key={resource}
          id={resource}
          identity={identity}
          writable={writable}
          projectName={projectName}
          onNavigate={onNavigate}
          onChanged={query.reload}
        />
      )}
    </>
  );
}

const USES: { view: string; label: string }[] = [
  { view: "applications", label: "Applications" },
  { view: "functions", label: "Functions" },
  { view: "agents", label: "Container agents" },
  { view: "pipelines", label: "Pipelines" },
];

function ImageDetail({
  id,
  identity,
  writable,
  projectName,
  onNavigate,
  onChanged,
}: {
  id: string;
  identity: OperationsProps["identity"];
  writable: boolean;
  projectName: (id: string) => string;
  onNavigate: OperationsProps["onNavigate"];
  onChanged: () => void;
}) {
  const [editing, setEditing] = useState(false),
    [sourceType, setSourceType] = useState("dockerfile"),
    [chosen, setChosen] = useState("");
  const path = `/api/v1/images/${encode(id)}`;
  const detail = useResource<RecordData>(path);
  const image = detail.data;
  const builds: RecordData[] = image?.builds || [];
  const selected = builds.find((build) => build.id === chosen) || builds[0];
  const active = unfinished(builds[0]);
  // reload and onChanged are new functions on every render. The refs keep one
  // timer running for as long as a build does.
  const reload = useRef(detail.reload),
    changed = useRef(onChanged);
  useEffect(() => {
    reload.current = detail.reload;
    changed.current = onChanged;
  });
  useEffect(() => {
    if (!active) return;
    const timer = setInterval(() => reload.current(), 4000);
    return () => {
      clearInterval(timer);
      // The list behind the dialog learns that the build ended.
      changed.current();
    };
  }, [active]);
  const action = useAction(() => {
    detail.reload();
    onChanged();
  });
  const close = () => onNavigate("images", "");
  return (
    <Modal title={image?.name || "Image"} onClose={close}>
      {action.feedback}
      {image && detail.error && (
        <p className="feedback error" role="alert">
          The status shown may be out of date: {detail.error}
        </p>
      )}
      <State loading={detail.loading && !image} error={image ? "" : detail.error} retry={detail.reload}>
        {image && (
          <>
            {image.deleting && (
              <p className="feedback">This image is being deleted and takes no new build. If that did not finish, choose Delete again.</p>
            )}
            <div className="button-row">
              <button
                className="primary"
                disabled={!writable || action.busy || image.deleting || active || editing}
                onClick={() =>
                  void action
                    .run(() => request(`${path}/builds`, { method: "POST" }), "Build started.")
                    .then(() => setChosen(""))
                    .catch(() => {})
                }
              >
                Build now
              </button>
              {active && (
                <button
                  disabled={!writable || action.busy || builds[0].cancel_requested}
                  onClick={() =>
                    void action
                      .run(() => request(`${path}/builds/${encode(builds[0].id)}/cancel`, { method: "POST" }), "Asked the build to stop.")
                      .catch(() => {})
                  }
                >
                  {builds[0].cancel_requested ? "Stopping…" : "Cancel build"}
                </button>
              )}
              <button
                disabled={!writable || action.busy || image.deleting || editing}
                onClick={() => {
                  setSourceType(image.source ? "git" : "dockerfile");
                  setEditing(true);
                }}
              >
                Edit
              </button>
              <button
                className="danger"
                disabled={!writable || action.busy}
                onClick={() => {
                  if (!window.confirm(`Delete ${image.name} and its build history? Images already pushed stay in the registry.`)) return;
                  void action
                    .run(() => request(path, { method: "DELETE" }), "Image deleted.")
                    .then(close)
                    .catch(() => {});
                }}
              >
                Delete
              </button>
            </div>
            {editing && (
              <section aria-labelledby="image-edit">
                <h3 id="image-edit">Edit image</h3>
                <p>Saving starts no build, and whatever already runs this image stays as it is.</p>
                <Form
                  initial={imageFormValues(image)}
                  fields={imageFields([], sourceType, true)}
                  onChange={(value) => setSourceType(value.source_type || "dockerfile")}
                  submit="Save"
                  onSubmit={async (value) => {
                    await request(path, { method: "PUT", body: imageRequest(value) });
                    setEditing(false);
                    detail.reload();
                    onChanged();
                  }}
                >
                  <button type="button" onClick={() => setEditing(false)}>
                    Close without saving
                  </button>
                </Form>
              </section>
            )}
            <section aria-labelledby="image-latest">
              <h3 id="image-latest">Latest image</h3>
              {image.latest_image ? (
                <>
                  <p className="image-address">
                    <code>{image.latest_image}</code>
                    <CopyButton value={image.latest_image} label={`Copy the full address of ${image.name}`} />
                  </p>
                  <h4 id="image-use">Use it</h4>
                  <p>The address includes the digest, so what runs never changes under you. The forms on these pages suggest it for this project.</p>
                  <div className="button-row" role="group" aria-labelledby="image-use">
                    {USES.filter((use) => has(identity, use.view)).map((use) => (
                      <button key={use.view} onClick={() => onNavigate(use.view, "")}>
                        {use.label}
                      </button>
                    ))}
                  </div>
                </>
              ) : (
                <p className="empty-state">No build has succeeded yet, so there is nothing to run.</p>
              )}
            </section>
            <section aria-labelledby="image-builds">
              <h3 id="image-builds">Builds</h3>
              {builds.length === 0 ? (
                <p className="empty-state">This image has not been built yet.{writable && " Choose Build now to start."}</p>
              ) : (
                <Table
                  rows={builds}
                  rowKey={(row) => row.id}
                  columns={[
                    {
                      key: "number",
                      label: "Build",
                      render: (row) => (
                        <button
                          className="text-button"
                          aria-label={`Show build ${row.number}`}
                          aria-pressed={row.id === selected?.id}
                          onClick={() => setChosen(row.id)}
                        >
                          #{row.number}
                        </button>
                      ),
                    },
                    { key: "status", label: "Status", render: (row) => <Status value={buildStatus(row)} /> },
                    { key: "duration", label: "Duration", render: (row) => buildDuration(row) },
                    { key: "image", label: "Digest", render: (row) => <Address value={row.image} name={`build ${row.number}`} /> },
                    { key: "created_at", label: "Requested", render: (row) => date(row.created_at) },
                    { key: "started_by", label: "By" },
                  ]}
                />
              )}
              {selected && <BuildDetail path={path} build={selected} />}
            </section>
            <section aria-labelledby="image-definition">
              <h3 id="image-definition">What it builds</h3>
              <Facts
                value={{
                  project: projectName(image.project_id),
                  ...(image.description ? { description: image.description } : {}),
                  ...(image.source
                    ? {
                        git_repository: image.source.git,
                        ref: image.source.ref || "The default branch",
                        context_directory: image.source.context_dir || "The top of the repository",
                        dockerfile: image.source.dockerfile,
                        git_credentials_secret: image.git_secret_ref || "None: a public repository",
                      }
                    : {}),
                  build_arguments: (image.build_args || []).map((arg: RecordData) => `${arg.name}=${arg.value}`),
                  created_by: image.created_by,
                  updated_by: image.updated_by,
                }}
              />
              {image.inline_dockerfile && (
                <pre className="log-output" tabIndex={0} role="region" aria-label="Dockerfile">
                  {image.inline_dockerfile}
                </pre>
              )}
            </section>
          </>
        )}
      </State>
    </Modal>
  );
}

function BuildDetail({ path, build }: { path: string; build: RecordData }) {
  const [log, setLog] = useState<{ build: string; data?: RecordData; error: string }>({ build: "", error: "" });
  const [revision, setRevision] = useState(0);
  const live = unfinished(build);
  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    const read = () =>
      request<RecordData>(`${path}/builds/${encode(build.id)}/logs?tail=500`, { signal: controller.signal })
        .then((data) => {
          if (!controller.signal.aborted) setLog({ build: build.id, data, error: "" });
        })
        .catch((error) => {
          if (!controller.signal.aborted)
            setLog((old) => ({ build: build.id, data: old.build === build.id ? old.data : undefined, error: (error as Error).message }));
        })
        .finally(() => {
          // The next read starts after this one ends, so slow ones never pile up.
          if (live && !controller.signal.aborted) timer = setTimeout(read, 4000);
        });
    void read();
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [path, build.id, live, revision]);
  // Another build's log is never shown under this build's number.
  const data = log.build === build.id ? log.data : undefined,
    error = log.build === build.id ? log.error : "";
  return (
    <section aria-labelledby="image-build-log">
      <header className="page-header">
        <h4 id="image-build-log">
          Build #{build.number} <Status value={buildStatus(build)} />
        </h4>
        <button onClick={() => setRevision((value) => value + 1)}>Refresh log</button>
      </header>
      {build.message && build.status !== "succeeded" && (
        <p className={`feedback${build.status === "failed" ? " error" : ""}`} role={live ? "status" : undefined}>
          {build.message}
        </p>
      )}
      <State loading={!data && !error} error={error} retry={() => setRevision((value) => value + 1)}>
        {data?.message && <p>{data.message}</p>}
        {data?.lines && (
          <pre className="log-output" tabIndex={0} role="region" aria-label={`Log of build ${build.number}`}>
            {data.lines}
          </pre>
        )}
      </State>
    </section>
  );
}
