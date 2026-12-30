"use client";
import { useCallback, useEffect, useRef, useState } from "react";
import { request } from "@/lib/api";
import { useQuery } from "@/hooks/useQuery";
import { useUnsaved } from "@/hooks/useUnsaved";
import { useOnScreen } from "@/lib/lateFailure";
import { DataState, PageNotice, ResourceTable, useHeldFocus, usePlacedFeedback, type ViewProps } from "@/features/shared/View";
import { Icon } from "@/components/ui/Icon";
import { definitionsApi, DEFINITIONS_PATH } from "./api";
import { RevisionHistory } from "./RevisionHistory";
import {
  ConfirmDialog,
  ErrorSummary,
  ProjectField,
  SelectField,
  TextField,
  conflictFrom,
  failureText,
  setSearchParam,
  useItemNotice,
  type SaveConflict,
} from "./shared";
import { AgentStarter, starterFields } from "./AgentStarter";
import { PersonaEditor } from "./PersonaEditor";
import { Portrait } from "../persona/Persona";
import { AuthoritySummary, untested } from "./AgentCapabilities";
import { blocked, delegationBlocked, useCapabilities } from "./capabilities";
import { ToolPicker } from "./ToolPicker";
import type { AgentDefinition, List } from "./types";
import {
  blankDefinition,
  BUDGET_NOTE,
  DEFINITION_LIMITS,
  definitionPayload,
  MODEL_OPTIONS,
  TEXT_LIMITS,
  validateDefinition,
  type FieldErrors,
} from "./validation";

const VIEW = "agent-definitions";
const fieldId = (key: string) => `definition-${key.replaceAll(".", "-")}`;
const comparable = (draft: AgentDefinition) => JSON.stringify(definitionPayload(draft));

export function AgentDefinitionsView({ identity, project, resource, onNavigate, projectOptions }: ViewProps) {
  const writable = identity.permissions.agents_write === true;
  const [notice, setNotice] = useItemNotice(resource);
  const list = useQuery<List<AgentDefinition>>(resource ? null : DEFINITIONS_PATH);
  const [removing, setRemoving] = useState<AgentDefinition | null>(null);
  if (resource)
    return (
      <DefinitionEditor
        key={resource}
        starter={resource === "start" && writable}
        id={resource === "new" || resource === "start" ? "" : resource}
        project={project}
        identity={identity}
        writable={writable}
        notice={notice}
        onNotice={setNotice}
        onBack={() => {
          setNotice("");
          onNavigate(VIEW);
        }}
      />
    );
  const rows = (list.data?.items || []).filter((item) => !project || item.project_id === project || item.project_id === "personal");
  return (
    <section aria-label="Reusable agents" id="agent-definitions">
      <div className="toolbar">
        <p>Project agents can join teams. Personal agents are visible only to you.</p>
        {writable && (
          <div className="button-row">
            <button className="primary" id="new-agent-definition" onClick={() => onNavigate(VIEW, "start")}>
              <Icon name="plus" />
              <span>Create an agent</span>
            </button>
          </div>
        )}
      </div>
      <PageNotice message={notice} onDismiss={() => setNotice("")} />
      <DataState loading={list.loading && !list.data} error={list.error} onRetry={list.reload}>
        {rows.length ? (
          <ResourceTable
            rows={rows}
            columns={[
              { key: "name", label: "Name", render: (row) => (
                <span className="persona-identity agent-name"><Portrait shape={row.persona?.avatar} />
                  <span>{row.name}{row.persona?.display_name && <small>{row.persona.display_name}</small>}</span>
                </span>
              ) },
              { key: "project_id", label: "Project", render: row => row.project_id === "personal" ? "Personal" :
                projectOptions?.find(item => item.id === row.project_id)?.name || row.project_id },
              { key: "description", label: "When to use" },
              { key: "workspace", label: "Workspace" },
              { key: "tools", label: "Tools", render: (row) => (row.tools || []).length },
              { key: "revision", label: "Revision" },
            ]}
            actions={(row) => (
              <>
                <button onClick={() => onNavigate(VIEW, row.id)} aria-label={`${writable ? "Edit" : "View"} ${row.name}`}>
                  {writable ? "Edit" : "View"}
                </button>
                {writable && (
                  <button className="danger" aria-label={`Delete ${row.name}`} onClick={() => setRemoving(row as AgentDefinition)}>
                    Delete
                  </button>
                )}
              </>
            )}
          />
        ) : (
          <div className="empty-state">
            <h2>No agents yet</h2>
            <p>{writable ? "Start with a goal or choose an example. You can adjust instructions, tools and limits in Advanced." : "Nobody has defined an agent in this project."}</p>
          </div>
        )}
      </DataState>
      {removing && (
        <ConfirmDialog
          title={`Delete ${removing.name}`}
          confirm="Delete agent"
          danger
          onClose={() => setRemoving(null)}
          onConfirm={async () => {
            await definitionsApi.remove(removing.id!);
            setNotice(`Deleted ${removing.name}.`);
            list.reload();
          }}
        >
          <p>Runs already started keep their snapshot. An agent that a team still lists cannot be deleted; remove it from the team first.</p>
        </ConfirmDialog>
      )}
    </section>
  );
}
function DefinitionEditor({
  starter,
  id,
  project,
  identity,
  writable,
  notice,
  onNotice,
  onBack,
}: {
  starter: boolean;
  id: string;
  project: string;
  identity: ViewProps["identity"];
  writable: boolean;
  notice: string;
  onNotice: (value: string, id?: string) => void;
  onBack: () => void;
}) {
  const query = useQuery<AgentDefinition>(id ? `${DEFINITIONS_PATH}/${encodeURIComponent(id)}` : null);
  if (id)
    return (
      <DataState loading={query.loading && !query.data} error={query.error} onRetry={query.reload}>
        {query.data && (
          <DefinitionForm initial={query.data} identity={identity} writable={writable} notice={notice} onNotice={onNotice} onBack={onBack} />
        )}
      </DataState>
    );
  return (
    <DefinitionForm starter={starter} initial={blankDefinition(project || "personal")} identity={identity} writable={writable} notice={notice} onNotice={onNotice} onBack={onBack} />
  );
}
export function DefinitionForm({
  starter = false,
  initial,
  identity,
  writable,
  notice,
  onNotice,
  onBack,
}: {
  starter?: boolean;
  initial: AgentDefinition;
  identity: ViewProps["identity"];
  writable: boolean;
  notice: string;
  onNotice: (value: string, id?: string) => void;
  onBack: () => void;
}) {
  const [draft, setDraft] = useState<AgentDefinition>(initial),
    [baseline, setBaseline] = useState(comparable(initial)),
    [saved, setSaved] = useState<AgentDefinition>(initial),
    [errors, setErrors] = useState<FieldErrors>({}),
    [attempt, setAttempt] = useState(0),
    [conflict, setConflict] = useState<SaveConflict>(null),
    [busy, setBusy] = useState(false);
  // Each message stands beside the button it is about. The form is long.
  const notes = usePlacedFeedback();
  const onScreen = useOnScreen();
  useHeldFocus(busy);
  const [projectName, setProjectName] = useState<string | null>(null);
  const [created, setCreated] = useState<{id:string; name:string}>();
  const [copying, setCopying] = useState(false);
  const personal = draft.project_id === "personal";
  const [simple, setSimple] = useState(starter);
  const focusAdvanced = useRef(false);
  useEffect(() => {
    if (!simple && focusAdvanced.current) {
      focusAdvanced.current = false;
      document.getElementById("definition-name")?.focus();
    }
  }, [simple]);
  const [resourceNames, setResourceNames] = useState<Record<string, string>>({});
  const addNames = useCallback((names: Record<string, string>) => setResourceNames((old) => ({ ...old, ...names })), []);
  const [pickTools, setPickTools] = useState(false);
  const dirty = comparable(draft) !== baseline;
  useUnsaved(dirty);
  const change = (patch: Partial<AgentDefinition>) => setDraft((old) => ({ ...old, ...patch }));
  // An error names a tool by its place in the list, which any change can move.
  function changeTools(patch: Partial<AgentDefinition>) {
    change(patch);
    setErrors((old) => Object.fromEntries(Object.entries(old).filter(([name]) => !name.startsWith("tools."))));
  }
  const limit = (key: keyof AgentDefinition["limits"], value: string) =>
    setDraft((old) => ({ ...old, limits: { ...old.limits, [key]: value === "" ? Number.NaN : Number(value) } }));
  function chooseProject(value: string) {
    setErrors({});
    change({project_id:value, tools:[], workspace:"none"});
  }
  async function save(event: React.FormEvent) {
    event.preventDefault();
    if (!writable || busy) return;
    if (projectName !== null) {
      if (!projectName.trim()) { notes.fail("project", "Enter a project name."); return; }
      setBusy(true);
      notes.clear();
      try {
        const project = await request<{id:string; name:string}>("/api/v1/projects", {
          method: "POST", body: {name: projectName.trim(), template: "none"},
        });
        setCreated(project);
        window.dispatchEvent(new Event("kionga:refresh"));
        chooseProject(project.id);
        setProjectName(null);
        onNotice("Created " + project.name + ". Save the agent when ready.");
      } catch (failure) {
        notes.fail("project", failureText(failure));
      } finally {
        setBusy(false);
      }
      return;
    }
    const found = validateDefinition(draft);
    if (copying && personal) found.project_id = "Choose a project for your copy.";
    if (simple && !draft.description.trim()) {
      delete found.name;
      delete found.instructions;
      found.description = "Describe what the agent should do or choose a starting point.";
    }
    setErrors(found);
    notes.clear();
    setConflict(null);
    onNotice("");
    if (Object.keys(found).length) {
      setAttempt((value) => value + 1);
      return;
    }
    setBusy(true);
    try {
      const body = definitionPayload(draft, copying ? undefined : saved.revision);
      const result = saved.id && !copying ? await definitionsApi.update(saved.id, body) : await definitionsApi.create(body);
      // Fields typed while the request was pending stay in the editor as unsaved changes.
      setSimple(false);
      setCopying(false);
      setSaved(result);
      setBaseline(comparable(draft));
      setDraft((old) => ({ ...old, id: result.id, revision: result.revision }));
      // Once this editor is gone, the page and its address belong to another item.
      if (!onScreen.current) return;
      onNotice(`Saved ${result.name}, revision ${result.revision}.`, result.id);
      if ((!saved.id || copying) && result.id) setSearchParam("resource", result.id);
    } catch (failure) {
      const clash = conflictFrom(failure);
      setConflict(clash);
      notes.fail("save", clash ? "Someone else saved this agent after you opened it." : failureText(failure));
    } finally {
      setBusy(false);
    }
  }
  const disabled = !writable || busy;
  return (
    <>
    <form className="action-form team-editor" id="agent-definition-form" onSubmit={save} noValidate aria-busy={busy}>
      <div className="toolbar">
        <button type="button" onClick={onBack}>Back to agents</button>
        <p id="definition-revision" className="team-muted">
          {saved.revision ? `Revision ${saved.revision}` : "Not saved yet"}
          {dirty ? ", unsaved changes" : ""}
        </p>
      </div>
      {!writable && <p className="feedback">You have read-only access to agents.</p>}
      <ErrorSummary errors={errors} idFor={fieldId} focusToken={attempt} />
      <PageNotice message={notice} onDismiss={() => onNotice("")} />
      <div className="form-grid">
        <ProjectField personal created={created} id="definition-project_id" value={draft.project_id || ""} error={errors.project_id}
          disabled={disabled || (!!saved.id && !copying) || projectName !== null} onChange={chooseProject} />
        {personal && <small>Only you can see this agent. Select a project to list its resources. Teams, tools and workspaces require a project.</small>}
        {saved.id && saved.project_id === "personal" && writable && !copying &&
          <button type="button" disabled={busy} onClick={() => setCopying(true)}>Copy to project</button>}
        {copying && <>
          <small>The project’s readers will be able to see this copy. Review the instructions before saving.</small>
          <button type="button" disabled={busy} onClick={() => {
            setCopying(false);
            onNotice("");
            setProjectName(null);
            notes.clear();
            chooseProject("personal");
          }}>Cancel copy</button>
        </>}
        {(!saved.id || copying) && writable && identity.permissions.projects_write && (
          projectName === null ? <button type="button" disabled={busy} onClick={() => setProjectName("")}>New project</button> :
          <fieldset className="field-wide">
            <legend>New project</legend>
            <TextField id="agent-project-name" label="Project name" required value={projectName} disabled={busy} onChange={(value) => { notes.clear("project"); setProjectName(value); }} />
            <button type="submit" disabled={busy || !projectName.trim()}>Create project</button>
            <button type="button" disabled={busy} onClick={() => { setProjectName(null); notes.clear("project"); }}>Cancel</button>
            {notes.at("project")}
          </fieldset>
        )}
        {(!saved.id || copying) && (draft.tools.length > 0 || draft.workspace !== "none") &&
          <small>Choosing another project clears tools and the workspace.</small>}
        {simple ? (
          <>
          <AgentStarter draft={draft} disabled={disabled} errors={errors}
            change={(patch) => { change(patch); setErrors({}); }}
            customize={() => {
              focusAdvanced.current = true;
              if (!draft.name) change(starterFields("", ""));
              setSimple(false);
              setErrors({});
            }} />
          {!personal && <button type="button" aria-expanded={pickTools} disabled={disabled} onClick={() => setPickTools(value => !value)}>
            {pickTools ? "Hide tool choices" : "Choose tools (optional)"}
          </button>}
          {!personal && pickTools && <ToolPicker simple onNames={addNames} project={draft.project_id || ""} identity={identity} tools={draft.tools} errors={errors} disabled={disabled}
            onChange={tools => changeTools({ tools, workspace: tools.some(tool => tool.kind === "sandbox") ? "sandbox" : "none" })} />}
          {draft.tools.length > 0 && <p>Large tool results can exhaust the 16,000 token budget. Review limits in Advanced.</p>}
          {(draft.tools.length > 0 || draft.description.trim()) && <>
            <p>A goal never adds access. {personal ? "Personal agents have none. Select a project to choose tools." : "Only the tools you choose are requested."}</p>
            <AuthoritySummary tools={draft.tools} names={resourceNames} />
          </>}
          </>
        ) : <>
        <TextField id="definition-name" label="Name" required mono value={draft.name} error={errors.name} disabled={disabled} help="Lowercase letters, digits and hyphens. The coordinator starts this agent by name." onChange={(value) => change({ name: value })} />
        <PersonaEditor disabled={disabled} errors={errors} value={draft.persona} onChange={persona => change({ persona })} />
        <TextField id="definition-description" label="When to use" required multiline rows={3} value={draft.description} error={errors.description} disabled={disabled} help={`Shown to the coordinator. At most ${TEXT_LIMITS.description.toLocaleString("en")} characters.`} onChange={(value) => change({ description: value })} />
        <TextField id="definition-instructions" label="Instructions" required multiline rows={10} value={draft.instructions} error={errors.instructions} disabled={disabled} help={`This agent's system prompt. At most ${TEXT_LIMITS.instructions.toLocaleString("en")} characters.`} onChange={(value) => change({ instructions: value })} />
        <SelectField id="definition-model" label="Model" value={draft.model} error={errors.model} disabled={disabled} options={MODEL_OPTIONS} onChange={(value) => change({ model: value })} />
        {!personal && <>
        <SelectField id="definition-workspace" label="Workspace" value={draft.workspace} error={errors.workspace} disabled={disabled} help="Code sandbox and git access need the sandbox workspace." options={[{ value: "none", label: "None" }, { value: "sandbox", label: "Sandbox" }]} onChange={(value) => change({ workspace: value as AgentDefinition["workspace"] })} />
        <ToolPicker onNames={addNames} project={draft.project_id || ""} identity={identity} tools={draft.tools} errors={errors} disabled={disabled} onChange={(tools) => changeTools({ tools })} />
        </>}
        <AuthoritySummary tools={draft.tools} names={resourceNames} />
        <fieldset className="field-wide team-limits">
          <legend>Limits for each worker</legend>
          {starter && <p>Starter limits assume text replies. If you add tools, review the turn and token limits. Each turn can resend earlier messages and tool results.</p>}
          <small id="definition-budget-note">{BUDGET_NOTE}</small>
          <div className="form-grid">
            {(Object.keys(DEFINITION_LIMITS) as Array<keyof typeof DEFINITION_LIMITS>).map((key) => {
              const rule = DEFINITION_LIMITS[key];
              return (
                <TextField key={key} id={`definition-limits-${key}`} type="number" label={rule.label} min={rule.min} max={rule.max} value={Number.isNaN(draft.limits[key]) ? "" : draft.limits[key]} error={errors[`limits.${key}`]} disabled={disabled} help={`${rule.min.toLocaleString("en")} to ${rule.max.toLocaleString("en")}${key === "max_tokens" ? ". Default 1,000,000." : ""}`} onChange={(value) => limit(key, value)} />
              );
            })}
          </div>
        </fieldset>
        </>}
      </div>
      {writable && (
        <div className="button-row">
          <button className="primary" type="submit" id="definition-save" disabled={busy || projectName !== null}>
            {busy ? "Saving…" : copying ? "Create project copy" : saved.id ? "Save revision" : "Create agent"}
          </button>
        </div>
      )}
      {notes.at("save")}
      {conflict?.latest && (
        <button
          type="button"
          onClick={() => {
            const latest = conflict.latest as AgentDefinition;
            setDraft(latest);
            setSaved(latest);
            setBaseline(comparable(latest));
            setConflict(null);
            notes.clear("save");
          }}
        >
          Discard my changes and load the latest revision
        </button>
      )}
      {saved.id && !copying && (
        <RevisionHistory<AgentDefinition>
          load={(signal) => definitionsApi.revisions(saved.id!, signal)}
          revision={saved.revision}
          disabled={!writable || busy}
          onLoad={(value) => {
            setDraft({ ...value.content, id: saved.id, project_id: saved.project_id, revision: saved.revision });
            setErrors({});
            onNotice(`Loaded revision ${value.revision}. Save to make it current.`);
          }}
        />
      )}
    </form>
    {saved.id && writable && !copying && <AgentTrial key={saved.id + ":" + saved.revision} id={saved.id} revision={saved.revision} missing={untested(saved.tools || [])} />}
    </>
  );
}

function AgentTrial({id, revision, missing}: {id:string; revision?:number; missing:string}) {
  const capabilities = useCapabilities();
  const unavailable = blocked(capabilities?.trials);
  // Offer a team run only where one can start.
  const them = / and |^\d/.test(missing) ? "them" : "it";
  const next = delegationBlocked(capabilities) ? "" : ` Use a team run to test with ${them}.`;
  const [question, setQuestion] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [reply, setReply] = useState<{answer:string; model:string}>();
  return <form className="action-form panel" aria-label="Test agent" onSubmit={async event => {
    event.preventDefault();
    if (busy || unavailable || !question.trim()) return;
    setBusy(true);
    setReply(undefined);
    setError("");
    try {
      setReply(await request<{answer:string; model:string}>(`/api/v1/agent-definitions/${encodeURIComponent(id)}/trial`, {
        method:"POST", body:{question:question.trim(), revision}
      }));
    } catch (failure) {
      setError(failureText(failure));
    } finally {
      setBusy(false);
    }
  }}>
    <h2>Test agent</h2>
    <small>Saved version {revision}. Each question starts a fresh conversation without tools or workspace access. Leave out secrets.</small>
    <label htmlFor="trial-question">Test question</label>
    <textarea id="trial-question" required maxLength={32000} value={question} disabled={busy} aria-describedby={missing ? "trial-missing" : undefined}
      onChange={event => {setQuestion(event.target.value); setReply(undefined); setError("");}} />
    {missing && <p id="trial-missing">This test does not use its {missing}. The answer cannot be checked against {them}.{next}</p>}
    {unavailable && <p className="team-banner" id="trial-unavailable">{unavailable}</p>}
    <div className="button-row"><button type="submit" aria-describedby={unavailable ? "trial-unavailable" : undefined} disabled={busy || !!unavailable || !question.trim()}>{busy ? "Waiting for agent…" : "Ask agent"}</button></div>
    {error && <p role="alert">{error}</p>}
    {reply && <div role="status"><strong>{reply.model}</strong>{missing && <p className="team-banner">Answered without its {missing}.{next}</p>}<p style={{whiteSpace:"pre-wrap"}}>{reply.answer}</p></div>}
  </form>;
}
