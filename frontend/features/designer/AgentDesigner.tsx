"use client";
import { reportLateFailure } from "@/lib/lateFailure";
import {
  GraphCanvas,
  type GraphCanvasHandle,
} from "@/components/ui/GraphCanvas";
import { CodeEditor } from "@/components/ui/CodeEditor";
import { Icon } from "@/components/ui/Icon";
import { Select } from "@/components/ui/Select";
import { Fragment, useEffect, useReducer, useRef, useState } from "react";
import { request, APIError, errorMessage } from "@/lib/api";
import { useQuery } from "@/hooks/useQuery";
import { useUnsaved } from "@/hooks/useUnsaved";
import { items, hasService, type Entity } from "@/lib/types";
import { DataState, Feedback, PageNotice, useHeldFocus, usePlacedFeedback, type ViewProps } from "@/features/shared/View";
import {
  activeEdge,
  type NodeActivity,
  blankGraph as starterGraph,
  connectionIssue,
  fromGraph,
  importGraph,
  graphIssues,
  nodeLabels,
  connectionLabels,
  graphPayload,
  exportGraph,
  mostFileBytes,
  graphIdentity,
  runState,
  type GraphDraft,
  type GraphNode,
  type GraphEdge,
} from "./graph";
import { DesignStudio } from "./DesignStudio";
import { Portrait } from "@/features/persona/Persona";
import { ModelPersonality } from "./ModelPersonality";
const counted = (count: number, thing: string) => `${count} ${thing}${count === 1 ? "" : "s"}`;
function blankGraph(project = ""): GraphDraft {
  return { ...starterGraph(project), nodes: [], edges: [] };
}
// The registry's help describes embeddings, which a local index does not use.
function knowledgeHelp(base: Entity | undefined, vectorHelp: string) {
  if (!base) return "";
  return base.backend === "local" ? "Searched by text. Only the included sources of this RAG are used." : vectorHelp;
}
const edgeID = (edge: GraphEdge, index: number) =>
  `${edge.from}-${edge.to}-${edge.from_port || "out"}-${index}`;
type History = { draft: GraphDraft; past: GraphDraft[]; future: GraphDraft[] };
function history(
  state: History,
  action: { type: string; draft?: GraphDraft; record?: boolean },
): History {
  if (action.type === "open")
    return { draft: action.draft!, past: [], future: [] };
  if (action.type === "change")
    return {
      draft: action.draft!,
      past:
        action.record === false
          ? state.past
          : [...state.past, state.draft].slice(-100),
      future: [],
    };
  if (action.type === "undo" && state.past.length)
    return {
      draft: state.past.at(-1)!,
      past: state.past.slice(0, -1),
      future: [state.draft, ...state.future],
    };
  if (action.type === "redo" && state.future.length)
    return {
      draft: state.future[0],
      past: [...state.past, state.draft],
      future: state.future.slice(1),
    };
  return state;
}
export function AgentDesigner({ identity, project, resource }: ViewProps) {
  const designs = useQuery<Entity>("/api/v1/agent-designs"),
    registry = useQuery<Entity>("/api/v1/agent-designs/components"),
    templates = useQuery<Entity>("/api/v1/agent-designs/templates"),
    projects = useQuery<Entity>("/api/v1/project-options");
  const paths: Record<string, string> = {
    model: "/api/v1/models",
    tool: "/api/v1/tools",
    knowledge_base: "/api/v1/knowledge-bases?for=agents",
    connection: "/api/v1/agent-api-connections",
    dataset: "/api/v1/datasets",
    agent_version: "/api/v1/agent-versions",
  };
  // A kind that failed to load stays undefined, so it is never reported as empty.
  const [resources, setResources] = useState<Record<string, Entity[] | undefined>>({});
  const [state, dispatch] = useReducer(history, {
      draft: blankGraph(project),
      past: [],
      future: [],
    }),
    [baseline, setBaseline] = useState(
      JSON.stringify(graphPayload(blankGraph(project))),
    ),
    [selected, setSelectedNodes] = useState<string[]>([]),
    [selectedEdges, setSelectedEdges] = useState<string[]>([]),
    [connecting, setConnecting] = useState<{ id: string; port: string } | null>(
      null,
    ),
    [search, setSearch] = useState(""),
    [zoom, setZoom] = useState(1),
    [snap, setSnap] = useState(true),
    [error, setError] = useState(""),
    [message, setMessage] = useState(""),
    [saving, setSaving] = useState(false),
    [validation, setValidation] = useState<Entity | null>(null),
    // The graph that validation answers for. Edits after it make the answer old.
    [validated, setValidated] = useState(""),
    [conflict, setConflict] = useState<Entity | null>(null);
  // Messages of the canvas and the validation panel. Saving and opening a design
  // report beside their own buttons, at the top.
  const notes = usePlacedFeedback();
  useHeldFocus(saving);
  const [paletteOpen, setPaletteOpen] = useState(true);
  const [expanded, setExpanded] = useState(false),
    [context, setContext] = useState<{
      id: string;
      x: number;
      y: number;
    } | null>(null);
  const flow = useRef<GraphCanvasHandle>(null);
  useEffect(() => {
    if (!expanded) return;
    const previous = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const escape = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        setExpanded(false);
        setContext(null);
      }
    };
    window.addEventListener("keydown", escape);
    return () => {
      document.body.style.overflow = previous;
      window.removeEventListener("keydown", escape);
    };
  }, [expanded]);
  // The canvas gets another size with the workspace, so the whole graph is shown again.
  // It knows that size one frame after the page is laid out.
  const fittedFor = useRef(expanded);
  useEffect(() => {
    if (fittedFor.current === expanded) return;
    fittedFor.current = expanded;
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => flow.current?.fit());
    });
    return () => cancelAnimationFrame(frame);
  }, [expanded]);
  useEffect(() => {
    if (!context) return;
    const close = () => setContext(null);
    window.addEventListener("pointerdown", close);
    window.addEventListener("blur", close);
    return () => {
      window.removeEventListener("pointerdown", close);
      window.removeEventListener("blur", close);
    };
  }, [context]);
  useEffect(() => {
    if (window.matchMedia)
      setPaletteOpen(!window.matchMedia("(max-width: 640px)").matches);
  }, []);
  const [nodeStatus, setNodeStatus] = useState<NodeActivity>({});
  // Grows whenever another design, or another revision of it, comes on screen. An
  // answer to a question asked before that is not about what the page shows now.
  const generation = useRef(0);
  // Counts validations, so an earlier one that answers late replaces no later one.
  const validations = useRef(0);
  const [identical] = useState(graphIdentity);
  // The list as it was when a save finished. It does not know that save yet.
  const listed = useRef(designs.data),
    outdated = useRef<unknown>(null);
  listed.current = designs.data;
  useEffect(
    () => () => {
      generation.current++;
    },
    [],
  );
  // History changes from inside the designer can precede a new resource prop.
  // saved: the person saved it here, so it stays open also outside the page filter.
  const selection = useRef({resource, project, id: resource, saved: false});
  const current = useRef(state.draft);
  current.current = state.draft;
  const copied = useRef<{ nodes: GraphNode[]; edges: GraphEdge[] } | null>(
      null,
    ),
    scroller = useRef<HTMLDivElement>(null),
    file = useRef<HTMLInputElement>(null);
  const draft = state.draft,
    payload = JSON.stringify(graphPayload(draft)),
    // Choosing a project for a new design that has nothing in it yet is no work to lose.
    untouched = !draft.id && payload === JSON.stringify(graphPayload(blankGraph(draft.project_id))),
    dirty = payload !== baseline && !untouched,
    writable = identity.permissions.agents_write === true;
  useUnsaved(dirty);
  // A new design never picks between projects for the person. The one chosen for
  // an unsaved draft comes first, then the page filter, then the only project. That
  // of a saved design they had open does not count.
  const onlyProject: string = items(projects.data).length === 1 ? items(projects.data)[0].id : "",
    newProject = (draft.id ? "" : draft.project_id) || project || onlyProject;
  // For work that ends later, such as reading a file: what is true then, not when it began.
  const latest = useRef({ dirty, newProject });
  latest.current = { dirty, newProject };
  const components = registry.data?.components || [],
    component = (kind: string) =>
      components.find((c: Entity) => c.kind === kind),
    ports = (node: GraphNode) =>
      component(node.kind)?.outputs?.map((p: Entity) => p.name) ||
      (node.kind === "condition"
        ? ["true", "false"]
        : node.kind === "output"
          ? []
          : ["out"]),
    // A connection from a file can leave out its port. The gateway then takes the first.
    firstPort = (node?: GraphNode) => (node && ports(node)[0]) || "out",
    portOf = (edge: GraphEdge) => edge.from_port || firstPort(draft.nodes.find((n) => n.id === edge.from)),
    portsIssue = (graph: GraphDraft, from: string, to: string, port?: string) =>
      connectionIssue(graph, from, to, port, firstPort(graph.nodes.find((n) => n.id === from)));
  // Nodes or connections are selected, never both.
  const setSelected = (ids: string[]) => {
    setSelectedNodes(ids);
    setSelectedEdges([]);
  };
  const update = (next: GraphDraft, record = true) => {
    notes.clear("canvas");
    dispatch({ type: "change", draft: next, record });
  };
  /** Drops what the page says about the design that leaves the screen. */
  function leave() {
    generation.current++;
    notes.clear();
    setError("");
    setMessage("");
    setValidation(null);
    setConflict(null);
    setSelected([]);
    setConnecting(null);
    setContext(null);
    setNodeStatus({});
  }
  function open(next: GraphDraft, changed = false) {
    if (latest.current.dirty && !window.confirm("Discard unsaved changes?")) return;
    leave();
    dispatch({
      type: "open",
      draft: {
        ...next,
        nodes: next.nodes.map((node) => ({
          ...node,
          config: node.config || {},
        })),
      },
    });
    setBaseline(changed ? "" : JSON.stringify(graphPayload(next)));
    const url = new URL(window.location.href);
    selection.current = {resource,project,id:next.id || "",saved:false};
    if (next.id) url.searchParams.set("resource",next.id);
    else url.searchParams.delete("resource");
    historyReplace(url);
    flow.current?.fit();
  }
  useEffect(() => {
    // A page filter that changes before the list arrives still counts then.
    if (!designs.data) return;
    // Only another page filter replaces the project chosen for an empty design.
    const filtered = selection.current.project !== project;
    if (selection.current.resource !== resource || filtered)
      selection.current = {resource, project, id: resource, saved: false};
    const next = items(designs.data).find(
      (item) =>
        item.id === selection.current.id && (!project || item.project_id === project),
    );
    // A first save puts the new design in the address before the refreshed
    // list arrives. Keep the saved graph on the canvas until the list has it.
    if (
      !next &&
      draft.id &&
      draft.id === selection.current.id &&
      (selection.current.saved || !project || draft.project_id === project)
    )
      return;
    if (!dirty) {
      const value =
        (next as GraphDraft) ||
        blankGraph((filtered && project) || newProject);
      // A refresh that brings the same revision leaves the page as it is.
      const shown = current.current;
      if (designs.data === outdated.current && selection.current.id === shown.id)
        return;
      if (
        value.id !== shown.id ||
        value.revision !== shown.revision ||
        value.project_id !== shown.project_id
      )
        leave();
      dispatch({
        type: "open",
        draft: {
          ...value,
          nodes: value.nodes.map((node) => ({
            ...node,
            config: node.config || {},
          })),
        },
      });
      setBaseline(JSON.stringify(graphPayload(value)));
      if (value.id !== draft.id) {
        setSelected([]);
        flow.current?.fit();
      }
    }
  }, [resource, project, designs.data, projects.data]);
  useEffect(() => {
    const abort = new AbortController();
    Promise.all(
      Object.entries(paths).map(async ([kind, path]) => {
        if (
          (kind === "model" && !hasService(identity, "models")) ||
          (kind === "tool" && !hasService(identity, "catalog"))
        )
          return [kind, []];
        try {
          return [kind, items(await request(path, { signal: abort.signal }))];
        } catch {
          return [kind, undefined];
        }
      }),
    ).then((values) => {
      if (!abort.signal.aborted) setResources(Object.fromEntries(values));
    });
    return () => abort.abort();
  }, [identity.subject]);
  const chosenEdges = draft.edges.filter((edge, index) => selectedEdges.includes(edgeID(edge, index)));
  const nodeName = nodeLabels(draft.nodes),
    shownEdge = connectionLabels(draft.edges, nodeName, "→", portOf),
    spokenEdge = connectionLabels(draft.edges, nodeName, "to", portOf);
  function disconnect(removed: GraphEdge[]) {
    update({ ...draft, edges: draft.edges.filter((edge) => !removed.includes(edge)) });
    setSelectedEdges([]);
  }
  function remove() {
    // What had the focus goes away. Keep the canvas keys, such as undo, working.
    scroller.current?.focus({ preventScroll: true });
    if (chosenEdges.length) {
      disconnect(chosenEdges);
      return;
    }
    const ids = new Set(
      selected.filter(
        (id) =>
          !["input", "output"].includes(
            draft.nodes.find((n) => n.id === id)?.kind || "",
          ),
      ),
    );
    update({
      ...draft,
      nodes: draft.nodes.filter((n) => !ids.has(n.id)),
      edges: draft.edges.filter((e) => !ids.has(e.from) && !ids.has(e.to)),
    });
    setSelected([]);
  }
  function copy() {
    const ids = new Set(selected),
      nodes = draft.nodes.filter(
        (n) => ids.has(n.id) && !["input", "output"].includes(n.kind),
      ),
      kept = new Set(nodes.map((n) => n.id));
    copied.current = {
      nodes: structuredClone(nodes),
      edges: structuredClone(
        draft.edges.filter((e) => kept.has(e.from) && kept.has(e.to)),
      ),
    };
    setMessage(`Copied ${nodes.length} ${nodes.length === 1 ? "node" : "nodes"}.`);
  }
  function paste() {
    const clip = copied.current;
    if (!clip) return;
    if (draft.nodes.length + clip.nodes.length > 100) {
      notes.fail("canvas", "A design can have at most 100 nodes.");
      return;
    }
    if (draft.edges.length + clip.edges.length > 300) {
      setError("A design can have at most 300 connections.");
      return;
    }
    const ids = new Map(
      clip.nodes.map((n) => [
        n.id,
        `${n.kind}-${crypto.randomUUID().slice(0, 8)}`,
      ]),
    );
    const nodes = clip.nodes.map((n) => ({
      ...structuredClone(n),
      id: ids.get(n.id)!,
      x: n.x + 40,
      y: n.y + 40,
    }));
    update({
      ...draft,
      nodes: [...draft.nodes, ...nodes],
      edges: [
        ...draft.edges,
        ...clip.edges.map((e) => ({
          ...e,
          from: ids.get(e.from)!,
          to: ids.get(e.to)!,
        })),
      ],
    });
    setSelected(nodes.map((n) => n.id));
  }
  function connect(to: string, source = connecting) {
    if (!source) return;
    const issue = portsIssue(draft, source.id, to, source.port);
    if (issue) {
      notes.fail("canvas", issue);
      return;
    }
    update({
      ...draft,
      edges: [...draft.edges, { from: source.id, to, from_port: source.port }],
    });
    setConnecting(null);
  }
  /** What keeps the design from being saved. */
  const issues = graphIssues(draft),
    saved = !!draft.id && !dirty;
  async function save() {
    if (issues.length) {
      setError(issues.join(" "));
      return;
    }
    const started = generation.current;
    const submitted = JSON.stringify(graphPayload(draft));
    setSaving(true);
    setError("");
    try {
      const saved = await request<GraphDraft>(
        draft.id
          ? `/api/v1/agent-designs/${draft.id}`
          : "/api/v1/agent-designs",
        { method: draft.id ? "PUT" : "POST", body: graphPayload(draft) },
      );
      if (generation.current !== started) return;
      identical.saved(draft, saved);
      const latest = current.current;
      const changed = JSON.stringify(graphPayload(latest)) !== submitted;
      dispatch({
        type: changed ? "change" : "open",
        record: false,
        draft: changed
          ? { ...latest, id: saved.id, revision: saved.revision }
          : saved,
      });
      setBaseline(JSON.stringify(graphPayload(saved)));
      selection.current = {resource,project,id:saved.id!,saved:true};
      outdated.current = listed.current;
      designs.reload();
      const url = new URL(location.href);
      url.searchParams.set("resource", saved.id!);
      historyReplace(url);
      setMessage(`Saved revision ${saved.revision}.`);
    } catch (e) {
      if (generation.current !== started) {
        reportLateFailure(e);
        return;
      }
      setError(errorMessage(e));
      if (e instanceof APIError && e.status === 409)
        setConflict(e.body.latest || {});
    } finally {
      setSaving(false);
    }
  }
  async function validate() {
    const started = generation.current,
      asked = ++validations.current;
    notes.clear("validate");
    const graph = identical.of(draft);
    const late = () => {
      if (generation.current !== started || validations.current !== asked)
        return true;
      if (identical.of(current.current) === graph) return false;
      notes.say("validate", "The graph changed while it was being checked. Validate it again.");
      return true;
    };
    try {
      const result = await request<Entity>(
        draft.id
          ? `/api/v1/agent-designs/${draft.id}/validate`
          : "/api/v1/agent-designs/validate",
        {
          method: "POST",
          body: {
            project_id: draft.project_id,
            nodes: graphPayload(draft).nodes,
            edges: draft.edges,
            ...(draft.settings ? { settings: draft.settings } : {}),
          },
        },
      );
      if (late()) return;
      setValidation(result);
      setValidated(graph);
      return result;
    } catch (e) {
      if (late()) return;
      notes.fail("validate", errorMessage(e));
      if (e instanceof APIError && e.body.issues) {
        setValidation({ runnable: false, issues: e.body.issues });
        setValidated(graph);
      }
    }
  }
  const selectedNode = draft.nodes.find((n) => n.id === selected[0]);
  function updateNode(patch: Partial<GraphNode>) {
    if (selectedNode)
      update({
        ...draft,
        nodes: draft.nodes.map((node) =>
          node.id === selectedNode.id ? { ...node, ...patch } : node,
        ),
      });
  }
  function add(kind: string, position?: { x: number; y: number }) {
    if (draft.nodes.length >= 100) {
      notes.fail("canvas", "A design can have at most 100 nodes.");
      return;
    }
    const spec = component(kind);
    if (spec?.singleton && draft.nodes.some((n) => n.kind === kind)) return;
    const { x, y } = position || flow.current?.place() || { x: 80, y: 80 };
    const id = `${kind}-${crypto.randomUUID().slice(0, 8)}`,
      node = {
        id,
        kind,
        name: spec?.label || kind,
        x: Math.max(0, x),
        y: Math.max(0, y),
        config: Object.fromEntries(
          (spec?.config || [])
            .filter((f: Entity) => f.default !== undefined)
            .map((f: Entity) => [f.key, f.default]),
        ),
      };
    update({ ...draft, nodes: [...draft.nodes, node] });
    setSelected([id]);
    if (expanded && window.innerWidth < 900) setPaletteOpen(false);
  }
  return (
    <section
      id="agent-designer"
      className={expanded ? "has-expanded-workspace" : undefined}
      aria-label="Agent designer"
    >
      {context && (
        <div
          role="menu"
          aria-label="Node actions"
          className="node-context-menu"
          style={{
            left: Math.min(context.x, window.innerWidth - 230),
            top: Math.min(context.y, window.innerHeight - 210),
          }}
          onPointerDown={(event) => event.stopPropagation()}
          onKeyDown={(event) => {
            if (event.key === "Escape") setContext(null);
          }}
        >
          <button
            role="menuitem"
            autoFocus
            onClick={() => {
              setSelected([context.id]);
              setContext(null);
              requestAnimationFrame(() =>
                document.getElementById("design-node-name")?.focus(),
              );
            }}
          >
            Configure node
          </button>
          <button
            role="menuitem"
            disabled={
              !writable ||
              ["input", "output"].includes(
                draft.nodes.find((n) => n.id === context.id)?.kind || "",
              )
            }
            onClick={() => {
              const original = draft.nodes.find((n) => n.id === context.id)!;
              const clone = {
                ...structuredClone(original),
                id: `${original.kind}-${crypto.randomUUID().slice(0, 8)}`,
                name: `${original.name} copy`,
                x: original.x + 40,
                y: original.y + 40,
              };
              if (draft.nodes.length < 100) {
                update({ ...draft, nodes: [...draft.nodes, clone] });
                setSelected([clone.id]);
              } else notes.fail("canvas", "A design can have at most 100 nodes.");
              setContext(null);
            }}
          >
            Duplicate node
          </button>
          <button
            role="menuitem"
            disabled={!writable}
            onClick={() => {
              update({
                ...draft,
                edges: draft.edges.filter(
                  (edge) => edge.from !== context.id && edge.to !== context.id,
                ),
              });
              setContext(null);
            }}
          >
            Disconnect node
          </button>
          <button
            role="menuitem"
            disabled={
              !writable ||
              ["input", "output"].includes(
                draft.nodes.find((n) => n.id === context.id)?.kind || "",
              )
            }
            onClick={() => {
              remove();
              setContext(null);
            }}
          >
            Delete node
          </button>
        </div>
      )}
      <div className="toolbar">
        <label className="field">
          Design
          <Select
            id="design-list"
            value={draft.id || ""}
            onChange={(event) => {
              const item = items(designs.data).find(
                (d) => d.id === event.target.value,
              );
              open((item as GraphDraft) || blankGraph(project || onlyProject));
            }}
          >
            <option value="">New design</option>
            {items(designs.data)
              .filter((d) => !project || d.project_id === project || d.id === draft.id)
              .map((d) => (
                <option key={d.id} value={d.id}>
                  {d.name} revision {d.revision}
                </option>
              ))}
          </Select>
        </label>
        <label className="field">
          Template (optional)
          <Select
            id="design-template"
            value=""
            onChange={(event) => {
              const template = items(templates.data).find(
                (t) => t.id === event.target.value,
              );
              if (template)
                open(
                  {
                    ...fromGraph(template.graph, newProject, template.name),
                    output: template.output,
                  },
                  true,
                );
            }}
          >
            <option value="">Choose a starter (optional)</option>
            {items(templates.data).map((t) => (
              <option key={t.id} value={t.id}>
                {t.name}
              </option>
            ))}
          </Select>
        </label>
        <div className="button-row">
          <button
            id="design-new"
            onClick={() => open(blankGraph(newProject))}
          >
            Start from scratch
          </button>
          <button onClick={() => file.current?.click()}>Import graph</button>
          <button
            onClick={() => {
              let text = "";
              try {
                text = exportGraph(draft);
              } catch (e) {
                setError(errorMessage(e));
                return;
              }
              setError("");
              const blob = new Blob([text], { type: "application/json" });
              const url = URL.createObjectURL(blob),
                link = document.createElement("a");
              link.href = url;
              link.download = `${draft.name || "agent"}.json`;
              link.click();
              URL.revokeObjectURL(url);
            }}
          >
            Export graph
          </button>
          <button
            id="design-save"
            className="primary"
            disabled={!writable || saving}
            onClick={() => void save()}
          >
            {saving ? "Saving…" : "Save revision"}
          </button>
        </div>
        <input
          ref={file}
          type="file"
          accept="application/json"
          hidden
          onChange={async (event) => {
            const input = event.target,
              upload = input.files?.[0];
            input.value = "";
            if (!upload) return;
            if (upload.size > mostFileBytes) {
              setError("Graph imports can be at most 3 MiB.");
              return;
            }
            try {
              const text = await upload.text();
              if (!file.current) return; // the person left the page
              open(importGraph(text, latest.current.newProject), true);
            } catch (e) {
              setError(errorMessage(e));
            }
          }}
        />
      </div>
      {conflict && (
        <div className="feedback error">
          <p>A newer revision is available. Your unsaved graph remains open.</p>
          <button
            onClick={() => {
              const started = generation.current;
              setError("");
              void request<GraphDraft>(`/api/v1/agent-designs/${draft.id}`)
                .then((value) => {
                  if (generation.current === started) open(value);
                })
                .catch((e) => {
                  if (generation.current === started) setError(errorMessage(e));
                });
            }}
          >
            Load latest revision
          </button>
        </div>
      )}
      <DataState
        loading={designs.loading && !designs.data}
        error={designs.error}
        onRetry={designs.reload}
      >
        <div className="form-grid">
          <label className="field">
            Project
            <Select
              id="design-project"
              disabled={!!draft.id || !writable}
              value={draft.project_id}
              onChange={(e) => update({ ...draft, project_id: e.target.value })}
            >
              <option value="">Choose project</option>
              {items(projects.data).map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </Select>
          </label>
          <label className="field">
            Name
            <input
              id="design-name"
              value={draft.name}
              disabled={!writable}
              onChange={(e) => update({ ...draft, name: e.target.value })}
            />
          </label>
          <label className="field field-wide">
            Description
            <textarea
              id="design-description"
              value={draft.description}
              disabled={!writable}
              onChange={(e) =>
                update({ ...draft, description: e.target.value })
              }
            />
          </label>
        </div>
        {/* One row that is always there, so a message never moves the canvas. */}
        <div className="designer-status">
          <p id="design-revision" role="status">
            {draft.revision ? `Revision ${draft.revision}` : "New design"}
            {dirty ? ", unsaved changes" : ""}
          </p>
          <div id="design-message">
            <Feedback error={error} />
            <PageNotice message={message} onDismiss={() => setMessage("")} />
          </div>
        </div>
        <div
          className={`agent-graph-workspace${expanded ? " designer-expanded" : ""}`}
        >
          <div className="toolbar">
            <div className="button-row">
              {expanded && (
                <>
                  <label className="expanded-name">
                    Name
                    <input
                      aria-label="Expanded design name"
                      value={draft.name}
                      onChange={(event) =>
                        update({ ...draft, name: event.target.value })
                      }
                    />
                  </label>
                  <button
                    className="primary"
                    disabled={!writable || saving}
                    onClick={() => void save()}
                  >
                    Save graph
                  </button>
                </>
              )}
              <button
                id="design-undo"
                disabled={!writable || !state.past.length}
                onClick={() => dispatch({ type: "undo" })}
              >
                Undo
              </button>
              <button
                id="design-redo"
                disabled={!writable || !state.future.length}
                onClick={() => dispatch({ type: "redo" })}
              >
                Redo
              </button>
              <button disabled={!writable || !selected.length} onClick={copy}>
                Copy nodes
              </button>
              <button disabled={!writable || !copied.current} onClick={paste}>
                Paste nodes
              </button>
              <button disabled={!writable || !(selected.length || chosenEdges.length)} onClick={remove}>
                Delete selection
              </button>
              <button
                onClick={() => setZoom((z) => Math.max(0.3, z - 0.1))}
                aria-label="Zoom out"
              >
                −
              </button>
              <span>{Math.round(zoom * 100)}%</span>
              <button
                onClick={() => setZoom((z) => Math.min(1.5, z + 0.1))}
                aria-label="Zoom in"
              >
                +
              </button>
              <button
                onClick={() => {
                  flow.current?.fit();
                  scroller.current?.scrollIntoView({ block: "nearest" });
                }}
              >
                Fit graph
              </button>
              <button
                aria-pressed={expanded}
                onClick={() => {
                  setExpanded(!expanded);
                  if (!expanded && window.innerWidth < 900)
                    setPaletteOpen(false);
                }}
              >
                <Icon name={expanded ? "close" : "expand"} />
                {expanded ? "Exit expanded view" : "Expand workspace"}
              </button>
              <label>
                <input
                  id="design-snap"
                  type="checkbox"
                  checked={snap}
                  onChange={(e) => setSnap(e.target.checked)}
                />{" "}
                Snap to grid
              </label>
              {/* Last, so a message never moves the buttons before it. */}
              {expanded && <span role="status">{message}</span>}
              {expanded && error && (
                <span role="alert" className="feedback error">
                  {error}
                </span>
              )}
            </div>
          </div>
          {notes.at("canvas")}
          <p className="graph-help">
            Drag components onto the canvas. Move nodes by their labels, connect
            output and input handles, and right-click a node to configure it.
            Drag the background to pan. Hold Shift, Ctrl or Command and click to select several nodes.
          </p>
          <div className="graph-workbench">
            <aside className="graph-palette">
              <details
                open={paletteOpen}
                onToggle={(event) => setPaletteOpen(event.currentTarget.open)}
              >
                <summary>Components</summary>
                <div className="component-picker">
                  <label className="field">
                    Find component
                    <input
                      value={search}
                      onChange={(e) => setSearch(e.target.value)}
                    />
                  </label>
                  <DataState
                    loading={registry.loading && !registry.data}
                    error={registry.error}
                    onRetry={registry.reload}
                  >
                    {components
                      .filter((c: Entity) =>
                        `${c.label} ${c.kind} ${c.description}`
                          .toLowerCase()
                          .includes(search.toLowerCase()),
                      )
                      .map((c: Entity) => (
                        <button
                          key={c.kind}
                          data-design-add={c.kind}
                          draggable={writable}
                          onDragStart={(event) => {
                            event.dataTransfer.setData(
                              "application/kionga-component",
                              c.kind,
                            );
                            event.dataTransfer.effectAllowed = "copy";
                          }}
                          title={c.description}
                          disabled={
                            !writable ||
                            (c.singleton &&
                              draft.nodes.some((n) => n.kind === c.kind))
                          }
                          onClick={() => add(c.kind)}
                        >
                          {c.label}
                        </button>
                      ))}
                  </DataState>
                </div>
              </details>
            </aside>
            <div
              ref={scroller}
              className="graph-canvas-scroll"
              tabIndex={0}
              aria-label="Agent graph canvas"
              onKeyDown={(event) => {
                if (
                  (event.target as HTMLElement).matches("input,textarea,select")
                )
                  return;
                const meta = event.ctrlKey || event.metaKey;
                if (meta && event.key.toLowerCase() === "z") {
                  event.preventDefault();
                  dispatch({ type: event.shiftKey ? "redo" : "undo" });
                } else if (meta && event.key.toLowerCase() === "c") {
                  event.preventDefault();
                  copy();
                } else if (meta && event.key.toLowerCase() === "v") {
                  event.preventDefault();
                  if (writable) paste();
                } else if (
                  ["Delete", "Backspace"].includes(event.key) &&
                  writable
                ) {
                  event.preventDefault();
                  remove();
                } else if (event.key === "Escape") {
                  setConnecting(null);
                  setSelected([]);
                } else if (
                  ["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"].includes(
                    event.key,
                  ) &&
                  writable &&
                  selected.length
                ) {
                  event.preventDefault();
                  const move = snap || event.shiftKey ? 20 : 5,
                    dx =
                      event.key === "ArrowLeft"
                        ? -move
                        : event.key === "ArrowRight"
                          ? move
                          : 0,
                    dy =
                      event.key === "ArrowUp"
                        ? -move
                        : event.key === "ArrowDown"
                          ? move
                          : 0;
                  update({
                    ...draft,
                    nodes: draft.nodes.map((n) =>
                      selected.includes(n.id)
                        ? {
                            ...n,
                            x: Math.max(
                              0,
                              snap
                                ? Math.round((n.x + dx) / 20) * 20
                                : n.x + dx,
                            ),
                            y: Math.max(
                              0,
                              snap
                                ? Math.round((n.y + dy) / 20) * 20
                                : n.y + dy,
                            ),
                          }
                        : n,
                    ),
                  });
                }
              }}
            >
              <div id="design-canvas" className="agent-flow-surface">
                <GraphCanvas
                  ref={flow}
                  label="Agent graph editor"
                  editable={writable}
                  zoom={zoom}
                  onZoom={setZoom}
                  snap={snap}
                  onSelect={(ids) =>
                    ids.length ? setSelected(ids) : setSelectedNodes([])
                  }
                  onSelectEdges={(ids) => {
                    if (ids.length) setSelectedNodes([]);
                    setSelectedEdges(ids);
                  }}
                  onDragStart={() => update(current.current, true)}
                  onPositions={(positions) =>
                    update(
                      {
                        ...current.current,
                        nodes: current.current.nodes.map((node) =>
                          positions[node.id]
                            ? { ...node, ...positions[node.id] }
                            : node,
                        ),
                      },
                      false,
                    )
                  }
                  onAdd={add}
                  onConnect={(from, to, port) =>
                    connect(to, { id: from, port })
                  }
                  canConnect={(from, to, port) =>
                    !portsIssue(current.current, from, to, port)
                  }
                  onContext={(event, id) => {
                    setSelected([id]);
                    setContext({ id, x: event.clientX, y: event.clientY });
                  }}
                  edges={draft.edges.map((edge, index) => ({
                    id: edgeID(edge, index),
                    selected: chosenEdges.includes(edge),
                    from: edge.from,
                    to: edge.to,
                    port: portOf(edge),
                    status: activeEdge(edge, nodeStatus, portOf(edge)) ? "running" : undefined,
                    label: portOf(edge) !== "out" ? portOf(edge) : undefined,
                  }))}
                  nodes={draft.nodes.map((node) => ({
                    id: node.id,
                    x: node.x,
                    y: node.y,
                    selected: selected.includes(node.id),
                    inputs: node.kind !== "input",
                    outputs: ports(node),
                    dragHandle: ".graph-node-body",
                    content: (
                      <div
                        className={`design-node design-node-card${selected.includes(node.id) ? " selected" : ""}${nodeStatus[node.id]?.status ? ` run-${nodeStatus[node.id].status}` : ""}`}
                        data-design-node={node.id}
                      >
                        {node.kind !== "input" && (
                          <button
                            className="graph-input nodrag"
                            data-design-in={node.id}
                            aria-label={`Connect to ${nodeName(node.id)}`}
                            disabled={!writable || !connecting}
                            onClick={() => connect(node.id)}
                          >
                            In
                          </button>
                        )}
                        <div
                          className="graph-node-body"
                          data-design-select={node.id}
                          role="button"
                          tabIndex={0}
                          aria-label={`${node.kind} ${node.name} ${node.id}`}
                          aria-description={nodeStatus[node.id]?.status}
                          aria-pressed={selected.includes(node.id)}
                          onKeyDown={(event) => {
                            if (event.key === "Enter" || event.key === " ") {
                              event.preventDefault();
                              setSelected([node.id]);
                            }
                          }}
                        >
                          <span>{node.kind}{nodeStatus[node.id]?.status &&
                            <b className="node-activity">{nodeStatus[node.id].status}</b>}</span>
                          <strong>{node.name}</strong>
                          <code>{node.id}</code>
                        </div>
                        <div className="graph-ports">
                          {ports(node).map((port: string) => (
                            <button
                              className="nodrag"
                              key={port}
                              data-design-out={node.id}
                              data-design-port={port}
                              aria-label={`Connect ${nodeName(node.id)} ${port}`}
                              aria-pressed={
                                connecting?.id === node.id &&
                                connecting.port === port
                              }
                              disabled={!writable}
                              onClick={() =>
                                setConnecting({ id: node.id, port })
                              }
                            >
                              {port}
                            </button>
                          ))}
                        </div>
                      </div>
                    ),
                  }))}
                >
                  {writable && !draft.nodes.length && (
                    <div className="design-start">
                      <div className="design-start-art" aria-hidden="true">
                        <svg viewBox="0 0 240 88" fill="none" stroke="currentColor">
                          <path d="M23 44H217" opacity=".5" />
                          <path className="route-pulse" pathLength="100" strokeDasharray="9 91" d="M23 44H217" />
                          <rect x="3" y="34" width="20" height="20" rx="6" />
                          <path d="M9 44h8m-3-3 3 3-3 3M217 44l10-10 10 10-10 10Z" strokeWidth="1.8" />
                          <circle cx="120" cy="44" r="41" strokeDasharray="2 6" />
                        </svg>
                        <Portrait shape="orbit" active />
                      </div>
                      <strong>Start your graph</strong>
                      <p>Drag a component here or start with a connected pair.</p>
                      <button type="button" onClick={() => {
                        const { nodes, edges } = starterGraph(draft.project_id);
                        update({ ...draft, nodes, edges });
                        setSelected([]);
                        setConnecting(null);
                        // New nodes stay hidden until React Flow measures them.
                        scroller.current?.focus({ preventScroll: true });
                        requestAnimationFrame(() => flow.current?.fit());
                      }}>Add input and output</button>
                    </div>
                  )}
                </GraphCanvas>
              </div>
            </div>
            <aside className="graph-inspector">
              {selectedNode ? (
                <>
                  <h2>Node settings</h2>
                  {components.length > 0 && !component(selectedNode.kind) && (
                    <p className="feedback error">
                      This Kionga has no component {selectedNode.kind}. Remove the node, or the design cannot run.
                    </p>
                  )}
                  <label className="field">
                    Label
                    <input
                      id="design-node-name"
                      disabled={!writable}
                      value={selectedNode.name}
                      onChange={(e) => updateNode({ name: e.target.value })}
                    />
                  </label>
                  <label className="field">
                    Group
                    <input
                      disabled={!writable}
                      value={selectedNode.group || ""}
                      onChange={(e) => updateNode({ group: e.target.value })}
                    />
                  </label>
                  {(component(selectedNode.kind)?.config || []).map(
                    (field: Entity) => {
                      const value =
                          selectedNode.config?.[field.key] ??
                          field.default ??
                          "",
                        own = (resources[field.resource] || []).filter(
                          (r) =>
                            !r.project_id || r.project_id === draft.project_id,
                        ),
                        options =
                          field.resource === "model"
                            ? [
                                { id: "llm", name: "Platform chat model" },
                                ...own,
                              ]
                            : own;
                      const control = (
                        <label className="field" key={field.key}>
                          {field.label}
                          {field.type === "enum" ? (
                            <Select
                              disabled={!writable}
                              value={String(value)}
                              onChange={(e) =>
                                updateNode({
                                  config: {
                                    ...(selectedNode.config || {}),
                                    [field.key]: e.target.value,
                                  },
                                })
                              }
                            >
                              {(field.options || []).map((option: string) => (
                                <option key={option}>{option}</option>
                              ))}
                            </Select>
                          ) : field.type === "resource" ? (
                            <Select
                              disabled={!writable}
                              value={String(value)}
                              onChange={(e) =>
                                updateNode({
                                  config: {
                                    ...(selectedNode.config || {}),
                                    [field.key]: e.target.value,
                                  },
                                })
                              }
                            >
                              <option value="">Choose resource</option>
                              {options.map((r) => (
                                <option
                                  key={r.id || r.name}
                                  value={
                                    field.resource === "tool" ? r.name : r.id
                                  }
                                >
                                  {r.name || r.design_name || r.id}
                                  {r.version ? ` v${r.version}` : ""}
                                </option>
                              ))}
                              {value &&
                                !options.some(
                                  (r) => (r.id || r.name) === value,
                                ) && (
                                  <option value={String(value)}>
                                    {String(value)} (unavailable)
                                  </option>
                                )}
                            </Select>
                          ) : ["template", "expression", "json"].includes(
                              field.type,
                            ) ? (
                            <CodeEditor
                              disabled={!writable}
                              label={field.label}
                              language={field.type === "json" ? "json" : "text"}
                              value={String(value)}
                              onChange={(event) =>
                                updateNode({
                                  config: {
                                    ...(selectedNode.config || {}),
                                    [field.key]: event.target.value,
                                  },
                                })
                              }
                            />
                          ) : (
                            <input
                              disabled={!writable}
                              type={
                                field.type === "integer" ? "number" : "text"
                              }
                              min={field.minimum}
                              max={field.maximum}
                              value={String(value)}
                              onChange={(e) =>
                                updateNode({
                                  config: {
                                    ...(selectedNode.config || {}),
                                    [field.key]: e.target.value,
                                  },
                                })
                              }
                            />
                          )}
                          <small>{field.resource === "knowledge_base" ? knowledgeHelp(options.find((r) => r.id === value), field.help) : field.help}</small>
                        </label>
                      );
                      if (field.resource === "knowledge_base" && resources.knowledge_base && !own.length)
                        return (
                          <Fragment key={field.key}>
                            {control}
                            <p className="graph-help">
                              No knowledge you can search in this project. Create a RAG and index a source in <a href={`/console/rags?project=${encodeURIComponent(draft.project_id)}`}>RAGs</a>.
                            </p>
                          </Fragment>
                        );
                      if (!writable || selectedNode.kind !== "model" || field.key !== "system") return control;
                      return (
                        <div className="field" key={selectedNode.id + "-personality"}>
                          {(selectedNode.config?.model || "llm") === "llm" ? (
                            <ModelPersonality
                              system={String(value)}
                              limit={field.max_length || 8000}
                              onApply={system => updateNode({ config: { ...selectedNode.config, system } })}
                            />
                          ) : (
                            <small>Choose the platform chat model to use personality and system instructions.</small>
                          )}
                          {control}
                        </div>
                      );
                    },
                  )}
                  <h3>Connections</h3>
                  {draft.edges
                    .filter(
                      (e) =>
                        e.from === selectedNode.id || e.to === selectedNode.id,
                    )
                    .map((edge, i) => (
                      <div className="connection-row" key={i}>
                        <span>{shownEdge(edge)}</span>
                        <button
                          disabled={!writable}
                          aria-label={`Remove connection ${spokenEdge(edge)}`}
                          onClick={() => disconnect([edge])}
                        >
                          Remove
                        </button>
                      </div>
                    ))}
                  <button
                    disabled={
                      !writable ||
                      ["input", "output"].includes(selectedNode.kind)
                    }
                    onClick={remove}
                  >
                    Remove node
                  </button>
                </>
              ) : (
                <p>Select a node to configure its resources and connections.</p>
              )}
            </aside>
          </div>
        </div>
        {!!draft.history?.length && (
          <details>
            <summary>Revision history</summary>
            <ul>
              {draft.history
                .slice()
                .reverse()
                .map((revision: Entity) => (
                  <li key={revision.revision}>
                    Revision {revision.revision}
                    <button
                      data-design-restore={revision.revision}
                      disabled={!writable}
                      onClick={() => {
                        if (
                          !window.confirm(
                            `Restore revision ${revision.revision} as unsaved changes?`,
                          )
                        )
                          return;
                        update({
                          ...draft,
                          name: revision.name,
                          description: revision.description || "",
                          nodes: structuredClone(revision.nodes),
                          edges: structuredClone(revision.edges),
                          settings: revision.settings,
                          output: revision.output,
                        });
                        setMessage(
                          `Revision ${revision.revision} restored. Save to create a new revision.`,
                        );
                      }}
                    >
                      Restore
                    </button>
                  </li>
                ))}
            </ul>
          </details>
        )}
        <div id="design-graph-summary" role="status">
          <strong className={!writable ? undefined : issues.length ? "blocked" : saved ? "saved" : undefined}>
            {!writable ? "View only" : issues.length ? "Cannot be saved yet" : saved ? "Saved" : "Can be saved"}
          </strong>{" "}
          <span>
            {counted(draft.nodes.length, "node")}, {counted(draft.edges.length, "connection")}
          </span>{" "}
          <span>{issues.join(" ") || runState(validation, validated === identical.of(draft))}</span>
        </div>
        <DesignStudio
          draft={draft}
          dirty={dirty}
          writable={writable}
          validation={validation}
          validated={validated === identical.of(draft)}
          onValidate={validate}
          validateNote={notes.at("validate")}
          onIssueNode={(id) => {
            setSelected([id]);
            // The canvas is far above the findings, so bring it back.
            flow.current?.show(id);
            scroller.current?.scrollIntoView?.({ block: "nearest" });
            scroller.current?.focus({ preventScroll: true });
          }}
          onSettingsChange={(settings) => update({ ...draft, settings })}
          onOutputChange={(output) => update({ ...draft, output })}
          nodeStatus={nodeStatus}
          onNodeStatus={(id, status, port) => {
            if (id) setNodeStatus(old => ({ ...old, [id]: { status, port } }));
            else if (status === "end") {
              // Keep the outcomes. An interrupted node can have no final event.
              setNodeStatus(old => Object.fromEntries(Object.entries(old).filter(
                ([, node]) => !["running", "retrying", "waiting"].includes(node.status),
              )));
            } else setNodeStatus({});
          }}
        />
      </DataState>
    </section>
  );
}
function historyReplace(url: URL) {
  window.history.replaceState(window.history.state, "", url);
}
