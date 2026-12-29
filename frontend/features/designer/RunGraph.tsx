"use client";
import { GraphCanvas } from "@/components/ui/GraphCanvas";
import {
  activeEdge,
  type GraphEdge,
  type GraphNode,
  type NodeActivity,
} from "./graph";

/** A read-only picture of the graph a playground run is using, with live node states. */
export function RunGraph({
  graph,
  activity,
}: {
  graph: { nodes: GraphNode[]; edges: GraphEdge[] };
  activity: NodeActivity;
}) {
  return (
    <div className="execution-graph">
      <GraphCanvas
        label="Graph of this run"
        nodes={graph.nodes.map((node) => {
          const status = activity[node.id]?.status;
          return {
            id: node.id,
            x: node.x,
            y: node.y,
            inputs: node.kind !== "input",
            outputs: [
              ...new Set(
                graph.edges
                  .filter((edge) => edge.from === node.id)
                  .map((edge) => edge.from_port || "out"),
              ),
            ],
            content: (
              <div
                className={`graph-node execution-node run-node${status ? ` run-${status}` : ""}`}
                data-run-node={node.id}
              >
                <span className="execution-node-status">
                  {status || node.kind}
                </span>
                <strong>{node.name}</strong>
              </div>
            ),
          };
        })}
        edges={graph.edges.map((edge, index) => ({
          id: `${edge.from}-${edge.to}-${edge.from_port || "out"}-${index}`,
          from: edge.from,
          to: edge.to,
          port: edge.from_port || "out",
          status: activeEdge(edge, activity) ? "running" : undefined,
        }))}
      />
    </div>
  );
}
