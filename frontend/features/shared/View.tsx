"use client";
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
  type Ref,
} from "react";
import { APIError, errorMessage } from "@/lib/api";
import { holdFailure, releaseFailure, reportLateFailure, useOnScreen } from "@/lib/lateFailure";
import { statusText } from "@/lib/labels";
import type { Entity, Identity } from "@/lib/types";
export type ViewProps = {
  projectOptions?: Entity[];
  view: string;
  identity: Identity;
  project: string;
  resource: string;
  onNavigate: (view: string, resource?: string) => void;
};
export function Feedback({
  error,
  message,
  details = [],
  ref,
}: {
  error?: string;
  message?: string;
  /** What the server said about single fields. */
  details?: Entity[];
  ref?: Ref<any>;
}) {
  if (error && details.length)
    return (
      <div className="feedback error" role="alert" ref={ref}>
        <p>{error}</p>
        <ul>
          {details.map((detail, index) => (
            <li key={index}>
              <code>{detail.field}</code> {detail.message}
            </li>
          ))}
        </ul>
      </div>
    );
  return error || message ? (
    <p
      className={`feedback${error ? " error" : ""}`}
      role={error ? "alert" : "status"}
      ref={ref}
    >
      {error || message}
    </p>
  ) : null;
}
/** What a whole page reports after an action, such as "Saved.". It floats at the foot
 * of the window, so it is seen wherever the page is scrolled to, and it moves neither
 * the page nor the focus. It stays until it is dismissed or replaced. */
export function PageNotice({
  message,
  onDismiss,
  ref,
}: {
  message?: string;
  onDismiss: () => void;
  ref?: Ref<any>;
}) {
  const from = useRef<Element | null>(null);
  return message ? (
    <div className="feedback page-notice" ref={ref}>
      <p role="status">{message}</p>
      <button
        type="button"
        onFocus={(event) => {
          from.current = event.relatedTarget;
        }}
        onClick={() => {
          // The button goes, so the keyboard returns to where it was.
          if (from.current instanceof HTMLElement) from.current.focus({ preventScroll: true });
          onDismiss();
        }}
      >
        Dismiss
      </button>
    </div>
  ) : null;
}
type Note = {
  place: string;
  error?: string;
  message?: string;
  details?: Entity[];
  failure?: unknown;
  /** What was on screen when it was reported. A message takes it when it first shows. */
  subject?: string;
};
/** One message where it belongs. It says so once the person can see it. */
function Place({
  note,
  onShown,
  onDismiss,
}: {
  note: Note;
  onShown: (note: Note) => void;
  /** Given for a message about the whole page. An error keeps its place. */
  onDismiss?: () => void;
}) {
  const element = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    if (!element.current?.closest("[hidden]")) onShown(note);
  }, [note]);
  return onDismiss && note.message ? (
    <PageNotice message={note.message} onDismiss={onDismiss} ref={element} />
  ) : (
    <Feedback error={note.error} message={note.message} details={note.details} ref={element} />
  );
}
/** Messages shown beside the action they are about. Each place on a page holds
 * its own, so one part never hides or clears what another part reported.
 *
 * A failure is never lost. When its place is not on screen, because a tab, a
 * dialog or the page is gone, it goes to the notice above every page. It goes there
 * as well when something replaces it before it could be seen.
 *
 * `subject` names what the places are about, such as the item a dialog shows. Its
 * messages end when it changes. */
export function usePlacedFeedback(subject = "") {
  const [notes, setNotes] = useState<Record<string, Note>>({});
  const latest = useRef(notes),
    unseen = useRef(new Set<Note>()),
    current = useRef<string | null>(null);
  function write(next: Record<string, Note>) {
    latest.current = next;
    setNotes(next);
  }
  function keep(wanted: (note: Note) => boolean) {
    const all = Object.entries(latest.current),
      kept = all.filter(([, note]) => wanted(note));
    if (kept.length < all.length) write(Object.fromEntries(kept));
  }
  function withdraw(note: Note) {
    unseen.current.delete(note);
    keep((item) => item !== note);
  }
  function giveUp(note: Note) {
    withdraw(note);
    releaseFailure(note.failure);
    reportLateFailure(note.failure);
  }
  function shown(note: Note) {
    unseen.current.delete(note);
    note.subject ??= subject;
  }
  useLayoutEffect(() => {
    current.current = subject;
    return () => {
      current.current = null;
    };
  }, [subject]);
  // Runs after the places of the same render have said what they show.
  useLayoutEffect(() => {
    if (notes !== latest.current) return;
    [...unseen.current].forEach(giveUp);
    keep((note) => note.subject === undefined || note.subject === subject);
  }, [notes, subject]);
  useLayoutEffect(() => () => [...unseen.current].forEach(giveUp), []);
  return {
    fail(place: string, failure: unknown, details?: Entity[]) {
      if (current.current !== subject) {
        reportLateFailure(failure);
        return;
      }
      const error = typeof failure === "string" ? failure : errorMessage(failure);
      const note = { place, error, details, failure, subject };
      unseen.current.add(note);
      holdFailure(failure, () => withdraw(note));
      write({ ...latest.current, [place]: note });
    },
    say(place: string, message: string) {
      if (current.current === subject)
        write({ ...latest.current, [place]: { place, message } });
    },
    /** Without a place, clears every message. */
    clear: (...places: string[]) =>
      keep((note) => places.length > 0 && !places.includes(note.place)),
    /** `onPage` floats a message, for a place that can be out of view. */
    at(place: string, onPage = false) {
      const note = notes[place];
      return note && (note.subject === undefined || note.subject === subject) ? (
        <Place note={note} onShown={shown} onDismiss={onPage ? () => withdraw(note) : undefined} />
      ) : null;
    },
  };
}
export type PlacedFeedback = ReturnType<typeof usePlacedFeedback>;
/** A control that is disabled while its action runs loses keyboard focus. Give
 * it back afterwards, unless the person has moved on to something else. */
export function useHeldFocus(busy: boolean) {
  const held = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (busy) {
      held.current = document.activeElement as HTMLElement | null;
      return;
    }
    const control = held.current;
    held.current = null;
    if (
      control?.isConnected &&
      (!document.activeElement || document.activeElement === document.body)
    )
      control.focus({ preventScroll: true });
  }, [busy]);
}
/** The fields of a form. While `busy` they take no input, so the screen keeps showing
 * what was sent and nothing typed in the meantime is lost when the answer closes or
 * reloads the form. The layout ignores this element. */
export function FormLock({ busy, children }: { busy: boolean; children: ReactNode }) {
  return <fieldset className="form-lock" disabled={busy}>{children}</fieldset>;
}
/** Keys for a list whose rows can be removed and have nothing that names them. A key
 * by position would hand what a removed row holds on screen to the next row. */
export function useRowKeys(length: number) {
  const keys = useRef<number[]>([]),
    next = useRef(0);
  while (keys.current.length < length) keys.current.push(next.current++);
  keys.current.length = length;
  return {
    at: (index: number) => keys.current[index],
    /** Call it together with the change that removes the row. */
    remove: (index: number) => void keys.current.splice(index, 1),
    /** Other content takes the place of the whole list. */
    reset: () => void (keys.current = []),
  };
}
export function DataState({
  loading,
  error,
  empty,
  onRetry,
  children,
}: {
  /** Nothing to show yet. A reload keeps the content, so pass `loading && !data`. */
  loading: boolean;
  error?: string;
  empty?: boolean;
  onRetry?: () => void;
  children: ReactNode;
}) {
  if (error)
    return (
      <div className="feedback error" role="alert">
        <p>{error}</p>
        {onRetry && <button type="button" onClick={onRetry}>Retry</button>}
      </div>
    );
  if (loading)
    return (
      <div className="loading-state" role="status" aria-label="Loading">
        <span>Loading…</span>
      </div>
    );
  if (empty) return <p className="empty-state">No items to show.</p>;
  return <>{children}</>;
}
export function Status({ value }: { value?: unknown }) {
  return (
    <span className="status" data-state={String(value || "unknown")}>
      {statusText(value)}
    </span>
  );
}
export function Detail({ value }: { value: unknown }) {
  return (
    <details className="resource-detail">
      <summary>Details</summary>
      <CodeBlock language="json">
        {JSON.stringify(value, null, 2) ?? "null"}
      </CodeBlock>
    </details>
  );
}
export type Field = {
  name: string;
  label: string;
  type?:
    | "text"
    | "number"
    | "password"
    | "textarea"
    | "select"
    | "checkbox"
    | "json"
    | "datetime-local"
    | "url";
  required?: boolean;
  value?: any;
  placeholder?: string;
  help?: string;
  min?: number;
  max?: number;
  step?: string;
  options?: Array<string | { value: string; label: string }>;
  disabled?: boolean;
};
export function ActionForm({
  title,
  fields,
  initial = {},
  submit = "Save",
  done = "Saved.",
  onSubmit,
  onDone,
  onCancel,
  id,
  children,
  actions,
}: {
  title?: string;
  fields: Field[];
  initial?: Entity;
  submit?: string;
  /** Shown after a successful submit. Empty when the caller reports the outcome. */
  done?: string;
  onSubmit: (value: Entity) => Promise<unknown>;
  /** What follows on screen, such as closing the dialog. It gets the answer of
   * `onSubmit`, and is not called once the person has left this form. */
  onDone?: (result: any) => void;
  onCancel?: () => void;
  id?: string;
  children?: ReactNode;
  /** Buttons beside the submit button. Each needs type="button". */
  actions?: ReactNode;
}) {
  const [busy, setBusy] = useState(false),
    [errors, setErrors] = useState<Entity>({});
  const notes = usePlacedFeedback(),
    onScreen = useOnScreen();
  useHeldFocus(busy);
  /** Drop what the last save said about a field as soon as that field changes. */
  function edited(event: FormEvent<HTMLFormElement>) {
    const { name } = event.target as HTMLInputElement;
    notes.clear();
    setErrors(({ [name]: _corrected, ...rest }) => rest);
  }
  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const data = new FormData(form);
    const value: Entity = {};
    try {
      for (const field of fields) {
        const raw = data.get(field.name);
        if (field.disabled) {
          value[field.name] = initial[field.name] ?? field.value;
          continue;
        }
        value[field.name] =
          field.type === "number"
            ? raw === ""
              ? 0
              : Number(raw)
            : field.type === "checkbox"
              ? data.has(field.name)
              : field.type === "json"
                ? JSON.parse(String(raw || "{}"))
                : String(raw ?? "");
      }
      setBusy(true);
      notes.clear();
      setErrors({});
      const result = await onSubmit(value);
      notes.say("", done);
      if (onScreen.current) onDone?.(result);
    } catch (failure) {
      notes.fail("", failure);
      if (failure instanceof APIError)
        setErrors(failure.body.fields || failure.body.details || {});
    } finally {
      setBusy(false);
    }
  }
  return (
    <form id={id} className="action-form" onSubmit={save} onChange={edited} aria-busy={busy}>
      {title && <h2>{title}</h2>}
      <div className="form-grid">
        {fields.map((field) => {
          const value = initial[field.name] ?? field.value ?? "";
          const common = {
            name: field.name,
            id: `${id || "form"}-${field.name}`,
            required: field.required,
            disabled: busy || field.disabled,
            "aria-invalid": !!errors[field.name],
            "aria-describedby": field.help
              ? `${id || "form"}-${field.name}-help`
              : undefined,
          };
          if (field.type === "json")
            return (
              <div className="field field-wide" key={field.name}>
                <label htmlFor={common.id}>{field.label}</label>
                <CodeEditor
                  {...common}
                  label={field.label}
                  language="json"
                  rows={8}
                  defaultValue={
                    typeof value === "object"
                      ? JSON.stringify(value, null, 2)
                      : String(value)
                  }
                  placeholder={field.placeholder}
                />
                {field.help && (
                  <small id={common["aria-describedby"]}>{field.help}</small>
                )}
                {errors[field.name] && (
                  <small role="alert">{String(errors[field.name])}</small>
                )}
              </div>
            );
          return (
            <label
              className={`field${field.type === "textarea" ? " field-wide" : ""}`}
              key={field.name}
              htmlFor={common.id}
            >
              <span>{field.label}</span>
              {field.type === "select" ? (
                <Select {...common} defaultValue={String(value)}>
                  {field.options?.map((option) => {
                    const item =
                      typeof option === "string"
                        ? { value: option, label: option }
                        : option;
                    return (
                      <option key={item.value} value={item.value}>
                        {item.label}
                      </option>
                    );
                  })}
                </Select>
              ) : field.type === "textarea" ? (
                <textarea
                  {...common}
                  rows={3}
                  defaultValue={
                    typeof value === "object"
                      ? JSON.stringify(value, null, 2)
                      : String(value)
                  }
                  placeholder={field.placeholder}
                  spellCheck={true}
                />
              ) : field.type === "checkbox" ? (
                <input {...common} type="checkbox" defaultChecked={!!value} />
              ) : (
                <input
                  {...common}
                  type={field.type || "text"}
                  defaultValue={String(value)}
                  min={field.min}
                  max={field.max}
                  step={field.step}
                  placeholder={field.placeholder}
                />
              )}
              {field.help && (
                <small id={common["aria-describedby"]}>{field.help}</small>
              )}
              {errors[field.name] && (
                <small role="alert">{String(errors[field.name])}</small>
              )}
            </label>
          );
        })}
      </div>
      {children}
      {notes.at("")}
      <div className="button-row">
        {onCancel && (
          <button type="button" onClick={onCancel}>
            Cancel
          </button>
        )}
        <button
          className="primary"
          type="submit"
          disabled={busy || fields.every((field) => field.disabled)}
        >
          {busy ? "Saving…" : submit}
        </button>
        {actions}
      </div>
    </form>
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
  const titleId = useId();
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dialog = ref.current;
    const previous = document.activeElement as HTMLElement;
    dialog?.showModal();
    dialog?.querySelector<HTMLElement>("[data-initial-focus]")?.focus();
    return () => {
      dialog?.close();
      previous?.focus();
    };
  }, []);
  return (
    <dialog
      ref={ref}
      aria-labelledby={titleId}
      className="dialog"
      onCancel={(event) => {
        event.preventDefault();
        onClose();
      }}
    >
      <header className="toolbar">
        <h2 id={titleId}>{title}</h2>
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
/** A name with the time of creation is one record. The name alone can belong to another one after a reload. */
export const createdAs = (row: Entity) => (row.name && row.created_at ? JSON.stringify([row.name, row.version, row.created_at]) : null);
/**
 * What open details go by: the id of a row, or null where it has none. An empty one names nothing. Without an id that
 * is its own nothing tells which record was opened, so the content decides. Details then
 * close when a row changes, and never move to another record.
 */
export function detailKeys(rows: Entity[], ids: (string | null)[]) {
  const unique = (id: string | null) => !!id && ids.indexOf(id) === ids.lastIndexOf(id);
  const seen = new Map<string, number>();
  return rows.map((row, index) => {
    const key = unique(ids[index]) ? ids[index]! : JSON.stringify([ids[index], row]),
      earlier = seen.get(key) || 0;
    seen.set(key, earlier + 1);
    return `${key}:${earlier}`;
  });
}
/**
 * The details of a table's rows. A button in the row opens them in a full-width row
 * below it, so the row's own cells keep their place and size.
 */
export function useRowDetails() {
  const id = useId(),
    [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  const domId = (key: string) => `${id}-${encodeURIComponent(key)}`;
  return {
    button: (key: string, label = "Details") => (
      <button
        type="button"
        className="details-toggle"
        aria-expanded={open.has(key)}
        aria-controls={open.has(key) ? domId(key) : undefined}
        onClick={() =>
          setOpen((old) => {
            const next = new Set(old);
            if (!next.delete(key)) next.add(key);
            return next;
          })
        }
      >
        {label}
      </button>
    ),
    row: (key: string, columns: number, content: () => ReactNode) =>
      open.has(key) && (
        // What is open inside belongs to this record too, so another one starts anew.
        <tr role="row" key={key}>
          <td role="cell" id={domId(key)} className="row-details" colSpan={columns}>
            <div>{content()}</div>
          </td>
        </tr>
      ),
  };
}
export function ResourceTable({
  rows,
  columns,
  actions,
  details,
  note,
  rowKey,
  empty = "No items to show.",
}: {
  rows: Entity[];
  /** What it means that there are no rows, and what to do about it. */
  empty?: string;
  columns: Array<{
    key: string;
    label: string;
    render?: (row: Entity) => ReactNode;
  }>;
  actions?: (row: Entity) => ReactNode;
  /** What the "Details" button of a row opens below it. */
  details?: (row: Entity) => ReactNode;
  /** Shown under a row, for what one of its actions reported. */
  note?: (row: Entity) => ReactNode;
  /** What tells a row without an id apart. Its place is no name: a new row on top takes it. */
  rowKey?: (row: Entity) => string;
}) {
  const more = useRowDetails();
  const last = actions || details,
    span = columns.length + (last ? 1 : 0);
  // A name can occur twice, as with the versions of a prompt. The version keeps what is
  // open in a row with that row when another one goes.
  const seen = new Map<string, number>();
  const names = rows.map((row) =>
    rowKey ? rowKey(row) : row.id ? String(row.id) : row.name ? JSON.stringify([row.name, row.version, row.created_at]) : null);
  const opened = detailKeys(rows, rows.map((row) => (rowKey ? rowKey(row) : row.id ? String(row.id) : createdAs(row))));
  const keys = rows.map((_row, index) => {
    const name = names[index] ?? String(index),
      earlier = seen.get(name) || 0;
    seen.set(name, earlier + 1);
    return `${name}:${earlier}`;
  });
  return (
    <div
      className="table-scroll"
      tabIndex={0}
      role="region"
      aria-label="Scrollable table"
    >
      <table className="data-table record-table" role="table">
        <thead role="rowgroup">
          <tr role="row">
            {columns.map((column) => (
              <th role="columnheader" key={column.key} scope="col">
                {column.label}
              </th>
            ))}
            {last && (
              <th role="columnheader" className="actions-column" scope="col">
                Actions
              </th>
            )}
          </tr>
        </thead>
        <tbody role="rowgroup">
          {rows.map((row, i) => {
            const under = note?.(row);
            return <Fragment key={keys[i]}>
            <tr role="row">
              {columns.map((column) => (
                <td role="cell" key={column.key} data-label={column.label}>
                  {column.render
                    ? column.render(row)
                    : typeof row[column.key] === "object"
                      ? JSON.stringify(row[column.key])
                      : String(row[column.key] ?? "—")}
                </td>
              ))}
              {last && (
                <td role="cell" className="record-actions actions-column">
                  <div className="button-row">
                    {actions?.(row)}
                    {details && more.button(opened[i])}
                  </div>
                </td>
              )}
            </tr>
            {under && (
              <tr role="row">
                <td role="cell" className="row-note" colSpan={span}>{under}</td>
              </tr>
            )}
            {details && more.row(opened[i], span, () => details(row))}
            </Fragment>;
          })}
          {!rows.length && (
            <tr role="row">
              <td
                role="cell"
                colSpan={span}
                className="empty-state"
              >
                {empty}
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </div>
  );
}
