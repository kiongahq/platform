"use client";
import { useEffect, useRef, useState } from "react";
import { useQuery } from "@/hooks/useQuery";
import { useUnsaved } from "@/hooks/useUnsaved";
import { APIError, errorMessage } from "@/lib/api";
import { reportLateFailure, useOnScreen } from "@/lib/lateFailure";
import { Icon } from "@/components/ui/Icon";
import { Select } from "@/components/ui/Select";
import { DataState, Feedback, Modal, PageNotice, ResourceTable, useHeldFocus, type ViewProps } from "@/features/shared/View";
import { definitionsApi, DEFINITIONS_PATH, runsApi, teamsApi, TEAMS_PATH } from "./api";
import { PersonaEditor } from "./PersonaEditor";
import { MemberDiscovery } from "./AgentCapabilities";
import { blocked, delegationBlocked, useCapabilities } from "./capabilities";
import { CheckedSteps } from "./CheckedSteps";
import { assignEligible, checkedPlan, initialSteps, validateRunSize, type DraftStep } from "./checkedPlan";
import { Orchestration } from "./Orchestration";
import { Portrait } from "../persona/Persona";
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
import { applyTemplate, TEAM_TEMPLATES } from "./templates";
import type { AgentDefinition, List, Team } from "./types";
import { blankTeam, BUDGET_NOTE, MODEL_OPTIONS, TEAM_LIMITS, teamPayload, TEXT_LIMITS, validateTeam, type FieldErrors } from "./validation";

const VIEW = "agent-teams";
const fieldId = (key: string) => `team-${key.replaceAll(".", "-")}`;
const comparable = (draft: Team) => JSON.stringify(teamPayload(draft));

export function TeamsView({ identity, project, resource, onNavigate }: ViewProps) {
  const writable = identity.permissions.agents_write === true;
  const list = useQuery<List<Team>>(resource ? null : TEAMS_PATH);
  const [notice, setNotice] = useItemNotice(resource);
  const [seed, setSeed] = useState<Team | null>(null),
    [templateOpen, setTemplateOpen] = useState(false),
    [starting, setStarting] = useState<Team | null>(null),
    [removing, setRemoving] = useState<Team | null>(null);
  const runDrafts = useRef<RunDrafts>(new Map());
  if (resource)
    return (
      <TeamEditor
        key={resource}
        id={resource === "new" ? "" : resource}
        project={project}
        seed={seed}
        writable={writable}
        notice={notice}
        onNotice={setNotice}
        onBack={() => {
          setNotice("");
          setSeed(null);
          onNavigate(VIEW);
        }}
        onStarted={(id) => onNavigate("team-runs", id)}
      />
    );
  const rows = (list.data?.items || []).filter((item) => !project || item.project_id === project);
  const runsLink = (team: Team) => {
    const query = new URLSearchParams({ team: team.id! });
    if (project) query.set("project", project);
    return `/console/team-runs?${query}`;
  };
  return (
    <section aria-label="Agent teams" id="agent-teams">
      <div className="toolbar">
        <p>A coordinator and the agents it can start, with shared rules and limits.</p>
        {writable && (
          <div className="button-row">
            <button id="use-team-template" onClick={() => setTemplateOpen(true)}>Use template</button>
            <button
              className="primary"
              id="new-agent-team"
              onClick={() => {
                setSeed(null);
                onNavigate(VIEW, "new");
              }}
            >
              <Icon name="plus" />
              <span>New team</span>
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
              { key: "name", label: "Name" },
              { key: "description", label: "Description" },
              { key: "orchestration", label: "Mode", render: row => row.orchestration === "swarm" ? "Parallel swarm" : "Adaptive" },
              { key: "members", label: "Members", render: (row) => (row.members || []).length },
              { key: "revision", label: "Revision" },
            ]}
            actions={(row) => (
              <>
                {writable && (
                  <button className="primary" aria-label={`Start a run of ${row.name}`} onClick={() => setStarting(row as Team)}>
                    Start run
                  </button>
                )}
                <a className="button" href={runsLink(row as Team)} aria-label={`Runs of ${row.name}`}>Runs</a>
                <button aria-label={`${writable ? "Edit" : "View"} ${row.name}`} onClick={() => onNavigate(VIEW, row.id)}>
                  {writable ? "Edit" : "View"}
                </button>
                {writable && (
                  <button className="danger" aria-label={`Delete ${row.name}`} onClick={() => setRemoving(row as Team)}>
                    Delete
                  </button>
                )}
              </>
            )}
          />
        ) : (
          <div className="empty-state">
            <h2>No teams yet</h2>
            <p>{writable ? "Create a team from scratch with your own agents and rules, or optionally use a starter template." : "Nobody has defined a team in this project."}</p>
          </div>
        )}
      </DataState>
      {templateOpen && (
        <TemplateDialog
          project={project}
          onClose={() => setTemplateOpen(false)}
          onApplied={(team) => {
            setSeed(team);
            setTemplateOpen(false);
            setNotice("Agents are ready. Review this team, then save it. Add any grants the template lists on the Reusable agents page.", "new");
            onNavigate(VIEW, "new");
          }}
        />
      )}
      {starting && (
        <StartRunDialog team={starting} kept={runDrafts.current} onClose={() => setStarting(null)} onStarted={(id) => onNavigate("team-runs", id)} />
      )}
      {removing && (
        <ConfirmDialog
          title={`Delete ${removing.name}`}
          confirm="Delete team"
          danger
          onClose={() => setRemoving(null)}
          onConfirm={async () => {
            await teamsApi.remove(removing.id!);
            setNotice(`Deleted ${removing.name}.`);
            list.reload();
          }}
        >
          <p>Runs already started keep their snapshot of this team and are not stopped.</p>
        </ConfirmDialog>
      )}
    </section>
  );
}
function TemplateDialog({
  project,
  onClose,
  onApplied,
}: {
  project: string;
  onClose: () => void;
  onApplied: (team: Team) => void;
}) {
  const [template, setTemplate] = useState(TEAM_TEMPLATES[0].id),
    [target, setTarget] = useState(project),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false);
  const onScreen = useOnScreen();
  const chosen = TEAM_TEMPLATES.find((item) => item.id === template)!;
  return (
    <Modal title="Use a team template" onClose={onClose}>
      <form
        className="action-form"
        onSubmit={async (event) => {
          event.preventDefault();
          if (!target) {
            setError("Select a project.");
            return;
          }
          setBusy(true);
          setError("");
          try {
            const team = await applyTemplate(chosen, target, await definitionsApi.list());
            // Closed in the meantime: the person is doing something else now.
            if (onScreen.current) onApplied(team);
          } catch (failure) {
            if (!onScreen.current) reportLateFailure(failure);
            setError(`${errorMessage(failure)} Agents already created are reused when you retry.`);
            setBusy(false);
          }
        }}
      >
        <div className="field">
          <label htmlFor="team-template">Template</label>
          <Select id="team-template" value={template} onChange={(event) => setTemplate(event.target.value)}>
            {TEAM_TEMPLATES.map((item) => (
              <option key={item.id} value={item.id}>{item.team.name}</option>
            ))}
          </Select>
          <small>{chosen.description}</small>
          <small>Creates or reuses these agents: {chosen.agents.map((agent) => agent.name).join(", ")}.</small>
        </div>
        <div className="team-setup-notes">
          <h3>What you add afterwards</h3>
          <ul>{chosen.setup_notes.map((note) => <li key={note}>{note}</li>)}</ul>
        </div>
        <ProjectField id="team-template-project" value={target} onChange={setTarget} disabled={busy} />
        <Feedback error={error} />
        <div className="button-row">
          <button type="button" onClick={onClose} disabled={busy}>Cancel</button>
          <button className="primary" type="submit" disabled={busy}>{busy ? "Creating agents…" : "Create agents and open team"}</button>
        </div>
      </form>
    </Modal>
  );
}
type RunDraft = { input: string; checked: boolean; steps: DraftStep[]; roster: string };
export type RunDrafts = Map<string, RunDraft>;
const roster = (team: Team) => JSON.stringify([team.orchestration || "", team.members]);
// The steps of a draft name members, so they fit only the members they were written for.
const draftFor = (drafts: RunDrafts, team?: Team) => {
  const draft = team?.id ? drafts.get(team.id) : undefined;
  return draft && team && draft.roster !== roster(team) ? { ...draft, steps: initialSteps(team) } : draft;
};
export function StartRunDialog({
  team,
  teams,
  chosen,
  kept,
  onClose,
  onStarted,
}: {
  team?: Team;
  teams?: Team[];
  /** The team that is selected first. Another one can still be chosen. */
  chosen?: Team;
  /** What was typed for each team, kept by the page while the dialog is closed. Never stored. */
  kept?: RunDrafts;
  onClose: () => void;
  onStarted: (id: string) => void;
}) {
  const own = useRef<RunDrafts>(new Map());
  const drafts = kept || own.current;
  const [first] = useState(() => draftFor(drafts, team || chosen));
  const [teamId, setTeamId] = useState((team || chosen)?.id || ""),
    [input, setInput] = useState(first?.input ?? ""),
    [sideEffects, setSideEffects] = useState(false),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false);
  const onScreen = useOnScreen();
  // The saved team, read again after the gateway said that it had changed.
  const [latest, setLatest] = useState<Team>();
  const selectedTeam = latest && latest.id === teamId ? latest : team || teams?.find(item => item.id === teamId);
  const [checked, setChecked] = useState(first?.checked ?? false);
  const [steps, setSteps] = useState<DraftStep[]>(first?.steps ?? []);
  const definitions = useQuery<List<AgentDefinition>>(checked ? DEFINITIONS_PATH : null);
  const members = definitions.data?.items;
  useEffect(() => {
    if (checked && selectedTeam && members) setSteps(current => assignEligible(selectedTeam, current, members));
  }, [checked, teamId, members]);
  const capabilities = useCapabilities();
  const planBlocked = blocked(capabilities?.checked_plans);
  // The answer can arrive after someone already chose judging.
  const judgeBlocked = steps.some(step => step.judge) ? blocked(capabilities?.judge) : "";
  const startBlocked = checked
    ? planBlocked || (judgeBlocked && judgeBlocked + " Turn off judging in each step to start.")
    : delegationBlocked(capabilities);
  const keep = () => { if (selectedTeam?.id) drafts.set(selectedTeam.id, { input, checked, steps, roster: roster(selectedTeam) }); };
  // Fixing a limit means closing this dialog, so a plan must survive that.
  const close = () => { keep(); onClose(); };
  // A retry after a lost response must keep the same key, even after switching teams.
  const key = useRef(`ui-${crypto.randomUUID()}`);
  const memberDataPending = checked && (definitions.loading || !definitions.data || !!definitions.error);
  return (
    <Modal title={team ? `Start a run of ${team.name}` : "Start a run"} onClose={close}>
      <form
        className="action-form"
        id="start-team-run"
        onChange={() => setError("")}
        noValidate
        onSubmit={async (event) => {
          event.preventDefault();
          if (busy) return;
          if (!teamId || !selectedTeam) return setError("Select a team.");
          if (memberDataPending || startBlocked) return;
          if (!input.trim()) return setError("Enter the task for this team.");
          setBusy(true);
          setError("");
          try {
            const base = { team_id: teamId, input, allow_side_effects: !checked && sideEffects };
            const body = checked
              ? { ...base, team_revision: selectedTeam.revision, ...checkedPlan(selectedTeam, steps, definitions.data?.items || []) }
              : base;
            const request = { ...body, idempotency_key: key.current };
            validateRunSize(request);
            const run = await runsApi.start(request);
            drafts.delete(teamId);
            if (onScreen.current) onStarted(run.id);
          } catch (failure) {
            if (!onScreen.current) {
              reportLateFailure(failure);
              return;
            }
            if (failure instanceof APIError && failure.code === "team_changed") {
              try {
                const saved = await teamsApi.get(teamId);
                const same = roster(saved) === roster(selectedTeam);
                if (!same) setSteps(initialSteps(saved));
                setLatest(saved);
                setError(same
                  ? "This team was saved again since you opened it. Its members are the same and your plan is kept. Start again to use the saved team."
                  : "The members of this team changed since you opened it, so the steps were cleared. Write them for the current members, then start again.");
              } catch (reload) {
                setError(`This team changed since you opened it, and it could not be loaded again: ${errorMessage(reload)}`);
              }
              setBusy(false);
              return;
            }
            const hint = checked && failure instanceof APIError && failure.code === "invalid_plan" && steps.some(s => s.judge)
              ? " Ask your operator to check the configured judge model, or turn off judging to run schema checks only."
              : "";
            setError(errorMessage(failure) + hint);
            setBusy(false);
          }
        }}
      >
        {!team && (
          <div className="field">
            <label htmlFor="team-run-team">Team</label>
            <Select id="team-run-team" value={teamId} disabled={busy} onChange={(event) => {
              keep();
              const next = draftFor(drafts, teams?.find(item => item.id === event.target.value));
              setTeamId(event.target.value);
              setChecked(next?.checked ?? false);
              setSteps(next?.steps ?? []);
              setInput(next?.input ?? (teamId ? "" : input));
              setSideEffects(false);
              setError("");
            }}>
              <option value="">Select a team</option>
              {(teams || []).map((item) => (
                <option key={item.id} value={item.id}>{item.name}</option>
              ))}
            </Select>
          </div>
        )}
        {!checked && selectedTeam?.orchestration === "swarm" && <p className="team-muted">
          Parallel swarm · All {selectedTeam.members.length} members receive this entire task. The coordinator combines their reports.
        </p>}
        <div className="field">
          <label htmlFor="team-run-input">Task</label>
          <textarea id="team-run-input" rows={checked ? 3 : 6} required value={input} disabled={busy} onChange={(event) => setInput(event.target.value)} />
        </div>
        {selectedTeam && <label>
          <input type="checkbox" checked={checked} disabled={busy || (!checked && !!planBlocked)} onChange={event => {
            setChecked(event.target.checked);
            setSideEffects(false);
            setError("");
            if (!steps.length) setSteps(initialSteps(selectedTeam));
          }}/> Checked plan with automatic healing
        </label>}
        {selectedTeam && startBlocked
          ? <p className="team-banner" id="team-run-blocked">{startBlocked}</p>
          : selectedTeam && planBlocked && <p className="team-muted">{planBlocked}</p>}
        {checked && selectedTeam ? (
          <DataState loading={definitions.loading && !definitions.data} error={definitions.error} onRetry={definitions.reload}>
            <CheckedSteps judge={capabilities?.judge} team={selectedTeam} steps={steps} members={definitions.data?.items || []} busy={busy} change={setSteps}
              sample={() => {
                if (!input.trim()) setInput("Write the draft label. If you receive feedback that it failed verification, submit the revised label.");
                setSteps([{...steps[0], fields: "answer", judge: true, threshold: "0.8",
                  task: "First submission: set answer to DRAFT. If you receive the platform message “Report failed review” or “Report failed the closed schema”, your last submission failed. On that repair attempt set answer to REVISED.",
                  rubric: "Give 1.0 if the answer is REVISED. Give 0.0 for DRAFT or any other answer."}]);
                setError("");
              }}/>
          </DataState>
        ) : !checked && <>
          <label>
            <input id="team-run-side-effects" type="checkbox" checked={sideEffects} disabled={busy} onChange={(event) => setSideEffects(event.target.checked)} />
            <span>Allow side effects</span>
          </label>
          <p className="team-muted">
            {sideEffects
              ? "Registered tools, API connections and git pushes can run, and each call waits for a person's approval."
              : "Registered tools, API connections and git pushes are refused for this run. Sandbox commands still run."}
          </p>
        </>}
        <Feedback error={error} />
        <div className="button-row">
          <button type="button" onClick={close} disabled={busy}>Cancel</button>
          <button className="primary" type="submit" aria-describedby={selectedTeam && startBlocked ? "team-run-blocked" : undefined} disabled={busy || memberDataPending || (!!selectedTeam && !!startBlocked)}>{busy ? "Starting…" : "Start run"}</button>
        </div>
      </form>
    </Modal>
  );
}
function TeamEditor({
  id,
  project,
  seed,
  ...props
}: {
  id: string;
  project: string;
  seed: Team | null;
  writable: boolean;
  notice: string;
  onNotice: (value: string, id?: string) => void;
  onBack: () => void;
  onStarted: (id: string) => void;
}) {
  const query = useQuery<Team>(id ? `${TEAMS_PATH}/${encodeURIComponent(id)}` : null);
  if (id)
    return (
      <DataState loading={query.loading && !query.data} error={query.error} onRetry={query.reload}>
        {query.data && <TeamForm initial={query.data} {...props} />}
      </DataState>
    );
  return <TeamForm initial={seed || blankTeam(project)} {...props} />;
}
export function TeamForm({
  initial,
  writable,
  notice,
  onNotice,
  onBack,
  onStarted,
}: {
  initial: Team;
  writable: boolean;
  notice: string;
  onNotice: (value: string, id?: string) => void;
  onBack: () => void;
  onStarted: (id: string) => void;
}) {
  const definitions = useQuery<List<AgentDefinition>>(DEFINITIONS_PATH);
  const [draft, setDraft] = useState<Team>(initial),
    // A template fills an unsaved team, which counts as unsaved until it is saved.
    [baseline, setBaseline] = useState(comparable(initial.id ? initial : blankTeam(initial.project_id || ""))),
    [saved, setSaved] = useState<Team>(initial),
    [errors, setErrors] = useState<FieldErrors>({}),
    [attempt, setAttempt] = useState(0),
    [error, setError] = useState(""),
    [conflict, setConflict] = useState<SaveConflict>(null),
    [busy, setBusy] = useState(false),
    [starting, setStarting] = useState(false);
  useHeldFocus(busy);
  const runDrafts = useRef<RunDrafts>(new Map());
  const dirty = comparable(draft) !== baseline;
  useUnsaved(dirty);
  const onScreen = useOnScreen();
  const change = (patch: Partial<Team>) => setDraft((old) => ({ ...old, ...patch }));
  const candidates = (definitions.data?.items || []).filter((item) => item.project_id === draft.project_id);
  const missing = draft.members.filter((id) => definitions.data && !candidates.some((item) => item.id === id));
  async function save(event: React.FormEvent) {
    event.preventDefault();
    const found = validateTeam(draft);
    setErrors(found);
    setError("");
    setConflict(null);
    onNotice("");
    if (Object.keys(found).length) {
      setAttempt((value) => value + 1);
      return;
    }
    setBusy(true);
    try {
      const body = teamPayload(draft, saved.id ? saved.revision : undefined);
      const result = saved.id ? await teamsApi.update(saved.id, body) : await teamsApi.create(body);
      setSaved(result);
      setBaseline(comparable(draft));
      setDraft((old) => ({ ...old, id: result.id, revision: result.revision }));
      // Once this editor is gone, the page and its address belong to another item.
      if (!onScreen.current) return;
      onNotice(`Saved ${result.name}, revision ${result.revision}.`, result.id);
      if (!saved.id && result.id) setSearchParam("resource", result.id);
    } catch (failure) {
      if (!onScreen.current) reportLateFailure(failure);
      const clash = conflictFrom(failure);
      setConflict(clash);
      setError(clash ? "Someone else saved this team after you opened it." : failureText(failure));
    } finally {
      setBusy(false);
    }
  }
  const disabled = !writable || busy;
  const runBlocked = delegationBlocked(useCapabilities());
  return (
    <>
    <form className="action-form team-editor" id="agent-team-form" onSubmit={save} noValidate aria-busy={busy}>
      <div className="toolbar">
        <button type="button" onClick={onBack}>Back to teams</button>
        <p id="team-revision" className="team-muted">
          {saved.revision ? `Revision ${saved.revision}` : "Not saved yet"}
          {dirty ? ", unsaved changes" : ""}
        </p>
      </div>
      {!writable && <p className="feedback">You have read-only access to teams.</p>}
      <ErrorSummary errors={errors} idFor={fieldId} focusToken={attempt} />
      <PageNotice message={notice} onDismiss={() => onNotice("")} />
      <div className="form-grid">
        <ProjectField id="team-project_id" value={draft.project_id || ""} error={errors.project_id} disabled={disabled || !!saved.id} onChange={(value) => change({ project_id: value, members: [] })} />
        <TextField id="team-name" label="Name" required mono value={draft.name} error={errors.name} disabled={disabled} onChange={(value) => change({ name: value })} />
        <TextField id="team-description" label="Description" multiline rows={2} value={draft.description} error={errors.description} disabled={disabled} onChange={(value) => change({ description: value })} />
        {runBlocked && <p className="team-banner field-wide">You can save this team. {runBlocked}</p>}
        <Orchestration team={draft} members={candidates} disabled={disabled} change={orchestration => change({ orchestration })} />
        <PersonaEditor coordinator disabled={disabled} errors={errors} value={draft.coordinator.persona}
          onChange={persona => change({ coordinator: { ...draft.coordinator, persona } })} />
        <TextField id="team-coordinator-instructions" label="Coordinator instructions" required multiline rows={8} value={draft.coordinator.instructions} error={errors["coordinator.instructions"]} disabled={disabled} help={draft.orchestration === "swarm" ? "How to compare independent reports, resolve disagreement and present a final answer." : "How the coordinator splits work, starts members and checks their reports."} onChange={(value) => change({ coordinator: { ...draft.coordinator, instructions: value } })} />
        <SelectField id="team-coordinator-model" label="Coordinator model" value={draft.coordinator.model} error={errors["coordinator.model"]} disabled={disabled} options={MODEL_OPTIONS} onChange={(value) => change({ coordinator: { ...draft.coordinator, model: value } })} />
        <fieldset className="field-wide team-members" id="team-members" tabIndex={-1} aria-describedby={errors.members ? "team-members-error" : undefined}>
          <legend>Members</legend>
          <small>{draft.orchestration === "swarm" ? "Each selected member works on the task once." : "The coordinator can start only these agents."} Select from 1 to 16.</small>
          {errors.members && <small className="team-field-error" id="team-members-error">{errors.members}</small>}
          <DataState loading={definitions.loading && !definitions.data} error={definitions.error} onRetry={definitions.reload}>
            {!draft.project_id ? (
              <p className="team-muted">Select a project to list its agents.</p>
            ) : !candidates.length && !missing.length ? (
              <p className="team-muted">This project has no agents yet. Create one on the Reusable agents page.</p>
            ) : (
              <>
              <MemberDiscovery key={draft.project_id} agents={candidates} selected={draft.members} disabled={disabled}
                add={id => change({ members: [...draft.members, id] })} />
              <div className="team-tool-options">
                {candidates.map((item) => (
                  <label key={item.id}>
                    <input
                      type="checkbox"
                      disabled={disabled}
                      checked={draft.members.includes(item.id!)}
                      onChange={(event) =>
                        change({
                          members: event.target.checked
                            ? [...draft.members, item.id!]
                            : draft.members.filter((id) => id !== item.id),
                        })
                      }
                    />
                    <Portrait shape={item.persona?.avatar} />
                    <span>
                      <span className="team-mono">{item.name}{item.persona?.display_name && " · " + item.persona.display_name}</span>
                      <small>{item.description}</small>
                    </span>
                  </label>
                ))}
                {missing.map((id) => (
                  <label key={id} className="team-tool-missing">
                    <input type="checkbox" disabled={disabled} checked onChange={() => change({ members: draft.members.filter((value) => value !== id) })} />
                    <span>
                      <span className="team-mono">{id}</span>
                      <small>This agent no longer exists in this project</small>
                    </span>
                  </label>
                ))}
              </div>
              </>
            )}
          </DataState>
        </fieldset>
        <TextField id="team-brief" label="Shared brief" multiline rows={5} value={draft.brief} error={errors.brief} disabled={disabled} help={`Rules appended to every agent's system prompt. At most ${TEXT_LIMITS.brief.toLocaleString("en")} characters.`} onChange={(value) => change({ brief: value })} />
        <fieldset className="field-wide team-limits">
          <legend>Limits for the whole run</legend>
          <small id="team-budget-note">{BUDGET_NOTE}</small>
          <div className="form-grid">
            {(Object.keys(TEAM_LIMITS) as Array<keyof typeof TEAM_LIMITS>).map((key) => {
              const rule = TEAM_LIMITS[key];
              return (
                <TextField
                  key={key}
                  id={`team-limits-${key}`}
                  type="number"
                  label={rule.label}
                  min={rule.min}
                  max={rule.max}
                  value={Number.isNaN(draft.limits[key]) ? "" : draft.limits[key]}
                  error={errors[`limits.${key}`]}
                  disabled={disabled}
                  help={`${rule.min.toLocaleString("en")} to ${rule.max.toLocaleString("en")}${key === "max_tokens" ? ". Default 5,000,000." : ""}`}
                  onChange={(value) => change({ limits: { ...draft.limits, [key]: value === "" ? Number.NaN : Number(value) } })}
                />
              );
            })}
          </div>
        </fieldset>
      </div>
      {writable && (
        <div className="button-row">
          <button className="primary" type="submit" id="team-save" disabled={busy}>
            {busy ? "Saving…" : saved.id ? "Save revision" : "Create team"}
          </button>
          {saved.id && (
            <button type="button" id="team-start-run" disabled={dirty || busy} onClick={() => setStarting(true)}>
              <Icon name="play" />
              <span>Start run</span>
            </button>
          )}
          {saved.id && dirty && <small className="team-muted">Save to start a run of the current team.</small>}
        </div>
      )}
      <Feedback error={error} />
      {conflict?.latest && (
        <button
          type="button"
          onClick={() => {
            const latest = conflict.latest as Team;
            setDraft(latest);
            setSaved(latest);
            setBaseline(comparable(latest));
            setConflict(null);
            setError("");
          }}
        >
          Discard my changes and load the latest revision
        </button>
      )}
      {saved.id && (
        <RevisionHistory<Team>
          load={(signal) => teamsApi.revisions(saved.id!, signal)}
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
    {starting && <StartRunDialog team={saved} kept={runDrafts.current} onClose={() => setStarting(false)} onStarted={onStarted} />}
    </>
  );
}
