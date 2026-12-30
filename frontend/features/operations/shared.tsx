"use client";
import { StoragePath } from "@/components/ui/StoragePath";
import { Select } from "@/components/ui/Select";
import { Icon } from "@/components/ui/Icon";
import { CodeBlock } from "@/components/ui/CodeBlock";
import { CodeEditor } from "@/components/ui/CodeEditor";
import {
  useEffect,
  useId,
  useRef,
  useState,
  type ReactNode,
  type FormEvent,
} from "react";
import { APIError, request } from "@/lib/api";
import type { Identity } from "@/lib/types";
export type RecordData = Record<string, any>;
export type OperationsProps = {
  healthLabel?: string;
  view: string;
  identity: Identity;
  project: string;
  resource: string;
  onNavigate: (view: string, resource?: string) => void;
};
export const encode = encodeURIComponent;
export const services = [
  "overview",
  "projects",
  "pipelines",
  "functions",
  "applications",
  "models",
  "agents",
  "langflow",
  "features",
  "storage",
  "realtime",
  "catalog",
  "platform",
  "git",
  "workbench",
  "ide",
];
export const can = (identity: Identity, permission: string) =>
  identity.permissions?.[permission] === true;
export const admin = (identity: Identity) =>
  identity.roles?.some((role) => ["admin", "operator"].includes(role));
export const has = (identity: Identity, service: string) =>
  admin(identity) ||
  (identity.roles?.length > 0 && !identity.roles?.includes("user")) ||
  identity.services?.includes(service);
export const csv = (value: unknown) =>
  String(value || "")
    .split(/[\n,]/)
    .map((value) => value.trim())
    .filter(Boolean);
export const date = (value: unknown) =>
  value && !String(value).startsWith("0001")
    ? new Date(String(value)).toLocaleString()
    : "Not recorded";
export const items = (data: any): RecordData[] =>
  Array.isArray(data) ? data : data?.items || [];
export const scoped = (data: RecordData[], project: string) =>
  project
    ? data.filter((item) => item.project_id === project || item.id === project)
    : data;
/** The gateway's 409 answer for a feature that this install has not set up. */
export type NotConfigured = { message: string; steps: string[] };
const notConfigured = (error: unknown): NotConfigured | undefined =>
  error instanceof APIError && error.status === 409 && error.code === "not_configured"
    ? { message: error.message, steps: error.body.steps || [] }
    : undefined;
export function useResource<T = any>(path: string | null) {
  const [revision, refresh] = useState(0);
  const [state, setState] = useState<{
    data?: T;
    error: string;
    /** HTTP status of a failed request; undefined when no answer came. */
    status?: number;
    loading: boolean;
    notConfigured?: NotConfigured;
    /** Completed requests. Changes even when the same answer comes twice. */
    answers: number;
  }>({ error: "", loading: !!path, answers: 0 });
  useEffect(() => {
    if (!path) {
      setState({ error: "", loading: false, answers: 0 });
      return;
    }
    const controller = new AbortController();
    setState((old) => ({ ...old, error: "", status: undefined, loading: true }));
    request<T>(path, { signal: controller.signal })
      .then((data) =>
        setState((old) => ({
          data,
          error: "",
          loading: false,
          answers: old.answers + 1,
        })),
      )
      .catch((error) => {
        if (!controller.signal.aborted)
          setState((old) => ({
            ...old,
            error: error.message,
            status: error instanceof APIError ? error.status : undefined,
            loading: false,
            notConfigured: notConfigured(error),
            answers: old.answers + 1,
          }));
      });
    return () => controller.abort();
  }, [path, revision]);
  useEffect(() => {
    const update = () => refresh((value) => value + 1);
    window.addEventListener("kionga:refresh", update);
    return () => window.removeEventListener("kionga:refresh", update);
  }, []);
  return { ...state, reload: () => refresh((value) => value + 1) };
}
export function State({
  loading,
  error,
  empty,
  children,
  retry,
}: {
  loading?: boolean;
  error?: string;
  empty?: boolean;
  children: ReactNode;
  retry?: () => void;
}) {
  if (error)
    return (
      <div className="feedback error" role="alert">
        <p>{error}</p>
        {retry && <button onClick={retry}>Retry</button>}
      </div>
    );
  if (loading)
    return (
      <p className="loading" role="status">
        Loading…
      </p>
    );
  if (empty) return <p className="empty-state">No records found.</p>;
  return <>{children}</>;
}
/** A feature that is not set up. Only people who can set it up get the steps. */
export function NotConfiguredPanel({
  title,
  value,
  identity,
  onCheck,
  guide,
}: {
  title: string;
  value: NotConfigured;
  identity: Identity;
  /** Reads the state again, for somebody who has just set it up. */
  onCheck?: () => void;
  /** Where the steps are documented. */
  guide?: { href: string; label: string };
}) {
  const titleId = useId();
  return (
    <section className="panel" aria-labelledby={titleId}>
      <h2 id={titleId}>{title}</h2>
      <p>{value.message}</p>
      {!can(identity, "connections_write") ? (
        <p>Ask an administrator to set this up.</p>
      ) : (
        value.steps.length > 0 && (
          <>
            <p>To set this up:</p>
            <ol>
              {value.steps.map((step) => (
                <li key={step}>{step}</li>
              ))}
            </ol>
            {guide && (
              <p>
                The setup is documented in the{" "}
                <a href={guide.href} target="_blank" rel="noopener noreferrer">
                  {guide.label}
                </a>
                .
              </p>
            )}
          </>
        )
      )}
      {onCheck && (
        <button type="button" onClick={onCheck}>
          Check again
        </button>
      )}
    </section>
  );
}
export function Status({ value }: { value: unknown }) {
  return (
    <span
      className={`status status-${String(value || "unknown").replace(/[^a-z-]/gi, "")}`}
    >
      {String(value || "Unknown").replaceAll("_", " ")}
    </span>
  );
}
export function Detail({ value }: { value: unknown }) {
  return (
    <CodeBlock language="json">
      {JSON.stringify(value, null, 2) ?? "null"}
    </CodeBlock>
  );
}
export function Facts({ value }: { value: RecordData }) {
  return (
    <dl className="facts">
      {Object.entries(value).map(([label, v]) => {
        const scalarArray =
          Array.isArray(v) &&
          v.every((item) => item === null || typeof item !== "object");
        const structured = v !== null && typeof v === "object" && !scalarArray;
        const command =
          typeof v === "string" && /(?:command|script)$/.test(label);
        return (
          <div
            key={label}
            className={structured || command ? "fact-wide" : undefined}
          >
            <dt>{label.replaceAll("_", " ")}</dt>
            <dd>
              {command ? (
                <CodeBlock language="bash">{v}</CodeBlock>
              ) : scalarArray ? (
                <ul className="fact-values">
                  {v.map((item, index) => (
                    <li key={index}>{String(item)}</li>
                  ))}
                </ul>
              ) : structured ? (
                <details className="fact-structured">
                  <summary>View {label.replaceAll("_", " ")}</summary>
                  <Detail value={v} />
                </details>
              ) : typeof v === "string" && v.startsWith("s3://") ? (
                <StoragePath value={v} />
              ) : label.endsWith("_at") && v ? (
                date(v)
              ) : (
                String(v ?? "—")
              )}
            </dd>
          </div>
        );
      })}
    </dl>
  );
}
export function Modal({
  title,
  children,
  onClose,
}: {
  title: string;
  children: ReactNode;
  onClose: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const previous = document.activeElement as HTMLElement;
    dialog.current?.showModal();
    return () => {
      dialog.current?.close();
      previous?.focus?.();
    };
  }, []);
  return (
    <dialog
      ref={dialog}
      className="dialog"
      aria-label={title}
      onCancel={onClose}
      onClick={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <header className="page-header">
        <h2>{title}</h2>
        <button
          type="button"
          className="icon-button"
          onClick={onClose}
          aria-label={`Close ${title}`}
          title="Close"
        >
          <Icon name="close" />
        </button>
      </header>
      {children}
    </dialog>
  );
}
export type Field = {
  name: string;
  label: string;
  type?:
    | "text"
    | "number"
    | "password"
    | "url"
    | "textarea"
    | "select"
    | "checkbox"
    | "json"
    | "multiselect";
  required?: boolean;
  options?: { value: string; label: string; disabled?: boolean }[];
  /** Text, or a function of the current values for text that depends on them. */
  help?: string | ((values: RecordData) => string | undefined);
  min?: number;
  max?: number;
  readOnly?: boolean;
  /** For multiselect: values that one click adds to the selection. */
  suggestion?: { label: string; values: string[] };
  placeholder?: string;
  rows?: number;
};
export function Form({
  fields,
  initial = {},
  submit = "Save",
  onSubmit,
  onChange,
  children,
}: {
  fields: Field[];
  initial?: RecordData;
  submit?: string;
  onSubmit: (value: RecordData) => Promise<unknown>;
  onChange?: (value: RecordData) => void;
  children?: ReactNode;
}) {
  const formId = useId();
  const [values, setValues] = useState<RecordData>(initial),
    [error, setError] = useState(""),
    [details, setDetails] = useState<RecordData[]>([]),
    [busy, setBusy] = useState(false);
  useEffect(() => {
    setValues((previous) => {
      let next = previous;
      for (const field of fields) {
        if (field.type === "select" && previous[field.name] === undefined) {
          const first = field.options?.find((option) => !option.disabled);
          if (first) next = { ...next, [field.name]: first.value };
        }
      }
      return next;
    });
  }, [fields]);
  const update = (name: string, value: unknown) => {
    const next = { ...values, [name]: value };
    setValues(next);
    onChange?.(next);
  };
  const helpFor = (field: Field) =>
    typeof field.help === "function" ? field.help(values) : field.help;
  // The help sits inside the label, so name the input by the label text alone
  // and give the help as its description.
  const describe = (field: Field) =>
    helpFor(field)
      ? {
          "aria-labelledby": `${formId}-${field.name}-label`,
          "aria-describedby": `${formId}-${field.name}-help`,
        }
      : {};
  async function save(event: FormEvent) {
    event.preventDefault();
    setError("");
    setDetails([]);
    setBusy(true);
    try {
      const parsed = { ...values };
      for (const field of fields) {
        if (field.type === "select" && parsed[field.name] === undefined)
          parsed[field.name] =
            field.options?.find((option) => !option.disabled)?.value ?? "";
        if (field.type === "json")
          parsed[field.name] = JSON.parse(String(values[field.name] || "{}"));
        if (field.type === "number")
          parsed[field.name] = Number(values[field.name] || 0);
      }
      await onSubmit(parsed);
    } catch (e) {
      const failure = e as any;
      setError(failure.message);
      setDetails(failure.body?.details || failure.details || []);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form onSubmit={save} className="stack">
      <div className="form-grid">
        {fields.map((field) =>
          field.type === "json" ? (
            <div className="field full" key={field.name}>
              <label htmlFor={`${formId}-${field.name}`}>{field.label}</label>
              <CodeEditor
                id={`${formId}-${field.name}`}
                label={field.label}
                name={field.name}
                language="json"
                rows={field.rows || 8}
                value={values[field.name] ?? ""}
                required={field.required}
                readOnly={field.readOnly}
                placeholder={field.placeholder}
                onChange={(event) => update(field.name, event.target.value)}
              />
              {helpFor(field) && <small>{helpFor(field)}</small>}
            </div>
          ) : field.type === "multiselect" ? (
            <fieldset key={field.name} className="field full">
              <legend>{field.label}</legend>
              {field.suggestion && (
                <button
                  type="button"
                  disabled={field.readOnly}
                  onClick={() =>
                    update(field.name, [
                      ...new Set([
                        ...(values[field.name] || []),
                        ...field.suggestion!.values,
                      ]),
                    ])
                  }
                >
                  {field.suggestion.label}
                </button>
              )}
              <div className="checkbox-list">
                {field.options?.map((option) => (
                  <label key={option.value}>
                    <input
                      type="checkbox"
                      name={field.name}
                      value={option.value}
                      checked={(values[field.name] || []).includes(
                        option.value,
                      )}
                      disabled={field.readOnly || option.disabled}
                      onChange={(event) =>
                        update(
                          field.name,
                          event.target.checked
                            ? [...(values[field.name] || []), option.value]
                            : (values[field.name] || []).filter(
                                (value: string) => value !== option.value,
                              ),
                        )
                      }
                    />
                    {option.label}
                  </label>
                ))}
              </div>
              {helpFor(field) && <small>{helpFor(field)}</small>}
            </fieldset>
          ) : (
            <label
              className={field.type === "textarea" ? "field full" : "field"}
              key={field.name}
            >
              <span id={`${formId}-${field.name}-label`}>{field.label}</span>
              {field.type === "select" ? (
                <Select
                  {...describe(field)}
                  name={field.name}
                  value={values[field.name] ?? ""}
                  required={field.required}
                  disabled={field.readOnly}
                  onChange={(event) => update(field.name, event.target.value)}
                >
                  {field.options?.map((option) => (
                    <option
                      key={option.value}
                      value={option.value}
                      disabled={option.disabled}
                    >
                      {option.label}
                    </option>
                  ))}
                </Select>
              ) : field.type === "textarea" ? (
                <textarea
                  {...describe(field)}
                  name={field.name}
                  rows={field.rows || 5}
                  value={values[field.name] ?? ""}
                  required={field.required}
                  readOnly={field.readOnly}
                  spellCheck={true}
                  placeholder={field.placeholder}
                  onChange={(event) => update(field.name, event.target.value)}
                />
              ) : field.type === "checkbox" ? (
                <input
                  {...describe(field)}
                  type="checkbox"
                  name={field.name}
                  checked={!!values[field.name]}
                  onChange={(event) => update(field.name, event.target.checked)}
                />
              ) : (
                <input
                  {...describe(field)}
                  type={field.type || "text"}
                  name={field.name}
                  value={values[field.name] ?? ""}
                  required={field.required}
                  readOnly={field.readOnly}
                  min={field.min}
                  max={field.max}
                  placeholder={field.placeholder}
                  autoComplete={
                    field.type === "password" ? "new-password" : undefined
                  }
                  onChange={(event) => update(field.name, event.target.value)}
                />
              )}{" "}
              {helpFor(field) && (
                <small id={`${formId}-${field.name}-help`}>
                  {helpFor(field)}
                </small>
              )}
            </label>
          ),
        )}
      </div>
      {children}
      {error && (
        <div className="feedback error" role="alert">
          <p>{error}</p>
          {details.length > 0 && (
            <ul>
              {details.map((detail, index) => (
                <li key={index}>
                  <code>{detail.field}</code> {detail.message}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
      <div className="button-row">
        <button className="primary" disabled={busy} type="submit">
          {busy ? "Saving…" : submit}
        </button>
      </div>
    </form>
  );
}
export function Table({
  rows,
  columns,
  actions,
  rowKey,
}: {
  rows: RecordData[];
  columns: {
    key: string;
    label: string;
    render?: (row: RecordData) => ReactNode;
  }[];
  actions?: (row: RecordData) => ReactNode;
  rowKey?: (row: RecordData) => string;
}) {
  const occurrences = new Map<string, number>();
  const keys = rows.map((row, index) => {
    const identity =
      rowKey?.(row) ??
      JSON.stringify([
        row.id ?? row.name ?? row.key ?? row.subject ?? index,
        row.kind,
        row.version,
        row.project_id,
        row.namespace,
      ]);
    const occurrence = occurrences.get(identity) || 0;
    occurrences.set(identity, occurrence + 1);
    return `${identity}:${occurrence}`;
  });
  return (
    <div
      className="table-wrap"
      tabIndex={0}
      role="region"
      aria-label="Scrollable table"
    >
      <table className="data-table record-table" role="table">
        <thead role="rowgroup">
          <tr role="row">
            {columns.map((column) => (
              <th role="columnheader" key={column.key}>{column.label}</th>
            ))}
            {actions && <th role="columnheader" className="actions-column">Actions</th>}
          </tr>
        </thead>
        <tbody role="rowgroup">
          {rows.map((row, index) => (
            <tr role="row" key={keys[index]}>
              {columns.map((column) => (
                <td role="cell" key={column.key} data-label={column.label}>
                  {column.render ? (
                    column.render(row)
                  ) : typeof row[column.key] === "string" &&
                    row[column.key].startsWith("s3://") ? (
                    <StoragePath value={row[column.key]} />
                  ) : Array.isArray(row[column.key]) ? (
                    row[column.key].join(", ")
                  ) : row[column.key] && typeof row[column.key] === "object" ? (
                    <details>
                      <summary>View details</summary>
                      <Detail value={row[column.key]} />
                    </details>
                  ) : (
                    String(row[column.key] ?? "—")
                  )}
                </td>
              ))}
              {actions && (
                <td role="cell" className="record-actions">
                  <div className="button-row">{actions(row)}</div>
                </td>
              )}
            </tr>
          ))}
          {!rows.length && (
            <tr role="row">
              <td
                role="cell"
                colSpan={columns.length + (actions ? 1 : 0)}
                className="empty-state"
              >
                No records found.
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </div>
  );
}
export function useAction(reload?: () => void) {
  const [error, setError] = useState(""),
    [message, setMessage] = useState(""),
    [busy, setBusy] = useState(false);
  async function run(action: () => Promise<any>, success = "Saved.") {
    setError("");
    setMessage("");
    setBusy(true);
    try {
      const result = await action();
      setMessage(success);
      reload?.();
      return result;
    } catch (error) {
      setError((error as Error).message);
      throw error;
    } finally {
      setBusy(false);
    }
  }
  return {
    run,
    busy,
    error,
    message,
    feedback: (
      <>
        {error && (
          <p className="feedback error" role="alert">
            {error}
          </p>
        )}
        {message && (
          <p className="feedback" role="status">
            {message}
          </p>
        )}
      </>
    ),
  };
}
export const option = (value: string) => ({
  value,
  label: value.replaceAll("_", " "),
});
export const projectField = (projects: RecordData[]): Field => ({
  name: "project_id",
  label: "Project",
  type: "select",
  required: true,
  options: [
    { value: "", label: "Choose a project" },
    ...projects.map((project) => ({ value: project.id, label: project.name })),
  ],
});
