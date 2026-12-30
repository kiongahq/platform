"use client";
import { useRef, useState } from "react";
import { APIError, request, errorMessage } from "@/lib/api";
import { useQuery } from "@/hooks/useQuery";
import { type Entity } from "@/lib/types";
import { DataState, Modal, ResourceTable } from "@/features/shared/View";

const locations: Record<string, string> = {
  readable: "Files are listed and one was opened.",
  listed: "Something is listed, but no file was opened. Browse files to look inside.",
  empty: "The bucket exists, but nothing is under this prefix.",
  missing_bucket: "The object store has no bucket with this name.",
  access_denied: "The object store refused access. Its credentials may lack permission for this bucket.",
  unverified: "The object store could not be asked. Check storage setup, then try again.",
};

/** What a location answer means. An answer this console does not know is not a success. */
export const locationText = (state?: string) => locations[state || ""] || locations.unverified;

/** Checks each dataset's location on request. The table shows the answer under the row. */
export function useDatasetChecks() {
  const [found, setFound] = useState<Record<string, { text: string; state?: "busy" | "failed" }>>({});
  async function check(id: string) {
    const say = (text: string, state?: "busy" | "failed") => setFound((old) => ({ ...old, [id]: { text, state } }));
    say("Checking storage…", "busy");
    try {
      const location = await request<Entity>(`/api/v1/datasets/${encodeURIComponent(id)}/location`);
      say(locationText(location?.state), ["readable", "listed", "empty"].includes(location?.state) ? undefined : "failed");
    } catch (failure) {
      say(errorMessage(failure), "failed");
    }
  }
  return {
    button: (dataset: Entity) => <button aria-label={`Check location of ${dataset.name}`} disabled={found[dataset.id]?.state === "busy"}
      onClick={() => void check(dataset.id)}>Check location</button>,
    note: (id: string) => found[id] && <p role="status" className={`feedback${found[id].state === "failed" ? " error" : ""}`}>{found[id].text}</p>,
  };
}

/** Browses the files of one dataset. */
export function DatasetActions({ dataset }: { dataset: Entity }) {
  const [open, setOpen] = useState(false);
  return <>
    <button aria-label={`Browse files in ${dataset.name}`} onClick={() => setOpen(true)}>Browse files</button>
    {open && <Modal title={`Files in ${dataset.name}`} onClose={() => setOpen(false)}><DatasetFiles dataset={dataset} /></Modal>}
  </>;
}

function DatasetFiles({ dataset }: { dataset: Entity }) {
  const root: string = dataset.prefix || "";
  const [folder, setFolder] = useState(""), [file, setFile] = useState(""), [table, setTable] = useState<Entity | null>(null), [error, setError] = useState(""), [importing, setImporting] = useState(false);
  const latest = useRef(0);
  const base = `/api/v1/datasets/${encodeURIComponent(dataset.id)}`;
  const listing = useQuery<Entity>(`${base}/objects?prefix=${encodeURIComponent(folder)}`);
  const inside = (key: string) => key.startsWith(root) ? key.slice(root.length) : key;
  const files = (listing.data?.objects || []).filter((item: Entity) => !item.key.endsWith("/"));
  const folders: string[] = listing.data?.prefixes || [];
  function openFolder(next: string) {
    latest.current++;
    setFolder(next);
    setFile("");
    setTable(null);
    setError("");
  }
  async function preview(key: string) {
    const asked = ++latest.current;
    setFile(key);
    setTable(null);
    setError("");
    try {
      const next = await request<Entity>(`${base}/preview?key=${encodeURIComponent(key)}`);
      if (latest.current === asked) setTable(next);
    } catch (failure) {
      if (latest.current === asked) setError(errorMessage(failure));
    }
  }
  return <div className="stack">
    {dataset.can_import
      ? <ImportFile base={base} root={root} folder={folder} onBusy={setImporting} onSaved={name => { listing.reload(); preview(root + name); }} onUnsure={listing.reload} />
      : <p role="note">You can read this dataset but not add files. To import, ask an administrator for the dataset:Import permission on this project and bucket.</p>}
    {folder && <p><button disabled={importing} onClick={() => openFolder(folder.replace(/[^/]*\/$/, ""))}>Up one folder</button> {folder}</p>}
    <DataState loading={listing.loading} error={listing.error} onRetry={listing.reload}>
      {folders.map(prefix => <button key={prefix} disabled={importing} onClick={() => openFolder(inside(prefix))}>{inside(prefix)}</button>)}
      {files.length ? <ResourceTable
        rows={files.map((item: Entity) => ({ ...item, id: item.key, name: inside(item.key) }))}
        columns={[{ key: "name", label: "File" }, { key: "size", label: "Bytes" }]}
        actions={(item) => item.key.toLowerCase().endsWith(".csv")
          ? <button aria-label={`Preview ${item.name}`} onClick={() => preview(item.key)}>Preview</button>
          : <small>No table preview</small>}
      /> : !folders.length && <p>No files here.</p>}
    </DataState>
    {file && <section aria-label="File preview" aria-busy={!table && !error}>
      <h3>{inside(file)}</h3>
      {error ? <p role="alert">{error}</p> : !table ? <p>Reading file…</p> : <>
        <p>{table.partial
          ? `First ${table.rows.length} rows. Types are inferred from the first ${table.rows_read} rows, so later rows may differ.`
          : `All ${table.rows.length} rows. Types are inferred from the values.`}</p>
        <div className="table-scroll" tabIndex={0} role="region" aria-label="Scrollable preview"><table aria-label={`First rows of ${inside(file)}`}>
          <thead><tr>{table.columns.map((column: Entity) => <th key={column.name} scope="col">{column.name}<br /><small>{column.type}{column.empty > 0 && column.type !== "empty" ? `, ${column.empty} empty` : ""}</small></th>)}</tr></thead>
          <tbody>{table.rows.map((row: string[], index: number) => <tr key={index}>{row.map((value, cell) => <td key={cell}>{value}</td>)}</tr>)}</tbody>
        </table></div>
      </>}
    </section>}
  </div>;
}

const importLimit = 10 * 1024 * 1024;

/** Adds one CSV file to the folder that is open. The gateway checks the file and never replaces one. */
function ImportFile({ base, root, folder, onBusy, onSaved, onUnsure }: { base: string; root: string; folder: string; onBusy: (busy: boolean) => void; onSaved: (name: string) => void; onUnsure: () => void }) {
  const [file, setFile] = useState<File | null>(null), [name, setName] = useState(""), [status, setStatus] = useState(""), [error, setError] = useState(""), [busy, setBusy] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  function choose(next: File | null) {
    setStatus("");
    setError(next && next.size > importLimit ? "The file is larger than 10 MiB. Split it, or put it in the bucket with your storage tools." : "");
    setFile(next && next.size <= importLimit ? next : null);
    setName(next?.name || "");
  }
  async function send() {
    if (!file || busy) return;
    const target = folder + name;
    setBusy(true);
    onBusy(true);
    setError("");
    setStatus(`Importing ${target}…`);
    try {
      const saved = await request<Entity>(`${base}/files?name=${encodeURIComponent(target)}`, { method: "POST", file, headers: { "Content-Type": "text/csv" } });
      if (saved?.state !== "saved" || saved.key !== root + target) throw new Error("not confirmed");
      setStatus(`Saved ${target} with ${saved.rows} ${saved.rows === 1 ? "row" : "rows"}.`);
      setFile(null);
      setName("");
      if (input.current) input.current.value = "";
      onSaved(target);
    } catch (failure) {
      setStatus("");
      // Only an answer with a code comes from the gateway and says what happened.
      setError(failure instanceof APIError && failure.code ? errorMessage(failure)
        : `The answer was lost, so ${target} may or may not be saved. Check the file list before you try again.`);
      onUnsure();
    } finally {
      setBusy(false);
      onBusy(false);
    }
  }
  return <form aria-label="Import a CSV file" onSubmit={event => { event.preventDefault(); send(); }}>
    <label className="field">CSV file, up to 10 MiB<input ref={input} type="file" accept=".csv" disabled={busy} onChange={event => choose(event.target.files?.[0] || null)} /></label>
    <label className="field">Save as<input value={name} disabled={busy} onChange={event => setName(event.target.value)} /></label>
    <button disabled={!file || !name || busy}>Import file</button>
    <p role="status">{status}</p>
    {error && <p role="alert">{error}</p>}
  </form>;
}

const withheldReasons: Record<string, string> = {
  no_storage_allocation: "your account has no storage allocation. Ask an administrator for storage and access to the dataset bucket.",
  bucket_not_assigned: "in a bucket you were not given. Ask an administrator for access to the dataset bucket.",
  denied_by_policy: "an access policy stops you from listing the bucket. Ask an administrator to review it.",
};

/** Says that a project has datasets this person cannot open, and why, without naming them. */
export function WithheldDatasets({ data, project }: { data: Entity | null | undefined; project: string }) {
  const projects: Record<string, Record<string, number>> = data?.withheld || {};
  const counts: Record<string, number> = {};
  for (const [id, reasons] of Object.entries(projects))
    if (!project || id === project)
      for (const [reason, count] of Object.entries(reasons)) counts[reason] = (counts[reason] || 0) + count;
  return <>{Object.entries(counts).map(([reason, count]) => <p role="note" key={reason}>
    {count === 1 ? "1 more dataset is" : `${count} more datasets are`} registered here, but {withheldReasons[reason] || "you do not have access. Ask an administrator."}
  </p>)}</>;
}
