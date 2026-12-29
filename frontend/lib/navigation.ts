import { valueLabel } from "./labels";

/** The console menu. Any screen that names a page takes the name from here. */
export const groups = [
  {
    label: "Build",
    views: [
      ["overview", "Overview"],
      ["projects", "Projects"],
      ["pipelines", "Pipelines"],
      ["functions", "Functions"],
      ["applications", "Applications"],
      ["images", "Images"],
    ],
  },
  {
    label: "Agents",
    views: [
      ["agent-definitions", "Reusable agents"],
      ["agent-teams", "Agent teams"],
      ["team-runs", "Team runs"],
      ["rags", "RAGs"],
      ["agent-designer", "Agent designer"],
      ["langflow", "Langflow"],
      ["agents", "Container agents"],
    ],
  },
  {
    label: "Models and data",
    views: [
      ["models", "Models"],
      ["features", "Feature stores"],
      ["storage", "Storage"],
      ["realtime", "Realtime"],
      ["catalog", "Catalog"],
    ],
  },
  {
    label: "Operate",
    views: [
      ["logs", "Logs"],
      ["platform", "Platform"],
      ["access", "Access"],
      ["blogs", "Publishing"],
    ],
  },
];
// Kept below the scrolling groups, so they stay in view at every height.
export const accountViews = [
  ["profile", "My access"],
  ["settings", "Settings"],
];
export const titles: Record<string, string> = Object.fromEntries(
  [...groups.flatMap((group) => group.views), ...accountViews],
);
/** Pages that open from another page and have no place in the menu. */
const innerPages: Record<string, string> = { "pipeline-editor": "Pipeline editor" };
export const pageTitle = (view: string) => titles[view] || innerPages[view] || "Console";
/** The browser tab of a page. The root layout adds the product name. */
export const pageMetadata = (view: string) => ({ title: pageTitle(view) });
/** The service grant that opens a page. */
export const serviceOf = (view: string) =>
  ({
    "agent-designer": "agents",
    "agent-definitions": "agents",
    rags: "langflow",
    "agent-teams": "agents",
    "team-runs": "agents",
    "pipeline-editor": "pipelines",
    logs: "pipelines",
  })[view] || view;

const SERVICES: Record<string, string> = {
  agents: "Agents",
  git: "Git repositories",
  ide: "Browser IDE",
  langflow: "Langflow and RAGs",
  workbench: "JupyterLab",
};
/** A service grant by name. One grant can open several pages. */
export const serviceLabel = (service: string): string =>
  SERVICES[service] || titles[service] || valueLabel(service);
/** The menu pages that a service grant opens, in menu order. */
export const pagesOf = (service: string): string[] =>
  groups.flatMap((group) => group.views.map(([view]) => view)).filter((view) => serviceOf(view) === service);
