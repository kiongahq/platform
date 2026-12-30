import type { Entity } from "@/lib/types";
export type GraphNode = {
  id: string;
  kind: string;
  name: string;
  x: number;
  y: number;
  config: Entity;
  group?: string;
  [key: string]: any;
};
export type GraphEdge = {
  from: string;
  to: string;
  from_port?: string;
  to_port?: string;
  [key: string]: any;
};
export type NodeActivity = Record<string, { status: string; port?: string }>;

// An active destination alone does not tell us which branch was taken.
export function activeEdge(edge: GraphEdge, activity: NodeActivity, port = edge.from_port || "out") {
  return activity[edge.to]?.status === "running" &&
    activity[edge.from]?.port === port;
}

export type GraphDraft = {
  id?: string;
  project_id: string;
  name: string;
  description: string;
  revision: number;
  nodes: GraphNode[];
  edges: GraphEdge[];
  settings?: Entity;
  /** What a finished reply must look like. Left out, any text is accepted. */
  output?: { format: "json"; required_keys?: string[] };
  schema_version?: number;
  [key: string]: any;
};
export function blankGraph(project = ""): GraphDraft {
  return {
    project_id: project,
    name: "New agent",
    description: "",
    revision: 0,
    nodes: [
      { id: "input", kind: "input", name: "Input", x: 40, y: 100, config: {} },
      {
        id: "output",
        kind: "output",
        name: "Output",
        x: 460,
        y: 100,
        config: {},
      },
    ],
    edges: [{ from: "input", to: "output" }],
  };
}
export function graphPayload(draft: GraphDraft) {
  return {
    project_id: draft.project_id,
    name: trimmed(draft.name),
    description: trimmed(draft.description || ""),
    revision: draft.revision,
    nodes: draft.nodes.map((node) => ({
      id: node.id,
      kind: node.kind,
      name: node.name,
      x: node.x,
      y: node.y,
      ...(node.group ? { group: node.group } : {}),
      config: Object.fromEntries(
        Object.entries(node.config || {}).map(([key, value]) => [
          key,
          String(value),
        ]),
      ),
    })),
    edges: draft.edges,
    ...(draft.settings ? { settings: draft.settings } : {}),
    ...(draft.output ? { output: draft.output } : {}),
  };
}
/** What a check of the graph depends on. Moving a node on the canvas changes nothing. */
export function behaviour(draft: GraphDraft) {
  const { project_id, nodes, edges, settings } = graphPayload(draft);
  return JSON.stringify([project_id, nodes.map(({ x, y, ...node }) => node), edges, settings]);
}
export function reachable(from: string, to: string, edges: GraphEdge[]) {
  const seen = new Set<string>(),
    pending = [from];
  while (pending.length) {
    const id = pending.pop()!;
    if (id === to) return true;
    if (seen.has(id)) continue;
    seen.add(id);
    for (const edge of edges) if (edge.from === id) pending.push(edge.to);
  }
  return false;
}
export function connectionIssue(
  draft: GraphDraft,
  from: string,
  to: string,
  port = "out",
  /** The first output of the source, which a connection without a port uses. */
  first = "out",
) {
  const source = draft.nodes.find((n) => n.id === from),
    target = draft.nodes.find((n) => n.id === to);
  if (
    !source ||
    !target ||
    from === to ||
    source.kind === "output" ||
    target.kind === "input"
  )
    return "Choose two different compatible ports.";
  if (
    draft.edges.some(
      (e) => e.from === from && e.to === to && (e.from_port || first) === port && (e.to_port || "in") === "in",
    )
  )
    return "These ports are already connected.";
  if (draft.edges.length >= 300)
    return "A design can have at most 300 connections.";
  if (reachable(to, from, draft.edges))
    return "That connection would create a cycle.";
  return "";
}
/** Makes every label of a list the only one of its kind, as somebody sees them: a key follows a label that something else has as well, until none is left. A key from a file can be written like the end of another label; what still looks alike then gets its place in the list, and no two have one place. */
function distinct(items: { label: string; key: string }[]) {
  const labels = items.map(({ label }) => label);
  const named = new Set<number>(), numbered = new Set<number>();
  for (;;) {
    const seen = labels.map(visible), uses = new Map<string, number>();
    for (const label of seen) uses.set(label, (uses.get(label) || 0) + 1);
    const alike = [...labels.keys()].filter((at) => uses.get(seen[at])! > 1);
    const done = alike.some((at) => !named.has(at)) ? named : numbered, open = alike.filter((at) => !done.has(at));
    if (!open.length) return labels;
    for (const at of open) {
      labels[at] += ` (${done === named ? items[at].key : at + 1})`;
      done.add(at);
    }
  }
}
/** How a node is named where one of them is meant, as NodeLabels does in the gateway: its id follows a name that also names another node. */
export function nodeLabels(nodes: GraphNode[]) {
  const labels = distinct(nodes.map(({ id, name }) => ({ label: visible(name || "") ? trimmed(name!) : id, key: id })));
  const byId = new Map(nodes.map(({ id }, at) => [id, labels[at]]));
  return (id: string) => byId.get(id) || id;
}
/** How a connection is named. Names can hold a port or the word between two of them, so whole labels are compared. A connection from a file can leave out its ports: portOf names the output it uses, and every component's input is "in". */
export function connectionLabels(edges: GraphEdge[], nodeName: (id: string) => string, between: string, portOf = (edge: GraphEdge) => edge.from_port || "out") {
  // A graph from a file can hold one connection twice, so a later one gets its place in the list.
  const used = new Set<string>();
  const labels = distinct(edges.map((edge, at) => {
    const from = portOf(edge), key = [edge.from, from, edge.to, ...(edge.to_port && edge.to_port !== "in" ? [edge.to_port] : [])].join(" ");
    const again = used.has(visible(key));
    used.add(visible(key));
    return {
      label: `${nodeName(edge.from)}${from !== "out" ? ` (${from})` : ""} ${between} ${nodeName(edge.to)}`,
      key: again ? `${key}, connection ${at + 1}` : key,
    };
  }));
  const byEdge = new Map(edges.map((edge, at) => [edge, labels[at]]));
  return (edge: GraphEdge) => byEdge.get(edge)!;
}

export function graphIssues(draft: GraphDraft) {
  return [
    !draft.project_id ? "Choose a project." : "",
    !filled(draft.name) ? "Enter a design name." : "",
    draft.nodes.length > 100 ? "A design can have at most 100 nodes." : "",
    draft.edges.length > 300
      ? "A design can have at most 300 connections."
      : "",
    draft.nodes.some((n) => !filled(n.name)) ? "Give every node a name." : "",
  ].filter(Boolean);
}
/** The parts of a draft that validation checks, as text to compare. */
export function checkedGraph(draft: GraphDraft) {
  const { project_id, nodes, edges, settings } = graphPayload(draft);
  return JSON.stringify([project_id, nodes, edges, settings]);
}
/** Tells whether two drafts are one graph. The gateway completes a graph that it
 * saves, with default settings and ports for example, and sorts its fields. What
 * comes back is still the graph that was sent, so that pair is remembered here.
 * Nothing else that looks alike counts as the same. */
export function graphIdentity() {
  const sent = new Map<string, string>();
  const of = (draft: GraphDraft) => {
    const text = checkedGraph(draft);
    return sent.get(text) ?? text;
  };
  return {
    of,
    saved(before: GraphDraft, after: GraphDraft) {
      const graph = of(before);
      sent.set(checkedGraph(after), graph);
    },
  };
}
/** Says whether a graph can run, using only a validation of exactly that graph. */
export function runState(validation: Entity | null, current: boolean) {
  if (!validation) return "Validate it to see whether it can run.";
  if (!current) return "It changed since the last validation. Validate it again to see whether it can run.";
  if (validation.runnable) return "It can run.";
  const errors = (validation.issues || []).filter((issue: Entity) => issue.severity === "error").length;
  return `It cannot run yet${errors ? `: ${errors} ${errors === 1 ? "problem" : "problems"} listed under Validation` : ""}.`;
}
export function fromGraph(
  value: Entity,
  project: string,
  name = "Imported agent",
): GraphDraft {
  const graph = value.graph || value;
  return {
    ...blankGraph(project),
    name,
    description: graph.description || "",
    schema_version: graph.schema_version,
    settings: graph.settings,
    output: graph.output,
    nodes: (graph.nodes || []).map((node: Entity, i: number) => ({
      ...node,
      config: node.config || {},
      x: node.x ?? 40 + (i % 4) * 240,
      y: node.y ?? 80 + Math.floor(i / 4) * 160,
    })),
    edges: graph.edges || [],
  };
}

const plain = (value: unknown): value is Entity =>
  typeof value === "object" && value !== null && !Array.isArray(value);
/** Text without the spaces around it, by the server's rules: they differ from trim() in two characters. */
const space = /[^\S\ufeff]|\u0085/;
const spaces = new RegExp(`(?:${space.source})+`, "g");
/** What a page shows of a text, as visible does in the gateway: several spaces are one, and characters such as a zero-width space are nothing. An accent can be stored on its own or with its letter (NFC). */
const visible = (text: string) => trimmed(text.replace(/[\p{Cf}\p{Default_Ignorable_Code_Point}]/gu, "").replace(spaces, " ")).normalize("NFC");
function trimmed(text: string) {
  let from = 0,
    to = text.length;
  while (from < to && space.test(text[from])) from++;
  while (from < to && space.test(text[to - 1])) to--;
  return text.slice(from, to);
}
const filled = (value: unknown) => typeof value === "string" && trimmed(value) !== "";
const none = (value: unknown) => value === undefined || value === null;
const optional = (value: unknown, type: string) =>
  none(value) || (typeof value === type && (type !== "number" || Number.isFinite(value)));
/** The server reads these as whole numbers and refuses any other. Says what is wrong, or "". */
const wholeIssue = (value: unknown) =>
  none(value) || Number.isSafeInteger(value)
    ? ""
    : Number.isInteger(value) || value === Infinity || value === -Infinity // as JSON.parse reads 1e999
      ? "is out of range"
      : "is not a whole number";
const limitNames: Record<string, string> = {
  max_steps: "maximum execution steps", timeout_seconds: "timeout", max_tokens: "maximum tokens",
};
const limits = Object.keys(limitNames);

/** An empty rule asks for nothing, as on the server. */
const emptyRule = (output: Entity) => !output.format && !output.required_keys?.length;

/** Says why the canvas cannot open what a file holds, or "" when it can. */
function importIssue(graph: unknown) {
  if (!plain(graph) || !Array.isArray(graph.nodes)) return "it has no list of nodes";
  if (!optional(graph.edges, "object") || (graph.edges && !Array.isArray(graph.edges)))
    return "its connections are not a list";
  if (graph.nodes.length > 100) return "it has more than 100 nodes";
  if (graph.edges?.length > 300) return "it has more than 300 connections";
  const ids = new Set<string>();
  for (const [index, node] of graph.nodes.entries()) {
    const which = `node ${index + 1}`;
    if (!plain(node) || !filled(node.id)) return `${which} has no ID`;
    if (!filled(node.kind)) return `${which} does not say which component it is`;
    if (ids.has(node.id)) return `two nodes have the ID ${node.id}`;
    ids.add(node.id);
    if (!optional(node.name, "string") || !optional(node.group, "string"))
      return `the name or group of ${which} is not text`;
    if (!optional(node.x, "number") || !optional(node.y, "number"))
      return `the position of ${which} is not a usable number`;
    if (
      !optional(node.config, "object") || Array.isArray(node.config) ||
      Object.values(node.config || {}).some((value) => !["string", "number", "boolean"].some((type) => optional(value, type)))
    )
      return `the configuration of ${which} has a value that is not text, a usable number, or true or false`;
  }
  for (const [index, edge] of (graph.edges || []).entries()) {
    const which = `connection ${index + 1}`;
    if (!plain(edge) || !ids.has(edge.from) || !ids.has(edge.to))
      return `${which} does not join two nodes of the graph`;
    if (!optional(edge.from_port, "string") || !optional(edge.to_port, "string"))
      return `the ports of ${which} are not text`;
  }
  if (!optional(graph.name, "string") || !optional(graph.description, "string"))
    return "its name or description is not text";
  if (wholeIssue(graph.schema_version)) return `its schema version ${wholeIssue(graph.schema_version)}`;
  const part = plain(graph.settings) && limits.find((limit) => wholeIssue(graph.settings[limit]));
  if (part) return `its ${limitNames[part]} ${wholeIssue(graph.settings[part])}`;
  if (
    (graph.settings && !plain(graph.settings)) ||
    (graph.output && (!plain(graph.output) || (graph.output.format !== "json" && !emptyRule(graph.output)) ||
      !(none(graph.output.required_keys) || (Array.isArray(graph.output.required_keys) && graph.output.required_keys.every(filled)))))
  )
    return "its settings or reply format cannot be read";
  return "";
}

/** The named fields of a record that hold something. */
const only = (value: Entity, fields: string[]) =>
  Object.fromEntries(fields.filter((field) => value[field] !== undefined && value[field] !== null).map((field) => [field, value[field]]));

/** A graph file may be as large as this, in bytes. The gateway saves designs up to 2 MiB; the rest is room for the ports and settings that a save fills in. */
export const mostFileBytes = 3 * 1024 * 1024;

/** The text of a graph file that importGraph opens again, with line breaks when
 * there is room for them. A design whose file it would refuse is not written. */
export function exportGraph(draft: GraphDraft) {
  const { name, description, settings, output, schema_version } = draft;
  const { nodes, edges } = graphPayload(draft);
  const graph = { schema_version: schema_version || 2, name, description, nodes, edges, settings, output };
  // An import gives a missing name another one, so it would not come back as it was.
  const unnamed = nodes.find((node) => !filled(node.name));
  const issue = importIssue(JSON.parse(JSON.stringify(graph))) ||
    (!filled(name) && "it has no name") || (unnamed && `the node ${unnamed.id} has no name`);
  if (issue) throw new Error(`This design cannot be exported: ${issue}. Change that, then export it.`);
  for (const space of [2, 0]) {
    const text = JSON.stringify(graph, null, space);
    if (new TextEncoder().encode(text).length <= mostFileBytes) return text;
  }
  throw new Error("This design is larger than 3 MiB, so its file could not be imported again. Shorten the texts in its nodes, then export it.");
}

/** Opens a graph file. A file that the canvas cannot draw is refused as a whole,
 * in words for the person who chose it. Only the fields of a graph are taken:
 * the gateway accepts no others, and nobody has checked them. Everything else is
 * left to validation, which also knows the components of this Kionga. */
export function importGraph(text: string, project: string): GraphDraft {
  let value: any, issue = "";
  try {
    value = JSON.parse(text);
  } catch {
    issue = "it is not a JSON file";
  }
  const graph = plain(value) && value.graph ? value.graph : value;
  issue ||= importIssue(graph);
  if (issue) throw new Error(`This file cannot be imported: ${issue}. The open design is unchanged.`);
  // Wrapped, so that exactly the graph that was checked is opened.
  const draft = fromGraph({ graph }, project, filled(graph.name) ? graph.name : undefined);
  return {
    ...draft,
    settings: graph.settings ? only(graph.settings, limits) : undefined,
    output: graph.output && !emptyRule(graph.output)
      ? { format: "json", ...only(graph.output, ["required_keys"]) }
      : undefined,
    nodes: draft.nodes.map((node) => ({
      id: node.id,
      kind: node.kind,
      name: filled(node.name) ? node.name : node.id,
      x: node.x,
      y: node.y,
      ...only(node, ["group"]),
      // A value without content is an empty text, as on the server.
      config: Object.fromEntries(Object.entries(node.config).map(([key, value]) => [key, value ?? ""])),
    })),
    edges: draft.edges.map((edge) => ({ from: edge.from, to: edge.to, ...only(edge, ["from_port", "to_port"]) })),
  };
}
