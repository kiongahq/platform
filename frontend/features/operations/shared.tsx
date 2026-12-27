"use client";
import { StoragePath } from "@/components/ui/StoragePath";
import { Select } from "@/components/ui/Select";
import { Icon } from "@/components/ui/Icon";
import { CodeBlock } from "@/components/ui/CodeBlock";
import { CodeEditor } from "@/components/ui/CodeEditor";
import {
  Fragment,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
  type FormEvent,
} from "react";
import { request } from "@/lib/api";
import { fieldLabel, isStateField, statusText } from "@/lib/labels";
import { Feedback, useHeldFocus } from "@/features/shared/View";
import { markShown, reportLateFailure, useOnScreen } from "@/lib/lateFailure";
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
/** Names projects from `/api/v1/project-options`. An id without a name stays an id. */
export const projectNames = (data: any) => {
  const names = new Map(items(data).map((item) => [item.id, item.name]));
  return (id: unknown): string => names.get(id) || String(id || "");
};
export function useResource<T = any>(path: string | null) {
  const [revision, refresh] = useState(0);
  const [state, setState] = useState<{
    data?: T;
    error: string;
    loading: boolean;
  }>({ error: "", loading: !!path });
  useEffect(() => {
    if (!path) {
      setState({ error: "", loading: false });
      return;
    }
    const controller = new AbortController();
    setState((old) => ({ ...old, error: "", loading: true }));
    request<T>(path, { signal: controller.signal })
      .then((data) => setState({ data, error: "", loading: false }))
      .catch((error) => {
        if (!controller.signal.aborted)
          setState((old) => ({ ...old, error: error.message, loading: false }));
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
export function Status({ value }: { value: unknown }) {
  return (
    <span
      className={`status status-${String(value || "unknown").replace(/[^a-z-]/gi, "")}`}
      data-state={String(value || "unknown")}
    >
      {statusText(value)}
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
            <dt>{fieldLabel(label)}</dt>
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
                  <summary>View {fieldLabel(label).toLowerCase()}</summary>
                  <Detail value={v} />
                </details>
              ) : typeof v === "string" && v.startsWith("s3://") ? (
                <StoragePath value={v} />
              ) : label.endsWith("_at") && v ? (
                date(v)
              ) : typeof v === "string" && isStateField(label) ? (
                <span className="fact-state">{statusText(v)}</span>
              ) : (
                String(v ?? "") || "—"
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
  help?: string;
  min?: number;
  max?: number;
  readOnly?: boolean;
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
  const formId = useId(),
    onScreen = useOnScreen();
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
    // The message described the values as they were sent. It no longer applies.
    setError("");
    setDetails([]);
    const next = { ...values, [name]: value };
    setValues(next);
    onChange?.(next);
  };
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
      if (!onScreen.current) reportLateFailure(failure);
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
              {field.help && <small>{field.help}</small>}
            </div>
          ) : field.type === "multiselect" ? (
            <fieldset key={field.name} className="field full">
              <legend>{field.label}</legend>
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
              {field.help && <small>{field.help}</small>}
            </fieldset>
          ) : (
            <label
              className={field.type === "textarea" ? "field full" : "field"}
              key={field.name}
            >
              <span>{field.label}</span>
              {field.type === "select" ? (
                <Select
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
                  type="checkbox"
                  name={field.name}
                  checked={!!values[field.name]}
                  onChange={(event) => update(field.name, event.target.checked)}
                />
              ) : (
                <input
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
              {field.help && <small>{field.help}</small>}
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
  note,
  rowKey,
}: {
  rows: RecordData[];
  columns: {
    key: string;
    label: string;
    render?: (row: RecordData) => ReactNode;
  }[];
  actions?: (row: RecordData) => ReactNode;
  /** Shown under a row, for what one of its actions reported. */
  note?: (row: RecordData) => ReactNode;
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
  const span = columns.length + (actions ? 1 : 0);
  return (
    <div
      className="table-wrap"
      tabIndex={0}
      role="region"
      aria-label="Scrollable table"
    >
      <table className="data-table">
        <thead>
          <tr>
            {columns.map((column) => (
              <th key={column.key}>{column.label}</th>
            ))}
            {actions && <th className="actions-column">Actions</th>}
          </tr>
        </thead>
        <tbody>
          {rows.map((row, index) => {
            const under = note?.(row);
            return <Fragment key={keys[index]}>
            <tr>
              {columns.map((column) => (
                <td key={column.key}>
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
                <td className="actions-column">
                  <div className="button-row">{actions(row)}</div>
                </td>
              )}
            </tr>
            {under && (
              <tr>
                <td className="row-note" colSpan={span}>{under}</td>
              </tr>
            )}
            </Fragment>;
          })}
          {!rows.length && (
            <tr>
              <td
                colSpan={span}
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
const NO_ERRORS: Record<string, string> = {};
/**
 * Runs a page's actions and keeps what each one reported.
 *
 * Give `run` the place of the control, such as a table row's id. Its failure then
 * shows only where the page puts `feedbackAt(place)`. A place keeps the result of
 * the action started there last. Disable controls that share a place while `busy`.
 *
 * Use `read` to open something without changing it. It shares the places, reports
 * only a failure, and says nothing once the person has left.
 *
 * `subject` names what the controls act on, such as the item a dialog shows. Once
 * it changes, or the component is gone, placed errors are gone. A failure of `run`
 * that has no place left goes to the notice above the page. Use `done` for a result that changes
 * the page: it is called only for the last such action, and only while its subject
 * is still on screen.
 */
export function useAction(reload?: () => void, subject = "") {
  const [errors, setErrors] = useState(NO_ERRORS),
    [page, setPage] = useState({ error: "", message: "" }),
    [pending, setPending] = useState<{ id: number; subject: string }[]>([]);
  const started = useRef(0),
    lastAt = useRef(new Map<string, number>()),
    lastRunAt = useRef(new Map<string, number>()),
    lastDone = useRef({ run: 0, read: 0 }),
    onScreen = useRef<string | null>(null);
  const busy = pending.some((item) => item.subject === subject);
  useHeldFocus(busy);
  useLayoutEffect(() => {
    onScreen.current = subject;
    return () => {
      onScreen.current = null;
      setErrors(NO_ERRORS);
    };
  }, [subject]);
  function begin(kind: "run" | "read", at: string, done: unknown) {
    const id = ++started.current;
    lastAt.current.set(at, id);
    if (kind === "run") lastRunAt.current.set(at, id);
    if (done) lastDone.current[kind] = id;
    setErrors(({ [at]: _, ...rest }) => rest);
    return id;
  }
  function show(failure: unknown, at: string) {
    const error = (failure as Error).message;
    markShown(failure);
    if (at) setErrors((old) => ({ ...old, [at]: error }));
    else setPage((old) => ({ ...old, error }));
  }
  async function run<T = any>(
    action: () => Promise<T>,
    success = "Saved.",
    at = "",
    done?: (result: T) => void,
  ): Promise<T> {
    const id = begin("run", at, done);
    setPage({ error: "", message: "" });
    setPending((old) => [...old, { id, subject }]);
    try {
      const result = await action();
      setPage((old) => ({ ...old, message: success }));
      reload?.();
      if (lastDone.current.run === id && onScreen.current === subject)
        done?.(result);
      return result;
    } catch (failure) {
      if (
        onScreen.current === subject &&
        (!at || lastRunAt.current.get(at) === id)
      )
        show(failure, at);
      else reportLateFailure(failure);
      throw failure;
    } finally {
      setPending((old) => old.filter((item) => item.id !== id));
    }
  }
  async function read<T = any>(
    action: () => Promise<T>,
    at: string,
    done: (result: T) => void,
  ): Promise<void> {
    const id = begin("read", at, done);
    try {
      const result = await action();
      if (lastDone.current.read === id && onScreen.current === subject)
        done(result);
    } catch (failure) {
      if (lastAt.current.get(at) === id && onScreen.current === subject)
        show(failure, at);
    }
  }
  return {
    run,
    read,
    busy,
    feedbackAt: (at: string) =>
      errors[at] ? <Feedback error={errors[at]} /> : null,
    feedback: (
      <>
        {page.error && (
          <p className="feedback error" role="alert">
            {page.error}
          </p>
        )}
        {page.message && (
          <p className="feedback" role="status">
            {page.message}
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
