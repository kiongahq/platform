"use client";
import type { ReactNode } from "react";
import { items, useResource, type OperationsProps, type RecordData } from "./shared";

const UNLIMITED = "Not limited for your role";
/** The gateway refuses the work when a limit is 0, so 0 means none and never "no limit". */
const amount = (value: unknown, unit = "") => (Number(value) > 0 ? `${value}${unit}` : "None");

/** What an administrator assigned to this account, in words. */
export function ResourceAllocation({ identity }: Pick<OperationsProps, "identity">) {
  const projects = useResource("/api/v1/project-options");
  const grant = identity.entitlements as RecordData;
  const compute: RecordData = grant.compute || {},
    storage: RecordData = grant.storage || {};
  // Only the user role is held to these counts. See the quota checks in go/internal/httpapi/access.go.
  const limited = identity.roles.includes("user");
  const counted = (value: unknown) => (limited ? amount(value) : UNLIMITED);
  const names = new Map(items(projects.data).map((project) => [project.id, project.name]));
  const buckets: string[] = storage.buckets || [],
    assigned: string[] = grant.project_ids || [];
  const facts: [string, ReactNode][] = [
    ["Storage", amount(storage.size_gb, " GB")],
    [
      "Storage buckets",
      !limited ? UNLIMITED : buckets.length ? (
        <ul className="fact-values">{buckets.map((bucket) => <li key={bucket}>{bucket}</li>)}</ul>
      ) : "None",
    ],
    ["CPU", amount(compute.vcpus, Number(compute.vcpus) === 1 ? " core" : " cores")],
    ["Memory", amount(compute.memory_gb, " GB")],
    ["GPU", Number(compute.gpus) > 0 && compute.gpu_type ? `${compute.gpus} (${compute.gpu_type})` : amount(compute.gpus)],
    ["Langflow workspaces", amount(compute.max_vms)],
    [
      // Each agent counts at the most copies it can scale to, running or not.
      "Agent copies you can reserve",
      limited && Number(compute.max_vms) > 0
        ? `${compute.max_vms}, counting each agent at its maximum copies`
        : counted(compute.max_vms),
    ],
    ["Projects you can own", counted(compute.max_projects)],
    ["Pipeline runs at the same time", counted(compute.max_concurrent_runs)],
    ["Functions", counted(compute.max_functions)],
    [
      "Assigned projects",
      assigned.length ? (
        <ul className="fact-values">
          {assigned.map((id) => (
            <li key={id}>
              {names.get(id) || (projects.loading ? "Loading name" : "Name not available")} <small>{id}</small>
            </li>
          ))}
        </ul>
      ) : limited ? "None. You can still open projects you own." : "Every project",
    ],
  ];
  return (
    <dl className="facts">
      {facts.map(([label, value]) => (
        <div key={label} className={label === "Assigned projects" ? "fact-wide" : undefined}>
          <dt>{label}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  );
}
