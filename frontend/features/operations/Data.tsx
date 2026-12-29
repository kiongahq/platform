"use client";
import { Icon } from "@/components/ui/Icon";
import { storageHref } from "@/components/ui/StoragePath";
import type { MouseEvent } from "react";
import { CodeBlock } from "@/components/ui/CodeBlock";
import { Revision } from "@/components/ui/Revision";
import { valueLabel } from "@/lib/labels";
import { duration } from "@/lib/measures";
import { useEffect, useState } from "react";
import {
  can,
  date,
  Detail,
  encode,
  Facts,
  has,
  items,
  Modal,
  NotConfiguredPanel,
  State,
  Status,
  Table,
  useResource,
  type OperationsProps,
  type RecordData,
} from "./shared";

export function Features() {
  const views = useResource("/api/v1/features/views"),
    stores = useResource("/api/v1/features/stores");
  const [search, setSearch] = useState(""),
    [selected, setSelected] = useState<RecordData | null>(null);
  useEffect(() => {
    const read = () =>
      setSearch(new URLSearchParams(location.search).get("q") || "");
    read();
    window.addEventListener("popstate", read);
    return () => window.removeEventListener("popstate", read);
  }, []);
  return (
    <>
      <label className="field">
        Search feature views
        <input
          type="search"
          value={search}
          onChange={(event) => {
            setSearch(event.target.value);
            const url = new URL(location.href);
            url.searchParams.set("q", event.target.value);
            historyReplace(url);
          }}
        />
      </label>
      <section className="panel">
        <h2>Feature views</h2>
        <State {...views} retry={views.reload}>
          <Table
            rows={items(views.data).filter((view) =>
              [view.name, ...(view.tags || [])]
                .join(" ")
                .toLowerCase()
                .includes(search.toLowerCase()),
            )}
            columns={[
              { key: "name", label: "Feature view" },
              { key: "entity", label: "Entity" },
              { key: "version", label: "Version" },
              {
                key: "store",
                label: "Store",
                render: (row) => (
                  <>
                    {row.store?.name || row.store?.provider || "Internal"}
                    <small>{row.store?.location}</small>
                  </>
                ),
              },
              {
                key: "freshness",
                label: "Freshness",
                render: (row) => (
                  <>
                    <Status
                      value={
                        row.freshness?.state ||
                        (row.materialized_at ? "fresh" : "never")
                      }
                    />
                    {row.freshness?.age_seconds !== undefined && (
                      <small>Updated {row.freshness.age_seconds}s ago</small>
                    )}
                  </>
                ),
              },
              { key: "online_entity_count", label: "Online entities" },
              {
                key: "failure_count",
                label: "Failures",
                render: (row) => (
                  <>
                    {row.failure_count || 0}
                    <small>{row.latest_failure}</small>
                  </>
                ),
              },
            ]}
            actions={(row) => (
              <button onClick={() => setSelected(row)}>Schema and lineage</button>
            )}
          />
        </State>
      </section>
      <section className="panel">
        <h2>Available stores</h2>
        <State {...stores} retry={stores.reload}>
          <Table
            rows={items(stores.data)}
            columns={[
              { key: "name", label: "Store" },
              { key: "provider", label: "Provider" },
              { key: "location", label: "Location" },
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
              {
                key: "allowed_projects",
                label: "Projects",
                render: (row) =>
                  row.all_projects
                    ? "All projects"
                    : (row.allowed_projects || []).join(", "),
              },
            ]}
          />
        </State>
      </section>
      {selected && (
        <Modal title={selected.name} onClose={() => setSelected(null)}>
          <Facts
            value={{
              entity: selected.entity,
              version: selected.version,
              ttl_seconds: selected.ttl_seconds,
              store: selected.store,
              freshness: selected.freshness,
            }}
          />
          <h3>Schema</h3>
          <Table
            rows={selected.fields || []}
            columns={[
              { key: "name", label: "Field" },
              { key: "type", label: "Type" },
            ]}
          />
          <FeatureHistory key={selected.name} name={selected.name} />
        </Modal>
      )}
    </>
  );
}
function FeatureHistory({ name }: { name: string }) {
  const versions = useResource(`/api/v1/features/${encode(name)}/versions`),
    lineage = useResource(`/api/v1/features/${encode(name)}/lineage`);
  const shown = ({ data, error }: { data?: unknown; error: string }) =>
    error ? { error } : (data ?? "Loading…");
  return (
    <>
      <h3>Versions</h3>
      <Detail value={shown(versions)} />
      <h3>Lineage</h3>
      <Detail value={shown(lineage)} />
    </>
  );
}
function historyReplace(url: URL) {
  window.history.replaceState(null, "", url);
}

export function Storage({ identity, project, onNavigate }: OperationsProps) {
  const [bucket, setBucket] = useState(""),
    [prefix, setPrefix] = useState(""),
    [objectKey, setObjectKey] = useState("");
  const query = useResource(
    bucket
      ? `/api/v1/storage/objects?${new URLSearchParams({ bucket, prefix })}`
      : "/api/v1/storage/buckets",
  );
  const preview = useResource<RecordData>(
    bucket && objectKey
      ? `/api/v1/storage/object?${new URLSearchParams({ bucket, key: objectKey })}`
      : null,
  );
  const models = useResource(has(identity, "models") ? "/api/v1/models" : null),
    functions = useResource(
      has(identity, "functions") ? "/api/v1/functions" : null,
    );
  useEffect(() => {
    const read = () => {
      const q = new URLSearchParams(location.search),
        key = q.get("key") || "";
      setBucket(q.get("bucket") || "");
      setPrefix(
        q.get("prefix") ||
          (key.includes("/") ? key.slice(0, key.lastIndexOf("/") + 1) : ""),
      );
      setObjectKey(key);
    };
    read();
    window.addEventListener("popstate", read);
    return () => window.removeEventListener("popstate", read);
  }, []);
  function browse(nextBucket: string, nextPrefix: string, key = "") {
    setBucket(nextBucket);
    setPrefix(nextPrefix);
    setObjectKey(key);
    const url = nextBucket
      ? storageHref(nextBucket, nextPrefix, key)
      : "/console/storage";
    window.history.pushState(null, "", url);
  }
  function follow(
    event: MouseEvent<HTMLAnchorElement>,
    nextBucket: string,
    nextPrefix: string,
    key = "",
  ) {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)
      return;
    event.preventDefault();
    browse(nextBucket, nextPrefix, key);
  }
  const segments = prefix.split("/").filter(Boolean);
  return (
    <>
      {query.notConfigured ? (
        <NotConfiguredPanel title="Object storage is not set up" value={query.notConfigured} identity={identity} />
      ) : <section className="panel storage-browser">
        <header className="page-header">
          <h2>
            <Icon name="bucket" />
            {bucket ? "Objects" : "Buckets"}
          </h2>
          {has(identity, "langflow") && (
            <button onClick={() => onNavigate("langflow", "datasets")}>Project datasets</button>
          )}
        </header>
        {bucket && (
          <nav className="storage-breadcrumbs" aria-label="S3 path">
            <a
              href="/console/storage"
              onClick={(event) => follow(event, "", "")}
            >
              Buckets
            </a>
            <span aria-hidden="true">/</span>
            <a
              href={storageHref(bucket)}
              onClick={(event) => follow(event, bucket, "")}
            >
              <Icon name="bucket" />
              {bucket}
            </a>
            {segments.map((segment, index) => {
              const path = segments.slice(0, index + 1).join("/") + "/";
              return (
                <span className="storage-crumb" key={path}>
                  <span aria-hidden="true">/</span>
                  <a
                    href={storageHref(bucket, path)}
                    onClick={(event) => follow(event, bucket, path)}
                  >
                    {segment}
                  </a>
                </span>
              );
            })}
          </nav>
        )}
        <State {...query} retry={query.reload}>
          {!bucket ? (
            <ul className="bucket-list">
              {(query.data?.buckets || []).map((item: RecordData) => (
                <li key={item.name}>
                  <a
                    href={storageHref(item.name)}
                    onClick={(event) => follow(event, item.name, "")}
                  >
                    <Icon name="bucket" />
                    <span>
                      <strong>{item.name}</strong>
                      <small>s3://{item.name}/</small>
                    </span>
                    <Icon name="chevron-right" />
                  </a>
                </li>
              ))}
            </ul>
          ) : (
            <>
              <ul className="storage-folders">
                {(query.data?.prefixes || []).map((value: string) => (
                  <li key={value}>
                    <a
                      href={storageHref(bucket, value)}
                      onClick={(event) => follow(event, bucket, value)}
                    >
                      <Icon name="folder" />
                      {value.slice(prefix.length)}
                    </a>
                  </li>
                ))}
              </ul>
              <Table
                rows={query.data?.objects || []}
                rowKey={(row) => row.key}
                columns={[
                  {
                    key: "key",
                    label: "Object",
                    render: (row) => (
                      <a
                        className="storage-object-link"
                        href={storageHref(bucket, prefix, row.key)}
                        onClick={(event) =>
                          follow(event, bucket, prefix, row.key)
                        }
                      >
                        <Icon name="code" />
                        <span>{row.key.slice(prefix.length)}</span>
                      </a>
                    ),
                  },
                  { key: "size", label: "Bytes" },
                ]}
                actions={(row) => (
                  <button onClick={() => browse(bucket, prefix, row.key)}>
                    Preview
                  </button>
                )}
              />
            </>
          )}
        </State>
      </section>}
      {has(identity, "models") && (
        <section className="panel">
          <h2>Model endpoints</h2>
          <State {...models} retry={models.reload}>
            <Table
              rows={items(models.data).filter(
                (row) =>
                  row.endpoint_url?.startsWith("http") &&
                  (!project || row.project_id === project),
              )}
              columns={[
                { key: "name", label: "Model" },
                { key: "endpoint_url", label: "Endpoint" },
                { key: "deployment_status", label: "Status", render: (row) => <Status value={row.deployment_status} /> },
              ]}
              actions={(row) => (
                <button onClick={() => onNavigate("models", row.id)}>
                  Open model
                </button>
              )}
            />
          </State>
        </section>
      )}
      {has(identity, "functions") && (
        <section className="panel">
          <h2>Function endpoints</h2>
          <State {...functions} retry={functions.reload}>
            <Table
              rows={items(functions.data).filter(
                (row) => !project || row.project_id === project,
              )}
              columns={[
                { key: "name", label: "Function" },
                { key: "image", label: "Image" },
                { key: "replicas", label: "Replicas" },
              ]}
              actions={() => (
                <button onClick={() => onNavigate("functions")}>
                  Open functions
                </button>
              )}
            />
          </State>
        </section>
      )}
      {objectKey && (
        <Modal title={objectKey} onClose={() => browse(bucket, prefix)}>
          <State {...preview} retry={preview.reload}>
            {preview.data && (
              <>
                <Facts
                  value={{
                    content_type: preview.data.content_type,
                    size: `${preview.data.size} bytes`,
                    preview: preview.data.truncated ? "Truncated" : "Whole file",
                  }}
                />
                <CodeBlock
                  filename={objectKey}
                  language={
                    objectKey.endsWith(".json")
                      ? "json"
                      : /\.ya?ml$/.test(objectKey)
                        ? "yaml"
                        : "text"
                  }
                >
                  {preview.data.content}
                </CodeBlock>
              </>
            )}
          </State>
        </Modal>
      )}
    </>
  );
}

export function Catalog() {
  const [kind, setKind] = useState(""),
    [selected, setSelected] = useState<RecordData | null>(null);
  const query = useResource(
    `/api/v1/catalog${kind ? `?kind=${encode(kind)}` : ""}`,
  );
  useEffect(() => {
    const read = () =>
      setKind(new URLSearchParams(location.search).get("kind") || "");
    read();
    window.addEventListener("popstate", read);
    return () => window.removeEventListener("popstate", read);
  }, []);
  const described = items(query.data).some(
    (row) => Object.keys(row.metadata || {}).length > 0,
  );
  return (
    <>
      <div className="tabs" role="group" aria-label="Catalog kind">
        {["", "model", "dataset", "feature", "agent", "tool", "prompt"].map((value) => (
          <button
            key={value}
            aria-pressed={kind === value}
            onClick={() => {
              setKind(value);
              const url = new URL(location.href);
              value
                ? url.searchParams.set("kind", value)
                : url.searchParams.delete("kind");
              historyReplace(url);
            }}
          >
            {value ? valueLabel(value) : "All kinds"}
          </button>
        ))}
      </div>
      <State {...query} retry={query.reload}>
        <Table
          rows={items(query.data)}
          columns={[
            { key: "name", label: "Name" },
            { key: "kind", label: "Kind", render: (row) => valueLabel(row.kind) },
            {
              key: "version",
              label: "Version",
              render: (row) => <Revision value={row.version} />,
            },
            {
              key: "status",
              label: "Status",
              render: (row) => <Status value={row.status} />,
            },
            ...(described ? [{
              key: "metadata",
              label: "Metadata",
              render: (row: RecordData) =>
                Array.isArray(row.metadata) ? (
                  row.metadata.join(", ")
                ) : (
                  <span className="record-metadata">
                    {Object.entries(row.metadata || {})
                      .slice(0, 3)
                      .map(([key, value]) => (
                        <small key={key}>
                          {key}:{" "}
                          {value && typeof value === "object"
                            ? "View details"
                            : String(value ?? "—")}
                        </small>
                      ))}
                  </span>
                ),
            }] : []),
          ]}
          actions={(row) => (
            <button onClick={() => setSelected(row)}>Details</button>
          )}
        />
      </State>
      {selected && (
        <Modal title={selected.name} onClose={() => setSelected(null)}>
          <Facts value={selected} />
        </Modal>
      )}
    </>
  );
}
export function Realtime({ identity, onNavigate }: OperationsProps) {
  const query = useResource("/api/v1/realtime"),
    readiness = useResource(
      has(identity, "overview") ? "/api/v1/onboarding/readiness" : null,
    ),
    workspaces = useResource("/api/v1/workspaces");
  // A failed request keeps the last answer, which no longer says anything.
  const kafka = readiness.error
      ? undefined
      : items(readiness.data).find((item) => item.key === "events")?.status,
    tools = items(workspaces.data).filter((item) =>
      ["workbench", "ide"].includes(item.id),
    ),
    terminal = !workspaces.error && tools.some((item) => item.available),
    blocked = kafka !== "ready" || !terminal,
    manage = can(identity, "connections_write");
  return (
    <State {...query} retry={query.reload}>
      <div className="stack">
        {[
          {
            key: "fraud",
            title: "Fraud detection",
            flow: "Transaction → features → model score → alert",
          },
          {
            key: "callcenter",
            title: "Call-center analysis",
            flow: "Transcript → support agent → sentiment and intent",
          },
          {
            key: "recommendations",
            title: "Recommendations",
            flow: "Activity → profile features → ranked items",
          },
        ].map((demo) => {
          const stats = query.data?.demos?.[demo.key];
          return (
            <section key={demo.key} className="panel">
              <h2>{demo.title}</h2>
              <p>{demo.flow}</p>
              {stats ? (
                <Facts
                  value={{
                    events: stats.events,
                    average_latency: duration(stats.avg_latency_ms),
                    ...(demo.key === "fraud" ? { flagged: stats.flagged } : {}),
                    updated: date(stats.updated_at),
                  }}
                />
              ) : (
                <p className="empty-state">No events processed yet.</p>
              )}
            </section>
          );
        })}
        <section className="panel">
          <h2>Produce demo events</h2>
          <dl className="facts">
            <div>
              <dt>Kafka</dt>
              <dd>
                {kafka ? (
                  <Status value={kafka} />
                ) : has(identity, "overview") ? (
                  readiness.error || (readiness.loading ? "Checking…" : "Unknown")
                ) : (
                  "Its state is not shown to your account."
                )}
              </dd>
            </div>
            {workspaces.error && (
              <div>
                <dt>Terminals</dt>
                <dd>{workspaces.error}</dd>
              </div>
            )}
            {!workspaces.error && tools.map((tool) => (
              <div key={tool.id}>
                <dt>{tool.name}</dt>
                <dd>{tool.available ? <Status value="available" /> : tool.message || "Not available"}</dd>
              </div>
            ))}
          </dl>
          {readiness.loading || workspaces.loading ? null : blocked ? (
            <>
              <p>
                The demos need Kafka and a JupyterLab or IDE terminal. The
                commands appear here when both are ready.
              </p>
              {manage ? (
                <button onClick={() => onNavigate("platform")}>Set up connections</button>
              ) : (
                <p>Ask an administrator for what is missing.</p>
              )}
            </>
          ) : (
            <>
              <p>
                Run these commands in a JupyterLab or IDE terminal. Results
                appear above when the real-time processor is running. Kionga
                does not check the processor.
              </p>
              <CodeBlock>
                {
                  "python -m realtime.produce --demo fraud --count 5\npython -m realtime.produce --demo callcenter --count 2\npython -m realtime.produce --demo recommendations --count 2"
                }
              </CodeBlock>
              <button
                onClick={() =>
                  void navigator.clipboard.writeText(
                    "python -m realtime.produce --demo fraud --count 5",
                  )
                }
              >
                Copy fraud command
              </button>
            </>
          )}
        </section>
      </div>
    </State>
  );
}
