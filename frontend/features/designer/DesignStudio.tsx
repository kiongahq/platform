"use client";
import {Select} from "@/components/ui/Select";
import {CodeEditor} from "@/components/ui/CodeEditor";
import { useEffect, useRef, useState } from "react";
import { request, errorMessage } from "@/lib/api";
import { useQuery } from "@/hooks/useQuery";
import { cost, duration } from "@/lib/measures";
import { items, type Entity } from "@/lib/types";
import {
  ActionForm,
  DataState,
  Detail,
  Feedback,
  Modal,
  ResourceTable,
  Status,
  type Field,
} from "@/features/shared/View";
import { Speak } from "@/features/persona/Persona";
import { PROFILES, type Voice } from "@/features/persona/profiles";
import { AgentOperations } from "@/features/agents/AgentsView";
import { ApprovalRequest } from "./ApprovalRequest";
import { RunGraph } from "./RunGraph";
import type { GraphDraft, NodeActivity } from "./graph";

const approvalID = (event: Entity) => event.approval_id || event.approval?.id;
type StudioProps = {
  draft: GraphDraft;
  dirty: boolean;
  writable: boolean;
  validation: Entity | null;
  /** The validation is about the graph as it is now. */
  validated?: boolean;
  onValidate: () => Promise<unknown>;
  onIssueNode: (id: string) => void;
  onSettingsChange: (settings: Entity) => void;
  onOutputChange: (output: GraphDraft["output"]) => void;
  onNodeStatus: (id: string, status: string, port?: string) => void;
  nodeStatus?: NodeActivity;
};
const LATENCY = "p95_latency_ms";
/** What evaluations and their comparison measure. */
const MEASURED = [
  // Evaluations from before this was null hold a 0 that nobody measured.
  { key: LATENCY, label: "P95 latency", render: (item: Entity) => duration(item.completed === 0 ? undefined : item[LATENCY]) },
  { key: "cost_usd", label: "Cost", render: (item: Entity) => cost(item.cost_usd) },
];
/** The gateway decides the gate and the pass rate over all cases, so they hold once every case has run. */
const finished = (evaluation: Entity) => evaluation.status === "completed";
const soFar = (evaluation: Entity, text: string) => (finished(evaluation) ? text : `${text} so far`);
const inWords = (parts: Record<string, unknown> | undefined, word: (name: string, value: any) => string) =>
  Object.entries(parts || {}).map(([name, value]) => word(name, value)).join(", ");
/** Each design gets its own panels, so an answer that arrives after another design was opened changes nothing there. */
export function DesignStudio(props: StudioProps) {
  const { draft } = props;
  const [tab, setTab] = useState("playground"),
    [voice, setVoice] = useState<Voice>("steady"),
    [requireEvaluation, setRequireEvaluation] = useState(true);
  const overview = useQuery<Entity>(
    `/api/v1/agent-designs/overview${draft.project_id ? `?project_id=${encodeURIComponent(draft.project_id)}` : ""}`,
  );
  // A save adds to the counters.
  const counted = useRef(`${draft.id}:${draft.revision}`);
  useEffect(() => {
    const key = `${draft.id}:${draft.revision}`;
    if (counted.current === key) return;
    counted.current = key;
    overview.reload();
  }, [draft.id, draft.revision]);
  return (
    <StudioPanels
      key={draft.id || ""}
      {...props}
      {...{ tab, setTab, voice, setVoice, requireEvaluation, setRequireEvaluation, overview }}
    />
  );
}
function StudioPanels({
  tab,
  setTab,
  voice,
  setVoice,
  requireEvaluation,
  setRequireEvaluation,
  overview,
  draft,
  dirty,
  writable,
  validation,
  validated = true,
  onValidate,
  onIssueNode,
  onSettingsChange,
  onOutputChange,
  onNodeStatus,
  nodeStatus = {},
}: StudioProps & {
  tab: string;
  setTab: (tab: string) => void;
  voice: Voice;
  setVoice: (voice: Voice) => void;
  requireEvaluation: boolean;
  setRequireEvaluation: (required: boolean) => void;
  overview: ReturnType<typeof useQuery<Entity>>;
}) {
  const [error, setError] = useState(""),
    [message, setMessage] = useState(""),
    [run, setRun] = useState<Entity | null>(null),
    [runGraph, setRunGraph] = useState<Pick<GraphDraft, "nodes" | "edges"> | null>(null),
    [target, setTarget] = useState(""),
    [events, setEvents] = useState<Entity[]>([]),
    [turns, setTurns] = useState<Array<{ role: string; text: string }>>([]),
    [delta, setDelta] = useState(""),
    [last, setLast] = useState<{ input: string; output: string } | null>(null),
    [history, setHistory] = useState<Entity[]>([]),
    [session, setSession] = useState(""),
    [caseDraft, setCaseDraft] = useState<Entity | null>(null),
    [evaluation, setEvaluation] = useState<Entity | null>(null),
    [compare, setCompare] = useState<string[]>([]),
    [comparison, setComparison] = useState<Entity[] | null>(null),
    [opsAgent, setOpsAgent] = useState("");
  const casesPanel = useRef<HTMLDivElement>(null);
  const path = draft.id
    ? `/api/v1/agent-designs/${encodeURIComponent(draft.id)}`
    : null;
  const fixtures = useQuery<Entity>(path ? `${path}/fixtures` : null),
    evaluations = useQuery<Entity>(path ? `${path}/evaluations` : null),
    versions = useQuery<Entity>(path ? `${path}/versions` : null),
    agents = useQuery<Entity>("/api/v1/agents");
  const [pendingDeploy, setPendingDeploy] = useState<Entity | null>(null);
  // The overview needs no saved design, so the blocker shows from the start.
  const blocker = overview.data?.deployment_blocker ?? versions.data?.deployment_blocker;
  const usable = items(evaluations.data).filter(
      (item) => item.passed && item.status === "completed",
    ),
    covering = usable.filter((item) => item.covers_current);
  const promptAsksForJSON = !draft.output && draft.nodes.some(
    (node) => node.kind === "prompt" && /only a JSON object/i.test(String(node.config?.template)),
  );
  const ready = !!draft.id && !dirty,
    abort = useRef<AbortController | null>(null),
    lastInput = useRef("");
  const open = useRef(true);
  useEffect(() => {
    open.current = true;
    onNodeStatus("", "");
    return () => {
      open.current = false;
    };
  }, []);
  // A save can change which evaluations still apply.
  const checked = useRef(draft.revision);
  useEffect(() => {
    if (checked.current === draft.revision) return;
    checked.current = draft.revision;
    evaluations.reload();
  }, [draft.revision]);
  useEffect(() => {
    if (fixtures.data) setCaseDraft(structuredClone(fixtures.data));
  }, [fixtures.data]);
  useEffect(() => {
    if (!run || !path) return;
    const controller = new AbortController();
    abort.current = controller;
    let after = -1,
      finished = false,
      succeeded = "",
      source: EventSource | null = null,
      timer: ReturnType<typeof setTimeout> | undefined;
    const done = async () => {
      if (finished || controller.signal.aborted) return;
      finished = true;
      onNodeStatus("", "end");
      source?.close();
      clearTimeout(timer);
      // The gateway checks a required reply format once the reply is complete,
      // so only the finished run says whether it passed.
      if (succeeded && run.output_requirement) {
        try {
          const checked = await request<Entity>(
            `${path}/runs/${encodeURIComponent(run.id)}`,
            { signal: controller.signal },
          );
          if (checked.status === "succeeded") setMessage(succeeded);
          else {
            setMessage("");
            setError(checked.error || "The reply does not match the required format.");
          }
        } catch (e) {
          if (controller.signal.aborted) return;
          setMessage("");
          setError(`The reply arrived, but its format check could not be read. ${errorMessage(e)}`);
        }
      }
      setRun(null);
      evaluations.reload();
      overview.reload();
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
        succeeded = `Succeeded${event.duration_ms !== undefined ? ` in ${duration(event.duration_ms)}` : ""}.`;
        setMessage(run.output_requirement ? "Reply received. Checking its format…" : succeeded);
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
          void done();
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
      source.addEventListener("end", () => void done());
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
          setEvaluation(value);
          if (value.status === "completed") {
            evaluations.reload();
            overview.reload();
            setMessage(
              `Evaluation completed: ${value.passed ? "passed" : "failed"} quality gate.${value.error ? ` ${value.error}` : ""}`,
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
  async function execute(task: () => Promise<any>) {
    setError("");
    setMessage("");
    try {
      return await task();
    } catch (e) {
      setError(errorMessage(e));
      return null;
    }
  }
  async function start(values: Entity) {
    if (!ready) throw new Error("Save your changes before running a design.");
    const sessionID = session || `play-${crypto.randomUUID()}`;
    setSession(sessionID);
    lastInput.current = values.input;
    setError("");
    setMessage("");
    setEvents([]);
    onNodeStatus("", "");
    setDelta("");
    const { version_id, ...body } = values;
    setTarget(version_id || "");
    // A version can hold a different graph than the canvas. Show the one that runs.
    setRunGraph(
      version_id
        ? await request<Entity>(`/api/v1/agent-versions/${version_id}`).then(
            (version) => version.graph,
            () => null,
          )
        : { nodes: draft.nodes, edges: draft.edges },
    );
    // Another design was opened while the version loaded: start nothing.
    if (!open.current) return;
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
    setRun(value);
  }
  const tabs = [
    "playground",
    "validation",
    "tests",
    "evaluations",
    "versions",
    "operations",
    "settings",
  ];
  const activeRun = run && !events.some(event => ["run.completed", "run.failed", "run.cancelled"].includes(event.type));
  const pending = activeRun ? events.filter(
    (event) =>
      event.type === "approval.requested" &&
      !events.some(
        (resolved) =>
          resolved.type === "approval.resolved" && approvalID(resolved) === approvalID(event),
      ),
  ) : [];
  const stepName = (id: string) =>
    (runGraph?.nodes || draft.nodes).find((node) => node.id === id)?.name || id;
  return (
    <section className="designer-studio">
      {/* While they are read again, the counters of before stay, marked as such. */}
      <dl id="design-kpis" aria-busy={overview.loading}>
        {([
          ["Designs", "designs"],
          ["Published versions", "versions"],
          ["Deployments", "deployments"],
          ["Runs", "runs"],
          ["Success rate", "success_rate", percent],
          ["P95 latency", LATENCY, duration],
          ["Measured cost", "cost_usd", cost],
        ] as [string, string, ((value: unknown) => string)?][]).map(([label, key, shown]) => (
          <div key={key}>
            <dt>{label}</dt>
            <dd>
              {!overview.data
                ? overview.error ? "Not loaded" : "Loading"
                : overview.data[key] === null || overview.data[key] === undefined
                  ? "Not measured"
                  : shown
                    ? shown(overview.data[key])
                    : overview.data[key]}
            </dd>
          </div>
        ))}
      </dl>
      {overview.error && (
        <div className="feedback error" role="alert">
          <p>The counters could not be loaded. {overview.error}</p>
          <button onClick={overview.reload}>Load counters again</button>
        </div>
      )}
      <div className="tabs" role="tablist" aria-label="Agent studio panels">
        {tabs.map((value) => (
          <button
            key={value}
            role="tab"
            id={`design-tab-${value}`}
            data-design-tab={value}
            aria-selected={tab === value}
            aria-controls={`design-panel-${value}`}
            onClick={() => setTab(value)}
          >
            {value[0].toUpperCase() + value.slice(1)}
          </button>
        ))}
      </div>
      {blocker && <p role="note">{blocker}</p>}
      <Feedback error={error} message={message} />
      {/* Always present, so a screen reader announces the request when it arrives. */}
      <p role="status" id="design-approval-notice" className={pending.length && tab !== "playground" ? "feedback" : "sr-only"}>
        {pending.length > 0 &&
          `Approval needed: ${pending.map((event) => stepName(event.node_id)).join(", ")}. Read the text and decide in the playground.`}
      </p>
      {pending.length > 0 && tab !== "playground" && (
        <button onClick={() => setTab("playground")}>Review the request</button>
      )}
      {pendingDeploy && <Modal title={`Deploy version ${pendingDeploy.version}?`} onClose={() => setPendingDeploy(null)}>
        <p>Start this published version in the managed Kubernetes runtime.</p>
        <p>This starts a new agent with its own ID. It does not replace an agent that is already running or move its callers.</p>
        {pendingDeploy.output && <p>The required reply format is checked in the designer and in evaluations. The deployed agent does not check it.</p>}
        <button onClick={() => setPendingDeploy(null)}>Cancel</button>
        <button disabled={!writable || !!blocker} onClick={() => {
          setPendingDeploy(null);
          void execute(async () => {
            await request(`/api/v1/agent-versions/${pendingDeploy.id}/deploy`, {
              method: "POST", body: { require_evaluation: requireEvaluation },
            });
            setMessage("Deployment requested. Follow its status in Agents.");
            agents.reload();
            versions.reload();
            overview.reload();
          });
        }}>Confirm deployment</button>
      </Modal>}
      {!ready && tab !== "validation" && tab !== "settings" && (
        <p className="feedback">
          Save the design to run, evaluate or publish its current revision.
        </p>
      )}
      <div
        id={`design-panel-${tab}`}
        role="tabpanel"
        aria-labelledby={`design-tab-${tab}`}
        data-design-panel={tab}
      >
        {tab === "playground" && (
          <>
            {promptAsksForJSON && (
              <p className="feedback">
                This prompt asks for JSON, but no reply format is set, so
                replies are not checked. Set one in Settings.
              </p>
            )}
            <div className={runGraph ? "playground-live" : undefined}>
            <div>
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
            {pending.map((event) => {
              const id = approvalID(event);
              return (
                <ApprovalRequest
                  key={id}
                  request={event.approval || event}
                  label={stepName(event.node_id)}
                  passesOn={events.findLast((item) => item.type === "node.started" && item.node_id === event.node_id)?.input_preview}
                  writable={writable}
                  onDecide={async (body) => {
                    const result = await request<Entity>(`/api/v1/agent-approvals/${encodeURIComponent(id)}/decision`, { method: "POST", body });
                    setEvents((old) => [...old, { type: "approval.resolved", approval_id: id, approval: result }]);
                  }}
                />
              );
            })}
            <ActionForm
              done=""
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
                    value: target,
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
                  void execute(() =>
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
            {last && (
              <button
                disabled={!ready || !writable}
                onClick={() => {
                  const current = caseDraft || { revision: 0, cases: [] };
                  setCaseDraft({
                    ...current,
                    cases: [
                      ...(current.cases || []),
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
                    ],
                  });
                  setTab("tests");
                }}
              >
                Save last run as test case
              </button>
            )}
            </div>
            {runGraph && <RunGraph graph={runGraph} activity={nodeStatus} />}
            </div>
            <h3>Run trace</h3>
            <ResourceTable
              rows={events}
              columns={[
                { key: "seq", label: "Sequence" },
                { key: "type", label: "Event" },
                { key: "node_id", label: "Node" },
                { key: "duration_ms", label: "Duration", render: (event) => event.duration_ms == null ? "—" : duration(event.duration_ms) },
              ]}
              actions={(event) => <Detail value={event} />}
            />
          </>
        )}
        {tab === "validation" && (
          <>
            <button id="design-validate" onClick={() => void onValidate()}>
              Validate graph
            </button>
            {validation ? (
              <>
                {/* The list stays while a person works through it, but it no
                    longer says anything about the graph that is shown. */}
                <p role="status">
                  {!validated
                    ? "The graph changed after this validation. Validate it again."
                    : validation.runnable
                      ? "Runnable"
                      : "Not runnable"}
                </p>
                {!validated && (validation.issues || []).length > 0 && (
                  <p>Found before the change:</p>
                )}
                <ul>
                  {(validation.issues || []).map((issue: Entity, i: number) => (
                    <li key={i}>
                      <Status value={issue.severity} /> {issue.message}{" "}
                      {draft.nodes.some((node) => node.id === issue.node_id) && (
                        <button onClick={() => onIssueNode(issue.node_id)}>
                          Show node
                        </button>
                      )}
                    </li>
                  ))}
                </ul>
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
            loading={fixtures.loading}
            error={fixtures.error}
            onRetry={fixtures.reload}
          >
            <p>
              Test cases define expected outputs, tool calls, latency limits and
              optional judge criteria.
            </p>
            {(caseDraft?.cases || []).map((item: Entity, index: number) => (
              <CaseEditor
                key={index}
                item={item}
                writable={writable}
                onChange={(value) =>
                  setCaseDraft({
                    ...caseDraft,
                    cases: caseDraft!.cases.map((old: Entity, i: number) =>
                      i === index ? value : old,
                    ),
                  })
                }
                onRemove={() =>
                  setCaseDraft({
                    ...caseDraft,
                    cases: caseDraft!.cases.filter(
                      (_: Entity, i: number) => i !== index,
                    ),
                  })
                }
              />
            ))}
            <div className="button-row">
              <button
                disabled={!ready || !writable}
                onClick={() =>
                  setCaseDraft({
                    ...caseDraft,
                    cases: [
                      ...(caseDraft?.cases || []),
                      {
                        id: `case-${crypto.randomUUID().slice(0, 8)}`,
                        input: "",
                        expected: { contains: [] },
                      },
                    ],
                  })
                }
              >
                Add test case
              </button>
              <button
                className="primary"
                disabled={!ready || !writable}
                onClick={() =>
                  void execute(async () => {
                    const invalid = [...(casesPanel.current?.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("input,textarea") || [])].find(control => !control.reportValidity());
                    if (invalid) throw new Error("Correct the invalid test case fields before saving.");
                    const saved = await request<Entity>(`${path}/fixtures`, {
                      method: "PUT",
                      body: {
                        revision: caseDraft?.revision || 0,
                        cases: caseDraft?.cases || [],
                      },
                    });
                    setCaseDraft(saved);
                    setMessage("Test cases saved.");
                    fixtures.reload();
                  })
                }
              >
                Save test cases
              </button>
            </div>
          </DataState></div>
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
              done="Evaluation started."
              onSubmit={async (values) => {
                const item = await request<Entity>(`${path}/evaluations`, {
                  method: "POST",
                  body: {
                    ...values,
                    gate: values.gate / 100,
                    revision: draft.revision,
                  },
                });
                setEvaluation(item);
                evaluations.reload();
              }}
            />
            <DataState
              loading={evaluations.loading}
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
                    render: (item) =>
                      finished(item) ? percent(item.pass_rate) : `${item.completed || 0} of ${item.case_count || 0} cases run`,
                  },
                  {
                    key: "gate",
                    label: "Gate",
                    render: (item) =>
                      `${limit(item.gate)} ${finished(item) ? (item.passed ? "passed" : "failed") : "not decided"}`,
                  },
                  ...MEASURED,
                  {
                    key: "judge_scores",
                    label: "Judge scores",
                    render: (item) =>
                      inWords(item.judge_scores, (criterion, mean) => `${criterion} ${mean}`) || soFar(item, "Not judged"),
                  },
                  {
                    key: "failure_reasons",
                    label: "Failure reasons",
                    render: (item) =>
                      inWords(item.failure_reasons, (reason, count) => `${reason.replaceAll("_", " ")}: ${count}`) || soFar(item, "None"),
                  },
                ]}
                actions={(item) => (
                  <button
                    onClick={() =>
                      void execute(async () =>
                        setEvaluation(
                          await request<Entity>(
                            `/api/v1/agent-evaluations/${item.id}`,
                          ),
                        ),
                      )
                    }
                  >
                    View
                  </button>
                )}
              />
            </DataState>
            {compare.length === 2 && (
              <button
                onClick={() =>
                  void execute(async () =>
                    setComparison(
                      await Promise.all(
                        compare.map((id) =>
                          request<Entity>(`/api/v1/agent-evaluations/${id}`),
                        ),
                      ),
                    ),
                  )
                }
              >
                Compare selected
              </button>
            )}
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
                    ...MEASURED,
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
                        outcome(
                          (comparison[0].cases || []).find(
                            (old: Entity) => old.id === item.id,
                          )?.passed,
                        ),
                    },
                    {
                      key: "passed",
                      label: "After",
                      render: (item) => outcome(item.passed),
                    },
                  ]}
                />
              </section>
            )}
            {evaluation && (
              <section>
                <h3>Evaluation {evaluation.id}</h3>
                <p>
                  {evaluation.status} / {evaluation.completed} of{" "}
                  {evaluation.case_count} cases
                  {finished(evaluation) && ` / ${percent(evaluation.pass_rate)} passed`}
                </p>
                {evaluation.error && <p>{evaluation.error}</p>}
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
                      render: (item) => (
                        <Status value={item.status === "pending" ? "Pending" : item.passed ? "Passed" : "Failed"} />
                      ),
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
                        inWords(item.judge, (criterion, given) => `${criterion} ${given.score}${given.reason ? ` (${given.reason})` : ""}`) || "Not judged",
                    },
                  ]}
                  actions={(item) => (
                    <>
                      <Detail value={item} />
                      {writable && (
                        <Select
                          aria-label={`Review case ${item.id}`}
                          value=""
                          onChange={(event) => {
                            const status = event.target.value;
                            if (!status) return;
                            const note = window.prompt(
                              "Review note (optional)",
                            );
                            if (note === null) return;
                            void execute(async () =>
                              setEvaluation(
                                await request<Entity>(
                                  `/api/v1/agent-evaluations/${evaluation.id}/cases/${item.id}/review`,
                                  { method: "POST", body: { status, note } },
                                ),
                              ),
                            );
                          }}
                        >
                          <option value="">Review</option>
                          <option value="accepted">Accept</option>
                          <option value="needs_changes">Needs changes</option>
                          <option value="rejected">Reject</option>
                        </Select>
                      )}
                    </>
                  )}
                />
              </section>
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
                      ...covering.map((e) => ({
                        value: e.id,
                        label: `${percent(e.pass_rate)} passed on ${new Date(e.created_at).toLocaleString()}`,
                      })),
                    ],
                    value: covering[0]?.id || "",
                    help: covering.length
                      ? "This evaluation tested exactly the saved design."
                      : usable.length
                        ? "Your passing evaluations tested a different design. Evaluate the saved revision before you publish it for deployment."
                        : "Deployment needs a passing evaluation. Run one in Evaluations, then publish with it.",
                  },
                ].map((field) => ({
                  ...field,
                  disabled: !ready || !writable,
                })) as Field[]
              }
              key={covering[0]?.id || "none"}
              submit="Publish version"
              done=""
              onSubmit={async (body) => {
                setError("");
                setMessage("");
                // Without the list, nobody can say here whether this is new.
                const known = versions.data && items(versions.data);
                const published = await request<Entity>(`${path}/publish`, {
                  method: "POST",
                  body: { ...body, revision: draft.revision },
                });
                versions.reload();
                overview.reload();
                setMessage(
                  !known
                    ? `This design is published as version ${published.version}.`
                    : known.some((item) => item.id === published.id)
                      ? `Nothing new to publish. This design is already version ${published.version}.`
                      : `Published v${published.version}.`,
                );
              }}
            />
            <label className="field"><span><input type="checkbox" checked={requireEvaluation} onChange={event => setRequireEvaluation(event.target.checked)} /> Require a passing evaluation to deploy</span></label>
            <DataState
              loading={versions.loading}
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
                        setError("");
                        setTarget(item.id);
                        setTab("playground");
                        setMessage(
                          `Published version ${item.version} is selected. Enter a message to run it.`,
                        );
                      }}
                    >
                      Run version
                    </button>
                    <button disabled={!writable || !!blocker || (requireEvaluation && !item.evaluation?.passed)}
                      onClick={() => setPendingDeploy(item)}>Deploy</button>
                    {requireEvaluation && !item.evaluation?.passed && <small>Not deployable without a passing evaluation. Evaluate this design, then publish it again with the result.</small>}
                    <Detail value={item} />
                  </>
                )}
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
            <label className="field">
              Required reply format
              <Select
                value={draft.output?.format || ""}
                disabled={!writable}
                onChange={(event) =>
                  onOutputChange(
                    event.target.value === "json"
                      ? { format: "json", required_keys: [] }
                      : undefined,
                  )
                }
              >
                <option value="">Any text</option>
                <option value="json">JSON object</option>
              </Select>
              <small>
                Runs and evaluations fail when the reply does not match.
                Deployed agents do not check it.
              </small>
            </label>
            {draft.output && (
              <label className="field">
                Required JSON keys
                <ListInput
                  value={draft.output.required_keys || []}
                  disabled={!writable}
                  onChange={(required_keys) =>
                    onOutputChange({ format: "json", required_keys })
                  }
                />
                <small>Separate names with commas. A null value counts as present.</small>
              </label>
            )}
          </div>
        )}
      </div>
    </section>
  );
}
/** A share is never shown as more than it is: 66.67% must not read as the 66.7% that it missed. */
function percent(value: any) {
  return typeof value === "number"
    ? `${Math.floor(value * 1000) / 10}%`
    : "Unavailable";
}
/** The limit itself has every digit that somebody gave it. */
function limit(value: any) {
  if (typeof value !== "number") return "Unavailable";
  const [digits, power = 0] = String(value).split("e");
  const [whole, part = ""] = digits.split(".");
  // Moves the point in the text, because 0.57 * 100 is not 57 and a number can lose the last digit.
  const at = whole.length + Number(power) + 2;
  const all = ("0".repeat(Math.max(0, 1 - at)) + whole + part).padEnd(at, "0");
  const point = Math.max(at, 1);
  return `${all.slice(0, point).replace(/^0+(?=\d)/, "")}${`.${all.slice(point)}`.replace(/\.?0*$/, "")}%`;
}
/** A case that the older evaluation did not have has no result there. */
const outcome = (passed?: boolean) => (passed === undefined ? "New" : passed ? "Passed" : "Failed");
const entries = (text: string) =>
  text
    .split(",")
    .map((entry) => entry.trim())
    .filter(Boolean);
/** Comma separated names. Keeps what is typed, so a comma can start the next one. */
function ListInput({
  value,
  disabled,
  onChange,
}: {
  value: string[];
  disabled: boolean;
  onChange: (value: string[]) => void;
}) {
  const [text, setText] = useState(value.join(", "));
  const current = value.join(",");
  const [seen, setSeen] = useState(current);
  // While rendering, not in an effect: a late effect undid what was typed at once.
  if (seen !== current) {
    setSeen(current);
    if (entries(text).join(",") !== current) setText(current.replaceAll(",", ", "));
  }
  return (
    <input
      value={text}
      disabled={disabled}
      onChange={(event) => {
        setText(event.target.value);
        onChange(entries(event.target.value));
      }}
    />
  );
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
  const expected = item.expected || {};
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
          <ListInput
            value={item.tags || []}
            disabled={!writable}
            onChange={(tags) => onChange({ ...item, tags })}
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
            <ListInput
              value={expected[key] || []}
              disabled={!writable}
              onChange={(list) =>
                onChange({ ...item, expected: { ...expected, [key]: list } })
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
