"use client";

/**
 * What each agent page runs, in the order a new builder should consider them.
 * Reusable agents come first: they need no container, graph or extra service.
 */
export const AGENT_PAGES = [
  {
    view: "agent-definitions",
    label: "Reusable agents",
    use: "A saved role with instructions, limits and only the tools you grant. Write a goal, save, then ask a test question. Nothing to build or deploy. Answers need an agent runner and a model.",
  },
  {
    view: "agent-teams",
    label: "Agent teams",
    use: "Reusable agents working on one task. Use a team when the work needs tools, a workspace or several steps.",
  },
  {
    view: "rags",
    label: "RAGs",
    use: "Answers from your own documents. A reusable agent can search one if you grant it.",
  },
  {
    view: "agent-designer",
    label: "Agent designer",
    use: "An agent drawn as a graph of steps. Use it when you need to control the order and the branches. You can test it in the console. Deploying it needs Kubernetes.",
  },
  {
    view: "langflow",
    label: "Langflow",
    use: "A separate visual flow editor with its own workspace. Use it if you already build flows in Langflow.",
  },
  {
    view: "agents",
    label: "Container agents",
    use: "Your own agent code, already built as a container image. A deployment uses CPU and memory while it runs.",
  },
] as const;

const START = "agent-definitions";

export function AgentGuide({
  view,
  allowed,
  onNavigate,
}: {
  view: string;
  /** Decides which pages this account can open. The guide never widens it. */
  allowed: (view: string) => boolean;
  onNavigate: (view: string) => void;
}) {
  const current = AGENT_PAGES.find((page) => page.view === view);
  if (!current) return null;
  const pages = AGENT_PAGES.filter((page) => allowed(page.view));
  return (
    <details className="panel access-guide agent-guide">
      <summary>
        {view === START || !allowed(START)
          ? "Which agent page should I use?"
          : "New to agents? Start with Reusable agents"}
      </summary>
      <dl className="stack">
        {pages.map((page) => (
          <div key={page.view}>
            <dt>
              {page.view === view ? (
                <strong>{page.label} (this page)</strong>
              ) : (
                <button type="button" className="text-button" onClick={() => onNavigate(page.view)}>
                  {page.label}
                </button>
              )}
              {page.view === START && <span> Start here</span>}
            </dt>
            <dd>{page.use}</dd>
          </div>
        ))}
      </dl>
    </details>
  );
}
