import { Portrait } from "../persona/Persona";
import type { Persona } from "../persona/profiles";
import { stepProgress } from "./CheckedSteps";
import { isTerminalRun } from "./runState";
import type { AgentDefinition, RunEvent, Team, TeamRun, TeamWorker } from "./types";

export function Orchestration({
  team,
  members,
  disabled,
  change,
}: {
  team: Team;
  members: AgentDefinition[];
  disabled: boolean;
  change: (value: Team["orchestration"]) => void;
}) {
  const swarm = team.orchestration === "swarm";
  const size = team.members.length;
  const parallel = Math.min(size, team.limits.max_concurrent_workers);
  return (
    <fieldset className="field-wide team-strategy" disabled={disabled}>
      <legend>How the team works</legend>
      <div className="strategy-options">
        <button type="button" aria-pressed={!swarm} onClick={() => change("adaptive")}>
          <StrategyIcon swarm={false} />
          <span>
            Adaptive
            <small>The coordinator chooses who to start and assigns tasks as the run unfolds.</small>
          </span>
        </button>
        <button type="button" aria-pressed={swarm} onClick={() => change("swarm")}>
          <StrategyIcon swarm />
          <span>
            Parallel swarm
            <small>
              Every member tackles the same task independently. The coordinator combines their reports.
            </small>
          </span>
        </button>
      </div>
      {swarm &&
        (size ? (
          <>
            <SwarmMap
              roster={team.members.map((id) => {
                const member = members.find((item) => item.id === id);
                return { id, name: member?.name || id, persona: member?.persona };
              })}
              coordinator={team.coordinator.persona}
            />
            {parallel > 0 && (
              <small>
                {size} selected · Up to {parallel} at once. Each member receives the entire task. More
                members can use more tokens.
              </small>
            )}
          </>
        ) : (
          <small>Select members below to build your swarm.</small>
        ))}
    </fieldset>
  );
}

export function workerPersona(run: TeamRun, worker: TeamWorker) {
  return worker.role === "coordinator" || worker.id === run.coordinator_id
    ? run.snapshot?.team?.coordinator?.persona
    : run.snapshot?.members?.find((item) => item.name === worker.agent)?.persona;
}

const NOTES = {
  swarm: "Every member works on the whole task. The coordinator combines their reports.",
  checked: "Each step has its own worker. A report reaches the coordinator after its checks pass.",
  ordinary: "The coordinator chooses which members to start. A line joins each started worker to it.",
  unknown: "A line joins each started worker to the coordinator.",
};
const TITLES = { swarm: "Parallel swarm", checked: "Checked plan", ordinary: "Adaptive team", unknown: "Team" };

/** The live graph of a run. Every station is text in a button, so it reads and works without the drawing. */
export function TeamProgress({
  run,
  workers,
  events = [],
  plan = "ordinary",
  onSelect,
  selected,
}: {
  run: TeamRun;
  workers: TeamWorker[];
  events?: RunEvent[];
  /** Comes from the event log, so it stays unknown until the log is read. */
  plan?: "unknown" | "ordinary" | "checked";
  onSelect: (id: string) => void;
  selected?: string;
}) {
  const members = run.snapshot?.members ?? [];
  const coordinator =
    workers.find((w) => w.id === run.coordinator_id) ?? workers.find((w) => w.role === "coordinator");
  const started = workers.filter((w) => w !== coordinator);
  const mode = plan !== "checked" && run.snapshot?.team?.orchestration === "swarm" ? "swarm" : plan;
  let roster: Station[];
  if (mode === "checked") {
    roster = started.map((worker, index) => {
      // The gateway lists workers in plan order, after the coordinator.
      const order = run.worker_ids?.indexOf(worker.id) ?? -1;
      const number = `Step ${order > 0 ? order : index + 1}`;
      const { step, label, state } = stepProgress(run, events, worker);
      const named = step && step !== number.toLowerCase().replace(" ", "-") ? `${number} · ${step}` : number;
      return { id: worker.id, name: worker.agent, persona: workerPersona(run, worker), worker, note: named, label, state };
    });
  } else if (mode === "swarm") {
    const byName = new Map(started.map((w) => [w.agent, w]));
    roster = members.map((member, index) => ({
      id: member.id || member.name || String(index),
      name: member.name || member.id || "Specialist",
      persona: member.persona,
      worker: member.name ? byName.get(member.name) : undefined,
    }));
  } else {
    // An adaptive coordinator can start the same member more than once.
    const turn = new Map<string, number>();
    const idle = members.filter((member) => !started.some((w) => w.agent === member.name));
    roster = [
      ...started.map((worker) => {
        const nth = (turn.get(worker.agent) ?? 0) + 1;
        turn.set(worker.agent, nth);
        const note = nth > 1 ? `Worker ${nth}` : undefined;
        return { id: worker.id, name: worker.agent, persona: workerPersona(run, worker), worker, note };
      }),
      ...idle.map((member, index) => ({
        id: member.id || member.name || String(index),
        name: member.name || member.id || "Specialist",
        persona: member.persona,
        label: isTerminalRun(run) ? "Not used" : undefined,
        unlinked: true,
      })),
    ];
  }
  if (!roster.length) return null;
  const totals = new Map<string, number>();
  for (const item of roster) {
    const text = stationLabel(item).toLowerCase();
    totals.set(text, (totals.get(text) ?? 0) + 1);
  }
  const shown = visibleStations(roster);
  return (
    <section aria-label={mode === "swarm" ? "Swarm progress" : "Team progress"} className="swarm-progress">
      <h2>{TITLES[mode]}</h2>
      <p className="team-muted">{NOTES[mode]} Choose a worker to open its transcript.</p>
      {/* Report checks already announces each step of a checked plan. */}
      <p role={mode === "checked" ? undefined : "status"} className="swarm-totals">
        {Array.from(totals, ([text, count]) => `${count} ${text}`).join(" · ")}
      </p>
      <SwarmMap
        roster={shown}
        done={roster.filter((item) => stationState(item) === "completed").length}
        total={roster.filter((item) => !item.unlinked).length}
        coordinator={run.snapshot?.team?.coordinator?.persona}
        doneText={mode === "checked" ? "passed their checks" : undefined}
        leader={coordinator}
        selected={selected}
        onSelect={onSelect}
        running={run.status === "running"}
      />
      {shown.length < roster.length && (
        <small>Showing {shown.length} of {roster.length}, current work first. The table below lists every worker.</small>
      )}
    </section>
  );
}

function StrategyIcon({ swarm }: { swarm: boolean }) {
  return (
    <svg width="46" height="42" viewBox="0 0 46 42" stroke="currentColor" fill="none" aria-hidden="true">
      <path
        d={swarm ? "M7 7C26 7 18 21 39 21M7 35C26 35 18 21 39 21M7 21H39" : "M7 21H22V7H39M22 21V35H39"}
        strokeWidth="1.6"
        strokeLinecap="round"
      />
      {(swarm
        ? [
            [6, 7],
            [6, 21],
            [6, 35],
          ]
        : [
            [39, 7],
            [39, 35],
          ]
      ).map(([x, y]) => (
        <circle key={y} cx={x} cy={y} r="3.5" fill="var(--color-paper)" strokeWidth="2" />
      ))}
      <circle cx={swarm ? 39 : 7} cy="21" r="6" strokeWidth="1.5" />
      <circle cx={swarm ? 39 : 7} cy="21" r="2.5" fill="currentColor" />
    </svg>
  );
}

type Station = {
  id: string;
  name: string;
  persona?: Persona;
  worker?: TeamWorker;
  /** A second line that tells stations with the same name apart. */
  note?: string;
  /** Replace the worker's status when a checked step knows more. */
  label?: string;
  state?: string;
  /** Not part of the run yet, so no line is drawn. */
  unlinked?: boolean;
};
const stationState = ({ state, worker }: Station) => state ?? worker?.status;
const stationLabel = ({ label, worker }: Station) =>
  label ?? (worker ? worker.status.replaceAll("_", " ") : "Not started");

const MAX_STATIONS = 16;
/** Keeps a long run readable. Finished workers and members with no work leave the drawing first. */
function visibleStations(roster: Station[]) {
  if (roster.length <= MAX_STATIONS) return roster;
  const rank = (item: Station) => {
    const state = stationState(item);
    return !state ? 4 : state === "completed" || state === "cancelled" ? 3 : state === "queued" ? 2 : state === "failed" ? 1 : 0;
  };
  const keep = new Set([...roster].sort((a, b) => rank(a) - rank(b)).slice(0, MAX_STATIONS));
  return roster.filter((item) => keep.has(item));
}

function SwarmMap({
  roster,
  coordinator,
  leader,
  onSelect,
  selected,
  running,
  done = 0,
  doneText = "completed",
  total = roster.length,
}: {
  done?: number;
  doneText?: string;
  total?: number;
  roster: Station[];
  coordinator?: Persona;
  leader?: TeamWorker;
  onSelect?: (id: string) => void;
  selected?: string;
  running?: boolean;
}) {
  const live = !!onSelect;
  const active = (worker?: TeamWorker) => !!running && worker?.status === "running";
  function station(item: Station, hub = false) {
    const { name, persona, worker, note } = item;
    const title = persona?.display_name || name;
    const details = live ? stationLabel(item) : hub ? "Synthesis" : "";
    const content = (
      <>
        {persona?.avatar && persona.avatar !== "none" ? (
          <Portrait shape={persona.avatar} active={active(worker)} />
        ) : (
          <svg
            className="station-mark"
            data-active={active(worker)}
            viewBox="0 0 48 48"
            stroke="currentColor"
            fill="none"
            aria-hidden="true"
          >
            <path d="M24 3 42 13V35L24 45 6 35V13Z" strokeWidth="1.6" />
            {hub && <path d="M24 10 36 17V31L24 38 12 31V17Z" strokeWidth="2" />}
            <circle cx="24" cy="24" r="6" fill="currentColor" />
          </svg>
        )}
        <span>
          {title}
          {title !== name && <small>{name}</small>}
          {note && <small>{note}</small>}
          {details && (
            <small className="station-status" data-state={stationState(item)}>
              {details}
            </small>
          )}
        </span>
      </>
    );
    if (!onSelect) return <div className="swarm-station">{content}</div>;
    return (
      <button
        type="button"
        className="swarm-station"
        disabled={!worker}
        aria-pressed={!!worker && worker.id === selected}
        onClick={() => worker && onSelect(worker.id)}
      >
        {content}
      </button>
    );
  }
  return (
    <div className="strategy-map">
      <div className="swarm-workers">
        {roster.map((member) => (
          <div key={member.id}>{station(member)}</div>
        ))}
      </div>
      <svg className="swarm-routes" viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
        {roster.map(({ id, worker, persona, unlinked }, i) => {
          if (unlinked) return null;
          const y = ((i + 0.5) * 100) / roster.length;
          const path = `M0 ${y} C53 ${y} 47 50 100 50`;
          return (
            <g key={id} data-shape={persona?.avatar}>
              <path
                d={path}
                vectorEffect="non-scaling-stroke"
                fill="none"
                stroke="currentColor"
                opacity=".55"
              />
              {(!live || active(worker)) && (
                <path
                  className="route-pulse"
                  vectorEffect="non-scaling-stroke"
                  d={path}
                  fill="none"
                  stroke="currentColor"
                  pathLength="100"
                  strokeDasharray="8 92"
                  style={{ animationDelay: i * 0.12 + "s" }}
                />
              )}
            </g>
          );
        })}
      </svg>
      <div className="swarm-hub">
        {station({ id: "coordinator", name: "Coordinator", persona: coordinator, worker: leader }, true)}
        {live && (
          <small>
            {total ? `${done} of ${total} ${doneText}` : "No workers started yet"}
          </small>
        )}
      </div>
    </div>
  );
}
