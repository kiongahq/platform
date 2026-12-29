import { useState, type ReactNode } from "react";
import { Feedback } from "@/features/shared/View";
import { request } from "@/lib/api";
import { statusText } from "@/lib/labels";
import { Select } from "@/components/ui/Select";
import { chunkCount, type Rag, type Base, type Source } from "./types";

const empty = "This file is empty. Choose a file with text in it.";

export function SourcePanel({saved, local, locked, writable, run, note, clear, setUploading, url}: {
  saved: Rag; local: Base[]; locked: boolean; writable: boolean;
  run: (place: string, label: string, op: () => Promise<void>) => Promise<void>;
  note: (place: string) => ReactNode; clear: (...places: string[]) => void;
  setUploading: (dirty: boolean) => void; url: string;
}) {
  const [target, edit] = useState<Source>();
  const [base, select] = useState("");
  const [name, rename] = useState("");
  const [text, update] = useState("");
  // A Word file goes to the gateway as is, in base64. The gateway extracts its text.
  const [word, attach] = useState("");
  const [problem, warn] = useState("");
  const [reading, read] = useState(false);
  const selected = target?.knowledge_base_id || (local.some(b => b.id === base) ? base : local[0]?.id);
  const sources = saved.sources || [];
  function edited() { warn(""); clear("add"); }
  function start(source?: Source) {
    edit(source); rename(source?.name || ""); update(""); attach(""); edited(); setUploading(!!source);
  }
  async function load(file?: File) {
    if (!file) return;
    edited(); read(true); update(""); attach(""); setUploading(true);
    const refuse = (reason: string) => { setUploading(!!target || !!name); warn(reason); };
    try {
      if (/\.docx$/i.test(file.name)) {
        if (file.size > 2 * 1024 * 1024) throw Error();
        const bytes = new Uint8Array(await file.arrayBuffer());
        if (!bytes.length) return refuse(empty);
        let binary = "";
        for (let i = 0; i < bytes.length; i += 8192) binary += String.fromCharCode(...bytes.subarray(i, i + 8192));
        attach(btoa(binary)); rename(file.name);
        return;
      }
      if (file.size > 256 * 1024 || !/\.(md|txt|markdown|csv)$/i.test(file.name)) throw Error();
      const content = new TextDecoder("utf-8", {fatal: true}).decode(await file.arrayBuffer());
      if (content.includes("\0")) throw Error();
      if (!content.trim()) return refuse(empty);
      update(content); rename(file.name); setUploading(true);
    } catch {
      refuse("Choose a UTF-8 text, Markdown or CSV file up to 256 KiB, or a Word .docx file up to 2 MiB.");
    } finally { read(false); }
  }
  const path = (s: Source) => url + "/sources/" + encodeURIComponent(s.id);
  return <section className="panel action-form">
    <div className="toolbar">
      <h3>Sources</h3>
      {writable && !!sources.length && <button disabled={locked || !!target || !!text || !!word || reading} onClick={() =>
        void run("reindex", "Reindexing local sources…", async () => { await request(url + "/reindex", {method: "POST", body: {}}); })}>Reindex</button>}
    </div>
    {note("reindex")}
    {saved.message && <p role="status">{saved.message}</p>}
    {sources.map(s => <div key={s.id} className="rag-source">
      <strong>{s.name}</strong>
      {writable && <label><input type="checkbox" aria-label={"Include " + s.name} checked={s.enabled !== false}
        disabled={locked || !!target || !!text || !!word || !!name || reading} onChange={e => {
          const enabled = e.target.checked;
          void run("source:" + s.id, "Updating index…", async () => {
            await request(path(s) + "/selection", {method: "PUT", body: {enabled, revision: s.revision}});
          });
        }}/> Include in retrieval</label>}
      <p className="team-muted">{local.find(b => b.id === s.knowledge_base_id)?.name || s.knowledge_base_id} · revision {s.revision} · {statusText(s.status)} · {chunkCount(s.chunks)}</p>
      {s.message && <p>{s.message}</p>}
      {s.note && <p className="team-muted">{s.note}</p>}
      {writable && <div className="button-row">
        <button disabled={locked || !!target || !!text || !!word || !!name || reading} onClick={() => start(s)}>Replace</button>
        <button disabled={locked || !!target || !!text || !!word || reading} onClick={() => {
          if (window.confirm("Remove “" + s.name + "” and its indexed passages?")) void run("source:" + s.id, "Removing source…", async () => {await request(path(s), {method: "DELETE"});});
        }}>Remove</button>
      </div>}
      {note("source:" + s.id)}
    </div>)}
    {local.length < saved.knowledge_base_ids.length && <p className="team-muted">Update external sources and their embeddings in the original vector store.</p>}
    {writable && !!local.length && <fieldset className="action-form" disabled={locked || reading}>
      <legend>{target ? "Replace " + target.name : "Add local source"}</legend>
      <p className="team-muted">Paste text or select a UTF-8 file. CSV rows keep their column names if the first row holds unique names and every row has the same number of fields. An empty cell is kept as “(empty)”. Any other CSV is indexed as plain text, and the source then says why. Formulas are never evaluated. From a Word file only the body text is kept, without images, headers, footers, notes and comments. PDF is not supported. Up to eight sources, 256 KiB each and 512 KiB combined. Source contents are stored with this RAG. Separate words with spaces for local retrieval. A single unbroken passage over 16 KiB cannot be indexed.</p>
      <label className="field">Local knowledge base<Select disabled={!!target} value={selected} onChange={e => select(e.target.value)}>
        {local.map(b => <option key={b.id} value={b.id}>{b.name}</option>)}
      </Select></label>
      <label className="field">Text, Markdown, CSV or Word file<input type="file" accept=".txt,.md,.markdown,.csv,.docx" onChange={e => {
        void load(e.target.files?.[0]); e.target.value = "";
      }}/></label>
      <Feedback error={problem}/>
      <label className="field">Source name<input maxLength={120} value={name} onChange={e => {
        edited(); rename(e.target.value); setUploading(!!target || !!e.target.value || !!text || !!word);
      }}/></label>
      <label className="field">Source text<textarea rows={5} value={text} disabled={!!word} placeholder={word ? "The gateway reads the text from the Word file." : undefined} onChange={e => {
        edited(); update(e.target.value); setUploading(!!target || !!name || !!e.target.value);
      }}/></label>
      <div className="button-row">
        <button className="primary" disabled={!name.trim() || (!text.trim() && !word) || !selected || (!target && sources.length >= 8)} onClick={() =>
          void run("add", "Parsing and indexing…", async () => {
            const content = word ? {file: word} : {text};
            if (target) await request(path(target), {method: "PUT", body: {name, ...content, revision: target.revision}});
            else await request(url + "/sources", {method: "POST", body: {knowledge_base_id: selected, name, ...content}});
            start();
          })}>{target ? "Replace & index" : "Add & index"}</button>
        {(target || text || word || name) && <button onClick={() => start()}>Cancel source</button>}
      </div>
      {note("add")}
    </fieldset>}
  </section>;
}
