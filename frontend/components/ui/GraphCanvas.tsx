"use client";
import {
  forwardRef,
  useState,
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  type ReactNode,
  type MouseEvent,
} from "react";
import {
  ReactFlow,
  useUpdateNodeInternals,
  Background,
  BackgroundVariant,
  Controls,
  MiniMap,
  Handle,
  Position,
  MarkerType,
  type Node,
  type NodeProps,
  type Edge,
  type ReactFlowInstance,
} from "@xyflow/react";
import { clampToVisible, freePosition, type GraphRect } from "./graphBounds";
export type CanvasNode = {
  id: string;
  x: number;
  y: number;
  content: ReactNode;
  selected?: boolean;
  inputs?: boolean;
  outputs?: string[];
  dragHandle?: string;
};
export type CanvasEdge = {
  id: string;
  from: string;
  to: string;
  port?: string;
  label?: string;
  status?: string;
  selected?: boolean;
};
export type GraphCanvasHandle = {
  fit: () => void;
  /** Moves the canvas to one card, large enough to read. */
  show: (id: string) => void;
  /** Free space for a new card in the part of the canvas that is on screen. */
  place: () => { x: number; y: number };
};
// A card that is not measured yet: the width comes from CSS, the height is that of most cards.
const cardSize = { width: 200, height: 140 };
// The minimap draws itself at this size. Setting it in CSS alone crops the drawing.
const minimapSize = { width: 140, height: 90 };
type FlowNode = Node<{
  content: ReactNode;
  inputs: boolean;
  outputs: string[];
}>;
function CanvasCard({ id, data }: NodeProps<FlowNode>) {
  const refresh = useUpdateNodeInternals();
  const portKey = data.outputs.join("|");
  useEffect(() => refresh(id), [id, data.inputs, portKey, refresh]);
  return (
    <>
      {data.inputs && <Handle type="target" position={Position.Left} id="in" />}
      {data.content}
      {data.outputs.map((port, index) => (
        <Handle
          key={port}
          type="source"
          id={port}
          position={Position.Right}
          style={{ top: `${((index + 1) / (data.outputs.length + 1)) * 100}%` }}
        />
      ))}
    </>
  );
}
const nodeTypes = { card: CanvasCard };
/** Shared, controlled graph surface; persisted positions and connections remain owned by callers. */
export const GraphCanvas = forwardRef<
  GraphCanvasHandle,
  {
    children?: ReactNode;
    nodes: CanvasNode[];
    edges: CanvasEdge[];
    editable?: boolean;
    zoom?: number;
    onZoom?: (zoom: number) => void;
    onSelect?: (ids: string[]) => void;
    /** Leave out where connections cannot be changed. They are then not selectable. */
    onSelectEdges?: (ids: string[]) => void;
    onPositions?: (positions: Record<string, { x: number; y: number }>) => void;
    onDragStart?: () => void;
    onConnect?: (from: string, to: string, port: string) => void;
    canConnect?: (from: string, to: string, port: string) => boolean;
    onContext?: (event: MouseEvent, id: string) => void;
    onAdd?: (kind: string, position: { x: number; y: number }) => void;
    snap?: boolean;
    label: string;
  }
>(function GraphCanvas(
  {
    children,
    nodes,
    edges,
    editable = false,
    zoom,
    onZoom,
    onSelect,
    onSelectEdges,
    onPositions,
    onDragStart,
    onConnect,
    canConnect,
    onContext,
    onAdd,
    snap = false,
    label,
  },
  ref,
) {
  const api = useRef<ReactFlowInstance<FlowNode, Edge> | null>(null);
  // React Flow hides a node whose size it doesn't know, and it only reports a size
  // when one changes, so nodes rebuilt from caller data must carry it forward.
  const [sizes, setSizes] = useState<
    Record<string, { width: number; height: number }>
  >({});
  const flowNodes = useMemo<FlowNode[]>(
    () =>
      nodes.map((node) => ({
        id: node.id,
        type: "card",
        position: { x: node.x, y: node.y },
        measured: sizes[node.id],
        selected: node.selected,
        dragHandle: node.dragHandle,
        data: {
          content: node.content,
          inputs: !!node.inputs,
          outputs: node.outputs || [],
        },
      })),
    [nodes, sizes],
  );
  const flowEdges = useMemo<Edge[]>(
    () =>
      edges.map((edge) => ({
        id: edge.id,
        className: edge.status === "running" ? "design-edge edge-active" : "design-edge",
        selected: edge.selected,
        selectable: !!onSelectEdges,
        source: edge.from,
        target: edge.to,
        sourceHandle: edge.port,
        markerEnd: { type: MarkerType.ArrowClosed, width: 18, height: 18 },
        type: "smoothstep",
        label: edge.label,
        labelStyle: { fill: "var(--color-ink)" },
        labelBgStyle: { fill: "var(--color-paper)" },
        style: {
          stroke: edge.selected
            ? "var(--color-accent)"
            : edge.status === "succeeded"
              ? "var(--color-success)"
              : edge.status === "failed"
                ? "var(--color-danger)"
                : "var(--color-muted)",
          strokeWidth: edge.selected ? 3 : 1.5,
        },
      })),
    [edges, !onSelectEdges],
  );
  const surface = useRef<HTMLDivElement>(null);
  const keepVisible = (id: string, position: { x: number; y: number }) => {
    const flow = api.current;
    const box = surface.current?.getBoundingClientRect();
    if (!flow || !box) return position;
    const start = flow.screenToFlowPosition({ x: box.left, y: box.top });
    const end = flow.screenToFlowPosition({ x: box.right, y: box.bottom });
    const measured = sizes[id];
    return clampToVisible(
      position,
      { width: measured?.width ?? 0, height: measured?.height ?? 0 },
      { x: start.x, y: start.y, width: end.x - start.x, height: end.y - start.y },
    );
  };
  const place = (fit: () => void) => {
    const flow = api.current;
    const inGraph = (box: { left: number; top: number; right: number; bottom: number }): GraphRect => {
      const start = flow!.screenToFlowPosition({ x: box.left, y: box.top }, { snapToGrid: false });
      const end = flow!.screenToFlowPosition({ x: box.right, y: box.bottom }, { snapToGrid: false });
      return { x: start.x, y: start.y, width: end.x - start.x, height: end.y - start.y };
    };
    const cards = nodes.map((node) => ({ x: node.x, y: node.y, ...(sizes[node.id] || cardSize) }));
    const box = surface.current?.getBoundingClientRect();
    if (flow && box?.width) {
      // The page can be scrolled so that only a part of the canvas is on screen.
      const onScreen = {
        left: Math.max(box.left, 0),
        top: Math.max(box.top, 0),
        right: Math.min(box.right, window.innerWidth),
        bottom: Math.min(box.bottom, window.innerHeight),
      };
      const controls = [...surface.current!.querySelectorAll(".react-flow__minimap, .react-flow__controls")]
        .map((element) => element.getBoundingClientRect())
        .filter((control) => control.width > 0)
        .map(inGraph);
      const free = [onScreen, box]
        .filter((area) => area.right > area.left && area.bottom > area.top)
        .map((area) => freePosition(inGraph(area), cardSize, [...cards, ...controls]))
        .find(Boolean);
      if (free) return free;
    }
    // Everything in view is taken: use the row below the graph and show it.
    fit();
    return {
      x: cards.length ? Math.max(0, Math.min(...cards.map((card) => card.x))) : 80,
      y: cards.length ? Math.ceil((Math.max(...cards.map((card) => card.y + card.height)) + 20) / 20) * 20 : 80,
    };
  };
  // Fit once every card has a size. React Flow's own first fit runs as soon as
  // one card reports a size, which leaves the rest of the graph out of view.
  const [ready, setReady] = useState(false);
  const [fitRequest, setFitRequest] = useState(1);
  const fitted = useRef(0);
  const empty = nodes.length === 0;
  const measured = !empty && nodes.every((node) => sizes[node.id]);
  useEffect(() => {
    if (!ready || !measured || fitted.current === fitRequest) return;
    fitted.current = fitRequest;
    void api.current?.fitView({ padding: 0.22, maxZoom: 1 });
  }, [ready, measured, fitRequest]);
  // An empty canvas has nothing to fit. It must not keep the zoom of the graph
  // before it, or the first component would appear at that size.
  useEffect(() => {
    if (ready && empty) void api.current?.setViewport({ x: 0, y: 0, zoom: 1 });
  }, [ready, empty]);
  useImperativeHandle(
    ref,
    () => {
      const fit = () => setFitRequest((request) => request + 1);
      const show = (id: string) => {
        const node = nodes.find((item) => item.id === id);
        if (!node || !api.current) return;
        const { width, height } = sizes[id] || cardSize;
        void api.current.setCenter(node.x + width / 2, node.y + height / 2, {
          zoom: Math.max(api.current.getZoom(), 0.8),
        });
      };
      return { fit, show, place: () => place(fit) };
    },
    [nodes, sizes],
  );
  useEffect(() => {
    if (
      zoom !== undefined &&
      api.current &&
      Math.abs(api.current.getZoom() - zoom) > 0.001
    )
      void api.current.zoomTo(zoom);
  }, [zoom]);
  return (
    <div
      ref={surface}
      className="flow-surface"
      role="region"
      aria-label={label}
      onDragOver={(event) => {
        if (editable) {
          event.preventDefault();
          event.dataTransfer.dropEffect = "copy";
        }
      }}
      onDrop={(event) => {
        event.preventDefault();
        const kind = event.dataTransfer.getData("application/kionga-component");
        if (editable && kind && api.current)
          onAdd?.(
            kind,
            api.current.screenToFlowPosition({
              x: event.clientX,
              y: event.clientY,
            }),
          );
      }}
    >
      <ReactFlow<FlowNode>
        colorMode="light"
        nodes={flowNodes}
        edges={flowEdges}
        nodeTypes={nodeTypes}
        nodesDraggable={editable}
        nodesConnectable={editable}
        elementsSelectable
        deleteKeyCode={null}
        minZoom={0.2}
        maxZoom={2}
        snapToGrid={snap}
        snapGrid={[20, 20]}
        nodeExtent={[
          [0, 0],
          [20000, 20000],
        ]}
        translateExtent={[
          [-400, -400],
          [20400, 20400],
        ]}
        onInit={(instance) => {
          api.current = instance;
          setReady(true);
        }}
        onMoveEnd={(_, viewport) => onZoom?.(viewport.zoom)}
        onNodeClick={(event, node) =>
          onSelect?.(
            event.shiftKey || event.metaKey || event.ctrlKey
              ? [...new Set([...nodes.filter((n) => n.selected).map((n) => n.id), node.id])]
              : [node.id],
          )
        }
        onPaneClick={() => {
          onSelect?.([]);
          onSelectEdges?.([]);
        }}
        onEdgesChange={(changes) => {
          const selection = changes.filter((change) => change.type === "select");
          if (!selection.length) return;
          const next = new Set(edges.filter((edge) => edge.selected).map((edge) => edge.id));
          for (const change of selection)
            change.selected ? next.add(change.id) : next.delete(change.id);
          onSelectEdges?.([...next]);
        }}
        onNodeContextMenu={(event, node) => {
          event.preventDefault();
          onContext?.(event, node.id);
        }}
        onNodeDragStart={() => onDragStart?.()}
        onNodesChange={(changes) => {
          const measuredSizes = changes.flatMap((change) =>
            change.type === "dimensions" && change.dimensions
              ? [[change.id, change.dimensions] as const]
              : [],
          );
          if (measuredSizes.length)
            setSizes((known) => ({
              ...known,
              ...Object.fromEntries(measuredSizes),
            }));
          const positions = Object.fromEntries(
            changes.flatMap((change) =>
              change.type === "position" && change.position
                ? [[change.id, keepVisible(change.id, change.position)]]
                : [],
            ),
          );
          if (Object.keys(positions).length) onPositions?.(positions);
          const selection = changes.filter(
            (change) => change.type === "select",
          );
          if (selection.length) {
            const next = new Set(
              nodes.filter((n) => n.selected).map((n) => n.id),
            );
            for (const change of selection)
              if (change.type === "select")
                change.selected ? next.add(change.id) : next.delete(change.id);
            onSelect?.([...next]);
          }
        }}
        onConnect={(edge) =>
          onConnect?.(edge.source, edge.target, edge.sourceHandle || "out")
        }
        isValidConnection={(edge) =>
          canConnect?.(edge.source, edge.target, edge.sourceHandle || "out") ??
          true
        }
        panOnDrag
        selectionOnDrag={false}
        // The wheel scrolls the page or dialog, which is often longer than the
        // window. Pinching, or Ctrl with the wheel, still zooms.
        preventScrolling={false}
      >
        <Background
          variant={BackgroundVariant.Dots}
          gap={20}
          size={1.2}
          color="var(--color-rule-2)"
        />
        <Controls showInteractive={false} />
        <MiniMap
          style={minimapSize}
          pannable
          nodeColor="var(--color-accent-wash)"
          nodeStrokeColor="var(--color-accent-deep)"
          maskColor="var(--color-overlay)"
        />
      </ReactFlow>
      {children}
    </div>
  );
});
