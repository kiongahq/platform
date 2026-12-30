"use client";
import { Fragment, useEffect, useId, useState } from "react";
import { useQuery } from "@/hooks/useQuery";
import { useUnsaved } from "@/hooks/useUnsaved";
import { request, errorMessage } from "@/lib/api";
import { useOnScreen } from "@/lib/lateFailure";
import { DataState, Feedback, useHeldFocus, usePlacedFeedback, type ViewProps } from "@/features/shared/View";
import { ProjectField } from "@/features/teams/shared";
import { Icon } from "@/components/ui/Icon";
import { Select } from "@/components/ui/Select";
import { statusText } from "@/lib/labels";
import { SourcePanel } from "./SourcePanel";
import { chunkCount, type Base, type Config, type Library, type Rag, type Settings, type Result } from "./types";

const path = "/api/v1/rags";
const route = (id: string) => path + "/" + encodeURIComponent(id);

export function RagsView(props: ViewProps) {
  return <LibraryView key={JSON.stringify([props.identity.subject, props.project])} {...props}/>;
}

function LibraryView({project, identity, resource, projectOptions}: ViewProps) {
  const {data, error, loading, reload, status} = useQuery<Library>(path, { lockOnReload: true });
  const [active, setActive] = useState(resource);
  useEffect(() => setActive(resource), [resource]);
  function open(id: string) {
    const url = new URL(window.location.href);
    if (id) url.searchParams.set("resource",id);
    else url.searchParams.delete("resource");
    window.history.replaceState(window.history.state, "", url);
    setActive(id);
  }
  const [snapshot, remember] = useState<Library>();
  const writable = identity.roles.some(role => ["admin", "operator", "engineer", "user"].includes(role));
  const visible = (library?: Library) => (library?.items || []).filter(r => !project || project === r.project_id);
  const items = visible(data);
  const available = data && (active === "new" || items.some(item => item.id === active));
  // Preserve mounted form state through session renewal and incomplete
  // refreshes. Never use the fallback to run actions or populate the list.
  useEffect(() => {
    if (!active) remember(undefined);
    else if (available) remember(data);
  }, [active, available, data]);
  const library = available ? data : snapshot;
  const saved = visible(library).find(r => r.id === active);
  if (active && library && (saved || active === "new")) {
    const restricted = !available && (!error || (status !== undefined && status < 500));
    return <>
      {!available && <div role="alert">
        Refresh failed. Your edits are held in this tab. Check your session and access. {error}
        <button disabled={loading} onClick={reload}>Retry refresh</button>
        <button onClick={() => {if (window.confirm("Discard unsaved changes?")) open("");}}>Close editor</button>
      </div>}
      <div hidden={restricted}>
        <Editor key={active} library={library} saved={saved} project={project} writable={writable}
          open={open} reload={reload} refreshing={loading || !available}/>
      </div>
    </>;
  }
  if (!data) return <DataState loading={loading} error={error} onRetry={reload}>{null}</DataState>;
  return <div className="resource-detail rag-view">
    <div className="toolbar">
      <p>Build a retrieval-augmented generation (RAG) assistant that answers from selected passages.</p>
      {writable && <button className="primary" onClick={() => open("new")}><Icon name="plus"/>New RAG</button>}
    </div>
    {active && !loading && !available && <p role="alert">This RAG is unavailable in the selected project. Check the link and your access.</p>}
    {!items.length && <div className="empty-state">
      <h2>Start with a knowledge base</h2>
      <p>{writable ? "Create a local base, add a text, Markdown, CSV or Word source, then ask a question. Extractive answers need no model." : "No RAGs are available in this project."}</p>
    </div>}
    {items.map(r => <section key={r.id} className="panel toolbar rag-card">
      <div><h2>{r.name}</h2><p className="team-muted">{projectOptions?.find(item => item.id === r.project_id)?.name || r.project_id} · {r.settings.mode} · {chunkCount(r.chunks, "local ")} · {statusText(r.status)}</p></div>
      <button aria-label={"Open " + r.name} onClick={() => open(r.id)}>Open</button>
    </section>)}
  </div>;
}

function Editor({library, saved, project, writable, open, reload, refreshing}: {
  library: Library; saved?: Rag; project: string; writable: boolean;
  open: (id: string) => void; reload: () => void; refreshing: boolean;
}) {
  const [draft, setDraft] = useState<Config>();
  const [baseName, setBaseName] = useState("");
  const [busy, setBusy] = useState("");
  const [busyAt, setBusyAt] = useState("");
  // One message per part of the page, shown beside the action it is about.
  const notes = usePlacedFeedback();
  // Once this editor is gone, the address belongs to another page.
  const onScreen = useOnScreen();
  const [question, ask] = useState("");
  const [result, show] = useState<Result>();
  const [uploading, setUploading] = useState(false);
  // Where the last action was started: the test panel is far below the top of the page.
  const dirty = !!draft || !!baseName || uploading;
  useUnsaved(dirty);
  const config: Config = draft ?? (saved ? {
    name: saved.name, project_id: saved.project_id, knowledge_base_ids: saved.knowledge_base_ids,
    settings: saved.settings, revision: saved.revision,
  } : {project_id: project, name: "", knowledge_base_ids: [], settings: library.defaults});
  const ids = config.knowledge_base_ids || [];
  const bases = (library.bases || []).filter(b => b.project_id === config.project_id);
  const local = bases.filter(b => ids.includes(b.id) && b.backend === "local");
  const settings = config.settings;
  const change = (patch: Partial<Config>) => { notes.clear("editor"); setDraft({...config, ...patch}); show(undefined); };
  const tune = (patch: Partial<Settings>) => change({settings: {...settings, ...patch}});
  const locked = !!busy || refreshing;
  useHeldFocus(locked);
  const unavailable = settings.mode === "model" && !library.model_available;
  const changed = draft && saved && saved.revision !== draft.revision;
  const note = (place: string) => busy && busyAt === place
    ? <><Feedback message={busy}/><progress aria-label={busy}/></> : notes.at(place);
  async function run(place: string, label: string, op: () => Promise<void>, refresh = true) {
    if (locked) return;
    setBusy(label); setBusyAt(place); notes.clear(place); show(undefined);
    try {
      await op();
      // New settings or sources can change what happened to the last question.
      if (!place.startsWith("base")) notes.clear("question");
    }
    catch (e) { notes.fail(place, errorMessage(e)); }
    finally { setBusy(""); if (refresh) reload(); }
  }
  function save() {
    if (!config.project_id || !config.name.trim() || !ids.length) {
      notes.fail("editor", "Select a project, enter a name and choose at least one knowledge base."); return;
    }
    void run("editor", "Saving and indexing…", async () => {
      const data = await request<Rag>(saved ? route(saved.id) : path, {
        method: saved ? "PUT" : "POST",
        body: {...config, settings: {...settings, blocked_terms: terms(settings)}},
      });
      setDraft(undefined); if (onScreen.current) open(data.id);
    });
  }
  function test(kind: "preview" | "query") {
    if (!saved) return;
    void run("question", kind === "preview" ? "Rendering preview…" : "Retrieving evidence…", async () => {
      const response = await request<Result>(route(saved.id) + "/" + kind, {method: "POST", body: {
        question, ...(kind === "preview" && {settings: {...settings, blocked_terms: terms(settings)}}),
      }});
      show(response);
    }, false);
  }
  return <div className="resource-detail rag-view" aria-busy={!!busy}>
    <div className="toolbar">
      <button disabled={!!busy} onClick={() => { if (!dirty || window.confirm("Discard unsaved changes?")) open(""); }}>All RAGs</button>
      <h2>{saved?.name || "New RAG"}</h2>
      {saved && <span className="team-muted">Revision {saved.revision} · {statusText(saved.status)} · {chunkCount(saved.chunks, "local ")}</span>}
    </div>
    {!writable && <p>Read-only access</p>}
    <div className="rag-layout">
      <div className="resource-detail">
        <fieldset disabled={locked || !writable || uploading} className="panel action-form">
          <legend>Identity &amp; knowledge</legend>
          <div className="form-grid">
            <ProjectField id="rag-project" disabled={!!saved || !!project} value={config.project_id} onChange={project_id => {
              change({project_id, knowledge_base_ids: []}); setBaseName("");
            }}/>
            <label className="field">RAG name<input required maxLength={80} value={config.name} onChange={e => change({name: e.target.value})}/></label>
          </div>
          <p className="team-muted">Choose up to eight bases. Local sources belong only to this RAG. External bases search pre-indexed content with configured embeddings.</p>
          {bases.map(b => <Fragment key={b.id}><div className="rag-base">
            <label className="rag-option"><input type="checkbox" checked={ids.includes(b.id)}
              disabled={ids.includes(b.id) ? saved?.sources?.some(s => s.knowledge_base_id === b.id) : ids.length >= 8 || (b.backend !== "local" && !library.embedding_available)}
              onChange={e => change({knowledge_base_ids: e.target.checked ? [...ids, b.id] : ids.filter(id => id !== b.id)})}/>
              {b.name} · {b.backend}{b.backend !== "local" && !library.embedding_available && " · Embeddings unavailable"}
            </label>
            {b.backend === "local" && !ids.includes(b.id) && !saved?.knowledge_base_ids.includes(b.id) &&
              <button onClick={() => {
                if (window.confirm("Delete the unused local base “" + b.name + "” from this project?")) void run("base:" + b.id, "Deleting base…", async () => {
                  await request(path + "/bases/" + encodeURIComponent(b.id), {method: "DELETE"});
                });
              }}>Delete base</button>}
          </div>{note("base:" + b.id)}</Fragment>)}
          {saved?.sources?.length ? <small>Remove a base’s sources before deselecting it.</small> : null}
          {writable && <div className="rag-inline">
            <label className="field">New local base<input placeholder="e.g. Team handbook" maxLength={80} value={baseName} onChange={e => { notes.clear("base"); setBaseName(e.target.value); }}/></label>
            <button disabled={!config.project_id || !baseName.trim() || ids.length >= 8} onClick={() => void run("base", "Creating base…", async () => {
              const b = await request<Base>(path + "/bases", {method: "POST", body: {name: baseName, project_id: config.project_id}});
              change({knowledge_base_ids: [...ids, b.id]}); setBaseName("");
            })}>Create &amp; select</button>
          </div>}
          {note("base")}
        </fieldset>
        <SettingsPanel settings={settings} tune={tune} disabled={locked || !writable || uploading} model={library.model_available} defaults={library.defaults}/>
        {writable && <div className="button-row">
          <button className="primary" disabled={locked || uploading || !!changed || !!baseName || (!!saved && !draft)} onClick={save}>{saved ? "Save & reindex" : "Create RAG"}</button>
          {(draft || baseName) && <button disabled={locked} onClick={() => {setDraft(undefined); setBaseName(""); show(undefined); notes.clear("editor", "base");}}>Discard edits</button>}
        </div>}
        {changed && <Feedback error="The saved revision changed. Discard edits and review the latest settings."/>}
        {note("editor")}
      </div>
      <div className="resource-detail">
        {saved ? <>
          <SourcePanel saved={saved} local={local} locked={locked || !!draft || !!baseName} writable={writable}
            setUploading={setUploading} run={run} note={note} clear={notes.clear} url={route(saved.id)}/>
          <section className="panel action-form">
            <h3>Test retrieval</h3>
            {writable && <>
              <label className="field">Question<textarea rows={3} maxLength={4000} value={question} disabled={locked}
                onChange={e => { ask(e.target.value); show(undefined); notes.clear("question"); }}/></label>
              <div className="button-row">
                <button disabled={locked || uploading || !!changed || !question.trim()} onClick={() => test("preview")}>Preview prompts</button>
                <button className="primary" disabled={locked || dirty || unavailable || !question.trim() || !["ready","configured"].includes(saved.status)} onClick={() => test("query")}>Ask RAG</button>
              </div>
              {note("question")}
              <p className="team-muted">{dirty ? "Save changes before querying. Preview uses draft settings and saved evidence." : "Preview renders both roles without calling a generation model."}</p>
              {result && <Answer result={result} bases={bases} mode={settings.mode}/>}
            </>}
          </section>
          {writable && <section className="panel" aria-label="Delete this RAG">
            <h3>Delete this RAG</h3>
            <p className="team-muted">Removes its settings, uploaded sources and local index. Shared bases and external data remain.</p>
            <div className="button-row">
              <button className="danger" disabled={locked || dirty} onClick={() => {
                if (window.confirm("Delete this RAG, its uploaded sources and local index? Shared bases and external data remain.")) void run("delete", "Deleting RAG…", async () => {
                  await request(route(saved.id), {method: "DELETE"}); if (onScreen.current) open("");
                });
              }}>Delete RAG</button>
            </div>
            {note("delete")}
          </section>}
        </> : <section className="panel action-form">
          <h3>From source to answer</h3>
          <ol><li>Name your RAG and select or create a base.</li><li>Save it, then add a local source or use an existing external index.</li><li>Preview the prompt and ask a question to inspect the cited passages.</li></ol>
        </section>}
      </div>
    </div>
  </div>;
}

const terms = (s: Settings) => (s.blocked_terms || []).map(t => t.trim()).filter(Boolean);

function SettingsPanel({settings: s, tune, disabled, model, defaults}: {
  settings: Settings; tune: (patch: Partial<Settings>) => void; disabled: boolean; model: boolean; defaults: Settings;
}) {
  const numeric = (key: "top_k" | "min_score" | "temperature" | "max_tokens" | "chunk_size" | "overlap", label: string, min: number, max: number, step = 1) =>
    <label className="field">{label}<input type="number" min={min} max={max} step={step} value={s[key]} onChange={e => tune({[key]: Number(e.target.value)})}/></label>;
  return <fieldset className="panel action-form" disabled={disabled}>
    <legend>Retrieval &amp; generation</legend>
    <div className="form-grid">
      {numeric("chunk_size", "Words per local chunk", 16, 512)}
      {numeric("overlap", "Overlapping words", 0, s.chunk_size - 1)}
      {numeric("top_k", "Passages (1–10)", 1, 10)}
      {numeric("min_score", "Minimum score (0–1)", 0, 1, 0.01)}
    </div>
    <label className="field">Answer mode
      <Select value={s.mode} onChange={e => tune({mode: e.target.value as Settings["mode"]})}>
        <option value="extractive">Extractive · local</option>
        <option disabled={!model} value="model">Model · {model ? "configured" : "unavailable"}</option>
      </Select>
    </label>
    {s.mode === "model" ? <>
      <p className="team-muted">{model ? "Prompts and retrieved passages go to the configured generation provider. Verify answers against the cited sources." : "Generation unavailable. Ask an operator to enable KIONGA_RAG_MODEL_ENABLED and configure the gateway model, or choose Extractive."}</p>
      <div className="form-grid">
        {numeric("temperature", "Temperature (0–1)", 0, 1, 0.01)}
        {numeric("max_tokens", "Maximum tokens", 32, 2048)}
      </div>
    </> : <p className="team-muted">Extractive mode quotes evidence directly. {!model && "Model answers require KIONGA_RAG_MODEL_ENABLED and a compatible gateway endpoint."} Prompt edits apply to model generation and previews only.</p>}
    <details key={s.mode} open={s.mode === "model"}>
    <summary>{s.mode === "model" ? "Generation prompts" : "Preview prompts · unused for extractive answers"}</summary>
    <label className="field">System prompt<textarea value={s.system_prompt} maxLength={4000} rows={4} onChange={e => tune({system_prompt: e.target.value})}/></label>
    <label className="field">User prompt<textarea value={s.user_prompt} maxLength={4000} rows={5} onChange={e => tune({user_prompt: e.target.value})}/></label>
    <small>Use {"{{question}}"} and {"{{context}}"} exactly once each in the user prompt. Context contains untrusted evidence. Keep secrets out of prompts.</small>
    <button style={{display:"block",marginBlock:"0.75rem"}} onClick={() => tune({system_prompt: defaults.system_prompt, user_prompt: defaults.user_prompt})}>Restore default prompts</button>
    </details>
    <label className="field">Blocked terms<textarea rows={3} value={(s.blocked_terms || []).join("\n")} onChange={e => tune({blocked_terms: e.target.value.split("\n")})}/></label>
    <small>One per line, up to 32. Blocks case-insensitive matches in the question, evidence and answer. Paraphrases can evade this check.</small>
  </fieldset>;
}

function Answer({result, bases, mode}: {result: Result; bases: Base[]; mode: Settings["mode"]}) {
  function highlight(text: string, quote?: {start: number; end: number}) {
    if (!quote) return text;
    const letters = Array.from(text);
    const part = (start: number, end?: number) => letters.slice(start, end).join("");
    return <>{part(0, quote.start)}<mark>{part(quote.start, quote.end)}</mark>{part(quote.end)}</>;
  }
  // The gateway returns the passages that passed the minimum score even when
  // the model finds no answer in them.
  const passages = result.citations || [];
  const unanswered = result.status === "no_evidence";
  return <div className="action-form" aria-live="polite">
    {unanswered && <p>{passages.length ? "The sources found do not answer this question. Try a different question or add a source that covers it."
      : "No passage reached the minimum score. Try a different question or check your sources and minimum score."}</p>}
    {result.system && <div><h4>System</h4><pre>{result.system}</pre></div>}
    {result.user && <div><h4>User</h4><pre>{result.user}</pre></div>}
    {result.answer && <div><h4>Answer</h4><p className="rag-answer">{result.answer}</p>
      <p className="team-muted">{mode === "model" ? "The answer is one quote from one passage. Ask each part of a longer question on its own." : "The answer quotes the closest sentence or line of each passage, or the whole passage when none is closer. Check that it covers every part of your question."}</p></div>}
    {!!passages.length && <h4>{unanswered ? "Closest passages" : result.status === "preview" ? "Passages in the prompt" : "Evidence"}</h4>}
    {passages.map((c, i) => <details key={i}>
      <summary>[{i + 1}] {c.source_name || c.source_id} · {c.score.toFixed(3)}</summary>
      <p className="team-muted">{bases.find(b => b.id === c.knowledge_base_id)?.name || c.knowledge_base_id} · {c.source_id}{c.revision ? " · revision " + c.revision + " · chunk " + c.chunk : " · external point"}</p>
      <blockquote>{highlight(c.text, c.quote)}</blockquote>
    </details>)}
  </div>;
}
