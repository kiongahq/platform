"use client";
import {Select} from "@/components/ui/Select";
import {CodeEditor} from "@/components/ui/CodeEditor";
import { TabPanel, Tabs } from "@/components/ui/Tabs";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { request, errorMessage } from "@/lib/api";
import { useQuery } from "@/hooks/useQuery";
import { useOnScreen } from "@/lib/lateFailure";
import { eventLabel } from "@/lib/labels";
import { items, type Entity } from "@/lib/types";
import {
  ActionForm,
  DataState,
  Detail,
  Feedback,
  PageNotice,
  Modal,
  ResourceTable,
  Status,
  useHeldFocus,
  usePlacedFeedback,
  useRowKeys,
  type Field,
} from "@/features/shared/View";
import { Facts, RecordDetails } from "@/features/operations/shared";
import { Speak } from "@/features/persona/Persona";
import { PROFILES, type Voice } from "@/features/persona/profiles";
import { AgentOperations } from "@/features/agents/AgentsView";
import type { GraphDraft } from "./graph";
export function validExtraction(output: string) {
  try {
    const data = JSON.parse(output);
    return !!data && !Array.isArray(data) && ["name", "order_number", "action"].every(key =>
      Object.hasOwn(data, key) && (data[key] === null || typeof data[key] === "string" || (key === "order_number" && typeof data[key] === "number")));
  } catch { return false; }
}

type StudioProps = {
  draft: GraphDraft;
  dirty: boolean;
  writable: boolean;
  validation: Entity | null;
  /** The graph was edited after that check. */
  /** The design changed after this validation. */
  validationOutdated?: boolean;
  validateNote?: ReactNode;
  onValidate: () => Promise<unknown>;
  onIssueNode: (id: string) => void;
  onSettingsChange: (settings: Entity) => void;
  onNodeStatus: (id: string, status: string, port?: string) => void;
};
const PANEL = "design-panel";
const tabs = [
  "playground",
  "validation",
  "tests",
  "evaluations",
  "versions",
  "operations",
  "settings",
];
/** Each design has a studio of its own, so its runs, forms, messages and late
 * answers leave with it. Only the open panel and the voice carry over. */
export function DesignStudio(props: StudioProps) {
  const [tab, setTab] = useState("playground"),
    [voice, setVoice] = useState<Voice>("steady");
  return (
    <Studio
      key={props.draft.id || ""}
      {...props}
      tab={tab}
      setTab={setTab}
      voice={voice}
      setVoice={setVoice}
    />
  );
}
function Studio({
  draft,
  dirty,
  writable,
  validation,
  validationOutdated,
  validateNote,
  onValidate,
  onIssueNode,
  onSettingsChange,
  onNodeStatus,
  tab,
  setTab,
  voice,
  setVoice,
}: StudioProps & {
  tab: string;
  setTab: (tab: string) => void;
  voice: Voice;
  setVoice: (voice: Voice) => void;
}) {
  const [error, setError] = useState(""),
    [message, setMessage] = useState(""),
    [run, setRun] = useState<Entity | null>(null),
    // Counts the runs. The run itself goes when it ends, and its events stay.
    [started, setStarted] = useState(0),
    [events, setEvents] = useState<Entity[]>([]),
    [turns, setTurns] = useState<Array<{ role: string; text: string }>>([]),
    [delta, setDelta] = useState(""),
    [last, setLast] = useState<{ input: string; output: string } | null>(null),
    [history, setHistory] = useState<Entity[]>([]),
    [session, setSession] = useState(""),
    // The test cases on screen. `edited` says that they hold unsaved changes.
    [caseDraft, setCaseDraft] = useState<Entity | null>(null),
    [savingCases, setSavingCases] = useState(false),
    [evaluation, setEvaluation] = useState<Entity | null>(null),
    [compare, setCompare] = useState<string[]>([]),
    [comparison, setComparison] = useState<Entity[] | null>(null),
    [opsAgent, setOpsAgent] = useState(""),
    [requireEvaluation, setRequireEvaluation] = useState(true);
  // What a run or an evaluation reports by itself shows above the panel. An
  // action inside a panel reports beside its own button.
  const notes = usePlacedFeedback(),
    onScreen = useOnScreen(),
    lastRead = useRef(0);
  useHeldFocus(savingCases);
  const casesPanel = useRef<HTMLDivElement>(null),
    caseRows = useRowKeys(caseDraft?.cases?.length || 0);
  /** An edit of the test cases. They stay as they are until saved or discarded. */
  const editCases = (cases: Entity[]) =>
    setCaseDraft({ ...caseDraft, cases, edited: true });
  const path = draft.id
    ? `/api/v1/agent-designs/${encodeURIComponent(draft.id)}`
    : null;
  const fixtures = useQuery<Entity>(path ? `${path}/fixtures` : null),
    evaluations = useQuery<Entity>(path ? `${path}/evaluations` : null),
    versions = useQuery<Entity>(path ? `${path}/versions` : null),
    agents = useQuery<Entity>("/api/v1/agents");
  const overview = useQuery<Entity>(
    `/api/v1/agent-designs/overview${draft.project_id ? `?project_id=${encodeURIComponent(draft.project_id)}` : ""}`,
  );
  const [pendingDeploy, setPendingDeploy] = useState<Entity | null>(null);
  const blocker = versions.data?.deployment_blocker;
  const expectsExtraction = useRef(false);
  const ready = !!draft.id && !dirty,
    abort = useRef<AbortController | null>(null),
    lastInput = useRef("");
  useEffect(() => {
    onNodeStatus("", "");
  }, []);
  function showCases(saved: Entity) {
    caseRows.reset();
    setCaseDraft(structuredClone(saved));
  }
  useEffect(() => {
    // A reload replaces neither unsaved edits nor cases that are on screen already.
    if (
      fixtures.data &&
      !caseDraft?.edited &&
      (!caseDraft || caseDraft.revision !== fixtures.data.revision)
    )
      showCases(fixtures.data);
  }, [fixtures.data]);
  useEffect(() => {
    if (!run || !path) return;
    const controller = new AbortController();
    abort.current = controller;
    let after = -1,
      finished = false,
      source: EventSource | null = null,
      timer: ReturnType<typeof setTimeout> | undefined;
    const done = () => {
      if (finished || controller.signal.aborted) return;
      finished = true;
      onNodeStatus("", "end");
      source?.close();
      clearTimeout(timer);
      setRun(null);
      evaluations.reload();
    };
    const handle = (event: Entity) => {
      if (controller.signal.aborted) return;
      if (event.seq !== undefined) after = Math.max(after, event.seq);
      setEvents((old) =>
        old.some((item) => item.seq !== undefined && item.seq === event.seq)
          ? old
          : [...old, event],
      );
      const status = (
        {
          "node.started": "running",
          "approval.requested": "waiting",
          "approval.resolved": "running",
          "node.retrying": "retrying",
          "node.completed": "succeeded",
          "node.failed": "failed",
          "node.skipped": "skipped",
        } as Record<string, string>
      )[event.type];
      if (event.node_id && status) {
        const port = status === "succeeded" ? event.port || "out" : status === "failed" ? "error" : undefined;
        onNodeStatus(event.node_id, status, port);
      }
      if (["run.completed", "run.failed", "run.cancelled"].includes(event.type)) onNodeStatus("", "end");
      if (event.type === "run.completed") {
        setMessage(expectsExtraction.current && !validExtraction(event.output || "")
          ? "Run completed with a format warning. Expected a JSON object containing name, order_number and action."
          : `Succeeded${event.duration_ms !== undefined ? ` in ${event.duration_ms} ms` : ""}.`,
        );
        const output = event.output || "";
        setDelta("");
        setTurns((old) => [
          ...old,
          { role: "Agent", text: output },
        ]);
        setLast({ input: lastInput.current, output });
        setHistory((old) =>
          [
            ...old,
            { role: "user", text: lastInput.current },
            { role: "assistant", text: output },
          ].slice(-50),
        );
      }
      if (event.type === "run.failed" || event.type === "run.cancelled") {
        setError(event.error?.message || "The run was cancelled.");
        setDelta("");
      }
    };
    const eventsPath = `${path}/runs/${encodeURIComponent(run.id)}/events`;
    const poll = async () => {
      if (finished || controller.signal.aborted) return;
      try {
        const result = await request<Entity>(`${eventsPath}?after=${after}`, {
          signal: controller.signal,
        });
        for (const event of result.events || []) handle(event);
        if (result.done) {
          done();
          return;
        }
      } catch (e) {
        if (!controller.signal.aborted) setError(errorMessage(e));
      }
      if (!finished) timer = setTimeout(poll, 500);
    };
    if (typeof EventSource === "function") {
      source = new EventSource(eventsPath);
      source.addEventListener("run", (event) => {
        try {
          handle(JSON.parse((event as MessageEvent).data));
        } catch {
          /* malformed event */
        }
      });
      source.addEventListener("delta", (event) => {
        try {
          const value = JSON.parse((event as MessageEvent).data);
          if (value.delta) setDelta((old) => old + value.delta);
        } catch {
          /* malformed delta */
        }
      });
      source.addEventListener("end", done);
      source.onerror = () => {
        source?.close();
        void poll();
      };
    } else void poll();
    return () => {
      controller.abort();
      source?.close();
      clearTimeout(timer);
    };
  }, [run?.id, path]);
  useEffect(() => {
    if (
      !evaluation ||
      ["completed", "failed", "cancelled"].includes(evaluation.status)
    )
      return;
    const controller = new AbortController();
    const timer = setInterval(() => {
      void request<Entity>(`/api/v1/agent-evaluations/${evaluation.id}`, {
        signal: controller.signal,
      })
        .then((value) => {
          changeEvaluation(value);
          if (value.status === "completed") {
            evaluations.reload();
            setMessage(
              `Evaluation completed: ${value.passed ? "passed" : "failed"} quality gate.`,
            );
          }
        })
        .catch((e) => {
          if (!controller.signal.aborted) setError(errorMessage(e));
        });
    }, 1000);
    return () => {
      controller.abort();
      clearInterval(timer);
    };
  }, [evaluation?.id, evaluation?.status]);
  /** A later state of the open evaluation. It never replaces another one. */
  function changeEvaluation(value: Entity) {
    setEvaluation((open) => (open?.id === value.id ? value : open));
  }
  async function execute(at: string, task: () => Promise<any>) {
    setError("");
    setMessage("");
    notes.clear();
    try {
      return await task();
    } catch (e) {
      notes.fail(at, errorMessage(e));
      return null;
    }
  }
  /** Opens something without changing it. Only the answer asked for last counts. */
  async function read<T>(at: string, task: () => Promise<T>, show: (value: T) => void) {
    const id = ++lastRead.current;
    setError("");
    setMessage("");
    notes.clear();
    try {
      const value = await task();
      if (lastRead.current === id) show(value);
    } catch (e) {
      if (lastRead.current === id && onScreen.current) notes.fail(at, errorMessage(e));
    }
  }
  async function start(values: Entity) {
    if (!ready) throw new Error("Save your changes before running a design.");
    const sessionID = session || `play-${crypto.randomUUID()}`;
    setSession(sessionID);
    lastInput.current = values.input;
    setEvents([]);
    setStarted((old) => old + 1);
    onNodeStatus("", "");
    setDelta("");
    const { version_id, ...body } = values;
    const value = await request<Entity>(
      version_id ? `/api/v1/agent-versions/${version_id}/runs` : `${path}/runs`,
      {
        method: "POST",
        body: {
          ...body,
          session_id: sessionID,
          history,
          revision: draft.revision,
        },
        headers: { "Idempotency-Key": `ui-${crypto.randomUUID()}` },
      },
    );
    setTurns((old) => [...old, { role: "You", text: values.input }]);
    expectsExtraction.current = !version_id && draft.nodes.some(node =>
      node.kind === "prompt" && String(node.config?.template).includes("Reply with only a JSON object with keys name, order_number and action"));
    setRun(value);
  }
  const activeRun = run && !events.some(event => ["run.completed", "run.failed", "run.cancelled"].includes(event.type));
  const pending = activeRun ? events.filter(
    (event) =>
      event.type === "approval.requested" &&
      !events.some(
        (resolved) =>
          resolved.type === "approval.resolved" &&
          (resolved.approval_id || resolved.approval?.id) ===
            (event.approval_id || event.approval?.id),
      ),
  ) : [];
  return (
    <section className="designer-studio">
      <dl className="stat-row" id="design-kpis">
        {[
          ["Designs", "designs"],
          ["Published versions", "versions"],
          ["Deployments", "deployments"],
          ["Runs", "runs"],
          ["Success rate", "success_rate"],
          ["P95 latency (ms)", "p95_latency_ms"],
          ["Measured cost", "cost_usd"],
        ].map(([label, key]) => (
          <div key={key}>
            <dt>{label}</dt>
            <dd>
              {overview.data?.[key] === null ||
              overview.data?.[key] === undefined
                ? "Unavailable"
                : key === "success_rate"
                  ? percent(overview.data[key])
                  : overview.data[key]}
            </dd>
          </div>
        ))}
      </dl>
      <Tabs
        label="Agent studio panels"
        panel={PANEL}
        tabs={tabs.map((value) => [value, value[0].toUpperCase() + value.slice(1)])}
        value={tab}
        onChange={setTab}
      />
      {blocker && <p role="note">{blocker}</p>}
      <Feedback error={error} />
      <PageNotice message={message} onDismiss={() => setMessage("")} />
      {pendingDeploy && <Modal title={`Deploy version ${pendingDeploy.version}?`} onClose={() => setPendingDeploy(null)}>
        <p>Start this published version in the managed Kubernetes runtime.</p>
        <button onClick={() => setPendingDeploy(null)}>Cancel</button>
        <button disabled={!writable || !!blocker} onClick={() => {
          setPendingDeploy(null);
          void execute("version:" + pendingDeploy.id, async () => {
            await request(`/api/v1/agent-versions/${pendingDeploy.id}/deploy`, {
              method: "POST", body: { require_evaluation: requireEvaluation },
            });
            setMessage("Deployment requested. Follow its status in Agents.");
            agents.reload();
          });
        }}>Confirm deployment</button>
      </Modal>}
      {!ready && tab !== "validation" && tab !== "settings" && (
        <p className="feedback">
          Save the design to run, evaluate or publish its current revision.
        </p>
      )}
      <TabPanel id={PANEL} value={tab}>
        {tab === "playground" && (
          <>
            {turns.some(turn => turn.role === "Agent" && turn.text) && (
              <label className="field">
                Playback voice
                <Select aria-label="Playback voice" value={voice} onChange={event => setVoice(event.target.value as Voice)}>
                  <option value="off">Off</option>
                  {PROFILES.map(profile => (
                    <option key={profile.name} value={profile.voice}>{profile.name} · {profile.voice}</option>
                  ))}
                </Select>
                <small>Listen on this device. Voice settings apply only to this playground.</small>
              </label>
            )}
            <div
              className="chat-log"
              id="design-chat-log"
              role="log"
              aria-live="polite"
            >
              {turns.map((turn, i) => (
                <div key={i}>
                  <b>{turn.role}</b>
                  <p>{turn.text || "(empty reply)"}</p>
                  {turn.role === "Agent" && (
                    <Speak
                      text={turn.text}
                      voice={voice}
                      avatar={PROFILES.find(profile => profile.voice === voice)?.avatar}
                      label="Listen to reply"
                    />
                  )}
                </div>
              ))}
              {activeRun && (
                <div>
                  <b>Agent</b>
                  {delta && <p>{delta}</p>}
                  {pending.length ? <p>Waiting for approval</p> : !delta && <p className="agent-waiting">Working…</p>}
                </div>
              )}
            </div>
            <ActionForm
              fields={
                [
                  {
                    name: "input",
                    label: "Message",
                    type: "textarea",
                    required: true,
                  },
                  {
                    name: "version_id",
                    label: "Run target",
                    type: "select",
                    options: [
                      { value: "", label: `Saved revision ${draft.revision}` },
                      ...items(versions.data).map((v) => ({
                        value: v.id,
                        label: `Published version ${v.version}`,
                      })),
                    ],
                    value: "",
                  },
                  {
                    name: "stop_after",
                    label: "Stop after node",
                    type: "select",
                    options: [
                      { value: "", label: "Run to completion" },
                      ...draft.nodes.map((node) => ({
                        value: node.id,
                        label: node.name,
                      })),
                    ],
                    value: "",
                  },
                  {
                    name: "allow_side_effects",
                    label: "Allow side effects",
                    type: "checkbox",
                  },
                ].map((field) => ({
                  ...field,
                  disabled: !ready || !writable || !!run,
                })) as Field[]
              }
              submit="Run agent"
              onSubmit={start}
            />
            {run && (
              <button
                onClick={() =>
                  void execute("run", () =>
                    request(`${path}/runs/${run.id}/cancel`, {
                      method: "POST",
                      body: {},
                    }),
                  )
                }
              >
                Cancel run
              </button>
            )}
            {notes.at("run")}
            {last && (
              <button
                disabled={!ready || !writable || !caseDraft}
                onClick={() => {
                  editCases([
                    ...(caseDraft?.cases || []),
                    {
                      id: `case-${crypto.randomUUID().slice(0, 8)}`,
                      input: last.input,
                      expected: {
                        contains: last.output
                          .split(/\s+/)
                          .filter((v) => v.length > 4)
                          .slice(0, 3),
                      },
                    },
                  ]);
                  setTab("tests");
                }}
              >
                Save last run as test case
              </button>
            )}
            {pending.map((event) => {
              const approval = event.approval || event,
                id = event.approval_id || approval.id;
              return (
                <section key={id} className="feedback">
                  <h3>Approval required</h3>
                  <p>{approval.message || approval.prompt || event.node_id}</p>
                  <Detail value={approval} />
                  <ActionForm
                    fields={[
                      {
                        name: "decision",
                        label: "Decision",
                        type: "select",
                        options: ["approve", "reject"],
                        value: "approve",
                        disabled: !writable,
                      },
                      { name: "comment", label: "Comment" },
                    ]}
                    submit="Submit decision"
                    onSubmit={async (body) => {
                      const result = await request<Entity>(
                        `/api/v1/agent-approvals/${id}/decision`,
                        { method: "POST", body },
                      );
                      setEvents((old) => [
                        ...old,
                        {
                          type: "approval.resolved",
                          approval_id: id,
                          approval: result,
                        },
                      ]);
                    }}
                  />
                </section>
              );
            })}
            <h3>Run trace</h3>
            <ResourceTable
              key={started}
              rows={events}
              columns={[
                { key: "seq", label: "Sequence" },
                { key: "type", label: "Event", render: (event) => eventLabel(event.type) },
                { key: "node_id", label: "Node" },
                { key: "duration_ms", label: "Duration (ms)" },
              ]}
              details={(event) => <RecordDetails value={event} />}
            />
          </>
        )}
        {tab === "validation" && (
          <>
            <button id="design-validate" onClick={() => void onValidate()}>
              Validate graph
            </button>
            {validateNote}
            {validation ? (
              <>
                {validationOutdated && (
                  <p className="feedback" role="status">
                    You changed the design after this check. Validate it again.
                  </p>
                )}
                <p role="status">
                  {validation.runnable ? "Runnable" : "Not runnable"}
                </p>
                <ul>
                  {(validation.issues || []).map((issue: Entity, i: number) => (
                    <li key={i}>
                      <Status value={issue.severity} /> {issue.message}{" "}
                      {issue.node_id && (
                        <button onClick={() => onIssueNode(issue.node_id)}>
                          Show node
                        </button>
                      )}
                    </li>
                  ))}
                </ul>
                {validation.content_sha256 && (
                  <code>{validation.content_sha256}</code>
                )}
              </>
            ) : (
              <p>
                Validation checks connections, resource assignments, settings
                and node configuration.
              </p>
            )}
          </>
        )}
        {tab === "tests" && (
          <div ref={casesPanel}><DataState
            loading={fixtures.loading && !fixtures.data}
            error={fixtures.error}
            onRetry={fixtures.reload}
          >
            <p>
              Test cases define expected outputs, tool calls, latency limits and
              optional judge criteria.
            </p>
            {(caseDraft?.cases || []).map((item: Entity, index: number) => (
              <CaseEditor
                key={caseRows.at(index)}
                item={item}
                writable={writable}
                onChange={(value) =>
                  editCases(
                    caseDraft!.cases.map((old: Entity, i: number) =>
                      i === index ? value : old,
                    ),
                  )
                }
                onRemove={() => {
                  caseRows.remove(index);
                  editCases(
                    caseDraft!.cases.filter(
                      (_: Entity, i: number) => i !== index,
                    ),
                  );
                }}
              />
            ))}
            <div className="button-row">
              <button
                disabled={!ready || !writable}
                onClick={() =>
                  editCases([
                    ...(caseDraft?.cases || []),
                    {
                      id: `case-${crypto.randomUUID().slice(0, 8)}`,
                      input: "",
                      expected: { contains: [] },
                    },
                  ])
                }
              >
                Add test case
              </button>
              <button
                className="primary"
                disabled={!ready || !writable || !caseDraft || savingCases}
                onClick={() =>
                  void execute("cases", async () => {
                    const invalid = [...(casesPanel.current?.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("input,textarea") || [])].find(control => !control.reportValidity());
                    if (invalid) throw new Error("Correct the invalid test case fields before saving.");
                    setSavingCases(true);
                    const saved = await request<Entity>(`${path}/fixtures`, {
                      method: "PUT",
                      body: {
                        revision: caseDraft?.revision || 0,
                        cases: caseDraft?.cases || [],
                      },
                    }).finally(() => setSavingCases(false));
                    // What was edited while the request ran is not saved yet.
                    setCaseDraft((now) =>
                      now === caseDraft ? saved : { ...now, revision: saved.revision },
                    );
                    notes.say("cases", "Test cases saved.");
                    fixtures.reload();
                  })
                }
              >
                Save test cases
              </button>
              {caseDraft?.edited && (
                <button
                  type="button"
                  onClick={() => {
                    showCases(fixtures.data || { cases: [] });
                    fixtures.reload();
                  }}
                >
                  Discard case changes
                </button>
              )}
            </div>
          </DataState>{notes.at("cases")}</div>
        )}
        {tab === "evaluations" && (
          <>
            <ActionForm
              fields={
                [
                  {
                    name: "version_id",
                    label: "Evaluate",
                    type: "select",
                    options: [
                      { value: "", label: `Saved revision ${draft.revision}` },
                      ...items(versions.data).map((v) => ({
                        value: v.id,
                        label: `Published v${v.version}`,
                      })),
                    ],
                    value: "",
                  },
                  {
                    name: "gate",
                    label: "Quality gate (%)",
                    type: "number",
                    value: 80,
                    min: 0,
                    max: 100,
                  },
                  {
                    name: "allow_side_effects",
                    label: "Allow side effects",
                    type: "checkbox",
                  },
                ].map((field) => ({
                  ...field,
                  disabled: !ready || !writable,
                })) as Field[]
              }
              submit="Run evaluation"
              onSubmit={async (values) => {
                const asked = ++lastRead.current;
                const item = await request<Entity>(`${path}/evaluations`, {
                  method: "POST",
                  body: {
                    ...values,
                    gate: values.gate / 100,
                    revision: draft.revision,
                  },
                });
                // Another evaluation may have been opened in the meantime.
                if (lastRead.current === asked) setEvaluation(item);
                evaluations.reload();
              }}
            />
            <DataState
              loading={evaluations.loading && !evaluations.data}
              error={evaluations.error}
              onRetry={evaluations.reload}
            >
              <ResourceTable
                rows={items(evaluations.data)}
                columns={[
                  {
                    key: "id",
                    label: "Evaluation",
                    render: (item) => (
                      <label>
                        <input
                          type="checkbox"
                          aria-label={`Compare evaluation ${item.id}`}
                          checked={compare.includes(item.id)}
                          disabled={item.status !== "completed"}
                          onChange={(e) =>
                            setCompare((old) =>
                              e.target.checked
                                ? [...old, item.id].slice(-2)
                                : old.filter((id) => id !== item.id),
                            )
                          }
                        />
                        {item.id}
                      </label>
                    ),
                  },
                  { key: "status", label: "Status" },
                  {
                    key: "pass_rate",
                    label: "Pass rate",
                    render: (item) => percent(item.pass_rate),
                  },
                  {
                    key: "gate",
                    label: "Gate",
                    render: (item) =>
                      `${percent(item.gate)} ${item.passed ? "passed" : "failed"}`,
                  },
                  { key: "p95_latency_ms", label: "P95 (ms)" },
                  { key: "cost_usd", label: "Cost" },
                  {
                    key: "judge_scores",
                    label: "Judge scores",
                    render: (item) => JSON.stringify(item.judge_scores || {}),
                  },
                  {
                    key: "failure_reasons",
                    label: "Failure reasons",
                    render: (item) =>
                      JSON.stringify(item.failure_reasons || {}),
                  },
                ]}
                actions={(item) => (
                  <>
                  <button
                    onClick={() =>
                      void read(
                        "evaluation:" + item.id,
                        () =>
                          request<Entity>(
                            `/api/v1/agent-evaluations/${item.id}`,
                          ),
                        setEvaluation,
                      )
                    }
                  >
                    View
                  </button>
                  {notes.at("evaluation:" + item.id)}
                  </>
                )}
              />
            </DataState>
            {compare.length === 2 && (
              <button
                onClick={() =>
                  void read(
                    "compare",
                    () =>
                      Promise.all(
                        compare.map((id) =>
                          request<Entity>(`/api/v1/agent-evaluations/${id}`),
                        ),
                      ),
                    setComparison,
                  )
                }
              >
                Compare selected
              </button>
            )}
            {notes.at("compare")}
            {comparison && (
              <section>
                <h3>Evaluation comparison</h3>
                <ResourceTable
                  rows={comparison}
                  columns={[
                    { key: "id", label: "Evaluation" },
                    {
                      key: "pass_rate",
                      label: "Pass rate",
                      render: (item) => percent(item.pass_rate),
                    },
                    { key: "p95_latency_ms", label: "P95 (ms)" },
                    { key: "cost_usd", label: "Cost" },
                  ]}
                />
                <ResourceTable
                  rows={items({ items: comparison[1].cases })}
                  columns={[
                    { key: "id", label: "Case" },
                    {
                      key: "before",
                      label: "Before",
                      render: (item) =>
                        String(
                          (comparison[0].cases || []).find(
                            (old: Entity) => old.id === item.id,
                          )?.passed ?? "New",
                        ),
                    },
                    {
                      key: "passed",
                      label: "After",
                      render: (item) => String(item.passed),
                    },
                  ]}
                />
              </section>
            )}
            {evaluation && (
              <EvaluationDetail
                key={evaluation.id}
                evaluation={evaluation}
                writable={writable}
                onReviewed={changeEvaluation}
              />
            )}
          </>
        )}
        {tab === "versions" && (
          <>
            <ActionForm
              fields={
                [
                  { name: "notes", label: "Version notes", type: "textarea" },
                  {
                    name: "evaluation_id",
                    label: "Passing evaluation",
                    type: "select",
                    options: [
                      { value: "", label: "No evaluation" },
                      ...items(evaluations.data)
                        .filter((e) => e.passed && e.status === "completed")
                        .map((e) => ({ value: e.id, label: e.id })),
                    ],
                    value: "",
                  },
                ].map((field) => ({
                  ...field,
                  disabled: !ready || !writable,
                })) as Field[]
              }
              submit="Publish version"
              onSubmit={async (body) => {
                setError("");
                setMessage("");
                const published = await request<Entity>(`${path}/publish`, {
                  method: "POST",
                  body: { ...body, revision: draft.revision },
                });
                versions.reload();
                setMessage(`Published v${published.version}.`);
              }}
            />
            <label className="field"><span><input type="checkbox" checked={requireEvaluation} onChange={event => setRequireEvaluation(event.target.checked)} /> Require a passing evaluation to deploy</span></label>
            <DataState
              loading={versions.loading && !versions.data}
              error={versions.error}
              onRetry={versions.reload}
            >
              <ResourceTable
                rows={items(versions.data)}
                columns={[
                  { key: "version", label: "Version" },
                  { key: "source_revision", label: "Source revision" },
                  { key: "notes", label: "Notes" },
                  { key: "created_at", label: "Published", render: item => new Date(item.created_at).toLocaleString() },
                  { key: "content_sha256", label: "Behavior hash", render: item => <code title={item.content_sha256}>{item.content_sha256?.slice(0,12)}</code> },
                  { key: "evaluation", label: "Evaluation", render: item => item.evaluation?.passed ? "Passed" : "None" },
                ]}
                actions={(item) => (
                  <>
                    <button
                      disabled={!writable || !ready}
                      onClick={() => {
                        setTab("playground");
                        setMessage(
                          `Choose published version ${item.version} in the run target.`,
                        );
                      }}
                    >
                      Run version
                    </button>
                    <button disabled={!writable || !!blocker || (requireEvaluation && !item.evaluation?.passed)}
                      onClick={() => setPendingDeploy(item)}>Deploy</button>
                    {notes.at("version:" + item.id)}
                    {requireEvaluation && !item.evaluation?.passed && <small>Publish with a passing evaluation to deploy with this gate.</small>}
                  </>
                )}
                details={(item) => <RecordDetails value={item} />}
              />
            </DataState>
          </>
        )}
        {tab === "operations" && (
          <>
            <label className="field">
              Deployment
              <Select
                value={opsAgent}
                onChange={(e) => setOpsAgent(e.target.value)}
              >
                <option value="">Choose deployment</option>
                {items(agents.data)
                  .filter(
                    (a) =>
                      a.design_id === draft.id ||
                      items(versions.data).some(
                        (v) =>
                          v.id === a.snapshot_id || v.id === a.agent_version_id || v.id === a.version_id,
                      ),
                  )
                  .map((a) => (
                    <option key={a.id} value={a.id}>
                      {a.name} {a.version}
                    </option>
                  ))}
              </Select>
            </label>
            {opsAgent ? (
              <AgentOperations
                key={opsAgent}
                agent={
                  items(agents.data).find((a) => a.id === opsAgent) || {
                    id: opsAgent,
                  }
                }
                writable={writable}
              />
            ) : (
              <p className="empty-state">
                Choose a deployment to inspect its measured operations and
                canary traffic.
              </p>
            )}
          </>
        )}
        {tab === "settings" && (
          <div className="form-grid">
            {[
              ["max_steps", "Maximum execution steps"],
              ["timeout_seconds", "Timeout (seconds)"],
              ["max_tokens", "Maximum tokens"],
            ].map(([key, label]) => (
              <label className="field" key={key}>
                {label}
                <input
                  type="number"
                  min={0}
                  disabled={!writable}
                  value={draft.settings?.[key] || 0}
                  onChange={(event) =>
                    onSettingsChange({
                      ...draft.settings,
                      [key]: Number(event.target.value),
                    })
                  }
                />
                <small>Zero uses the runtime default.</small>
              </label>
            ))}
          </div>
        )}
      </TabPanel>
    </section>
  );
}
function percent(value: any) {
  return typeof value === "number"
    ? `${Math.round(value * 1000) / 10}%`
    : "Unavailable";
}
function CaseEditor({
  item,
  writable,
  onChange,
  onRemove,
}: {
  item: Entity;
  writable: boolean;
  onChange: (value: Entity) => void;
  onRemove: () => void;
}) {
  const expected = item.expected || {},
    csv = (value: string) =>
      value
        .split(",")
        .map((v) => v.trim())
        .filter(Boolean);
  return (
    <fieldset className="test-case">
      <legend>{item.id || "Test case"}</legend>
      <div className="form-grid">
        <label className="field">
          Case ID
          <input
            value={item.id}
            disabled={!writable}
            onChange={(e) => onChange({ ...item, id: e.target.value })}
          />
        </label>
        <label className="field">
          Tags
          <input
            value={(item.tags || []).join(", ")}
            disabled={!writable}
            onChange={(e) => onChange({ ...item, tags: csv(e.target.value) })}
          />
        </label>
        <label className="field field-wide">
          Input
          <textarea
            value={item.input}
            disabled={!writable}
            onChange={(e) => onChange({ ...item, input: e.target.value })}
          />
        </label>
        {[
          ["contains", "Contains"],
          ["not_contains", "Must not contain"],
          ["calls", "Required node calls"],
        ].map(([key, label]) => (
          <label className="field" key={key}>
            {label}
            <input
              value={(expected[key] || []).join(", ")}
              disabled={!writable}
              onChange={(e) =>
                onChange({
                  ...item,
                  expected: { ...expected, [key]: csv(e.target.value) },
                })
              }
            />
          </label>
        ))}
        {[
          ["equals", "Exact output"],
          ["matches", "Output pattern"],
        ].map(([key, label]) => (
          <label className="field" key={key}>
            {label}
            <input
              value={expected[key] || ""}
              disabled={!writable}
              onChange={(e) =>
                onChange({
                  ...item,
                  expected: { ...expected, [key]: e.target.value },
                })
              }
            />
          </label>
        ))}
        <label className="field">
          Maximum latency (ms)
          <input
            type="number"
            min={0}
            value={expected.max_latency_ms || 0}
            disabled={!writable}
            onChange={(e) =>
              onChange({
                ...item,
                expected: {
                  ...expected,
                  max_latency_ms: Number(e.target.value),
                },
              })
            }
          />
        </label>
        <div className="field"><span className="field-caption">Judge criteria (JSON)</span><CodeEditor language="json" label="Judge criteria (JSON)"
            defaultValue={JSON.stringify(expected.judge || {}, null, 2)}
            disabled={!writable}
            onChange={(e) => {
              try { const value = JSON.parse(e.target.value); if (!value || typeof value !== "object" || Array.isArray(value)) throw new Error(); e.target.setCustomValidity(""); }
              catch { e.target.setCustomValidity("Enter a JSON object."); }
            }}
            onBlur={(e) => {
              try {
                const judge = JSON.parse(e.target.value);
                if (!judge || typeof judge !== "object" || Array.isArray(judge)) throw new Error();
                onChange({
                  ...item,
                  expected: {
                    ...expected,
                    judge: Object.keys(judge).length ? judge : undefined,
                  },
                });
                e.target.setCustomValidity("");
              } catch {
                e.target.setCustomValidity("Enter valid JSON.");
                e.target.reportValidity();
              }
            }}
          />
        </div>
      </div>
      <button type="button" disabled={!writable} onClick={onRemove}>
        Remove case
      </button>
    </fieldset>
  );
}
/** One evaluation with the reviews of its cases. Cases of two evaluations can have
 * the same id, so what a review reports belongs to this evaluation alone. */
function EvaluationDetail({ evaluation, writable, onReviewed }: {
  evaluation: Entity;
  writable: boolean;
  onReviewed: (value: Entity) => void;
}) {
  const notes = usePlacedFeedback();
  async function review(id: string, status: string) {
    const note = window.prompt("Review note (optional)");
    if (note === null) return;
    notes.clear();
    try {
      onReviewed(
        await request<Entity>(
          `/api/v1/agent-evaluations/${evaluation.id}/cases/${id}/review`,
          { method: "POST", body: { status, note } },
        ),
      );
    } catch (failure) {
      notes.fail(id, failure);
    }
  }
  return (
    <section>
      <h3>Evaluation {evaluation.id}</h3>
      <Facts
        value={{
          status: evaluation.status,
          cases_run: `${evaluation.completed} of ${evaluation.case_count}`,
          passed: percent(evaluation.pass_rate),
        }}
      />
      <Detail value={evaluation.slices} />
      <ResourceTable
        rows={evaluation.cases || []}
        columns={[
          { key: "id", label: "Case" },
          { key: "input", label: "Input" },
          { key: "output", label: "Output" },
          {
            key: "passed",
            label: "Result",
            render: (item) => <Status value={item.passed ? "Passed" : "Failed"} />,
          },
          {
            key: "failures",
            label: "Failures",
            render: (item) => (item.failures || []).join(", "),
          },
          {
            key: "judge",
            label: "Judge",
            render: (item) =>
              Object.entries(item.judge || {})
                .map(([criterion, given]) => `${criterion} ${(given as Entity)?.score ?? "without a score"}`)
                .join(", ") || "Not judged",
          },
        ]}
        actions={(item) => (
          <>
            {writable && (
              <Select
                aria-label={`Review case ${item.id}`}
                value=""
                onChange={(event) => {
                  if (event.target.value) void review(item.id, event.target.value);
                }}
              >
                <option value="">Review</option>
                <option value="accepted">Accept</option>
                <option value="needs_changes">Needs changes</option>
                <option value="rejected">Reject</option>
              </Select>
            )}
            {notes.at(item.id)}
          </>
        )}
        details={(item) => <RecordDetails value={item} />}
      />
    </section>
  );
}
