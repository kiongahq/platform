import { Portrait } from "../persona/Persona";
import type { Persona } from "../persona/profiles";
import type { AgentDefinition, Team, TeamRun, TeamWorker } from "./types";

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
                return { name: member?.name || id, persona: member?.persona };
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

export function SwarmProgress({
  run,
  workers,
  onSelect,
  selected,
}: {
  run: TeamRun;
  workers: TeamWorker[];
  onSelect: (id: string) => void;
  selected?: string;
}) {
  if (run.snapshot?.team?.orchestration !== "swarm") return null;
  const members = run.snapshot.members ?? [];
  const coordinator =
    workers.find((w) => w.id === run.coordinator_id) ?? workers.find((w) => w.role === "coordinator");
  const byName = new Map(workers.filter((w) => w !== coordinator).map((w) => [w.agent, w]));
  return (
    <section aria-label="Swarm progress" className="swarm-progress">
      <h2>Parallel swarm</h2>
      <SwarmMap
        roster={members.map((member) => ({
          name: member.name || member.id || "Specialist",
          persona: member.persona,
          worker: member.name ? byName.get(member.name) : undefined,
        }))}
        coordinator={run.snapshot.team?.coordinator?.persona}
        leader={coordinator}
        selected={selected}
        onSelect={onSelect}
        running={run.status === "running"}
      />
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

type Station = { name: string; persona?: Persona; worker?: TeamWorker };

function SwarmMap({
  roster,
  coordinator,
  leader,
  onSelect,
  selected,
  running,
}: {
  roster: Station[];
  coordinator?: Persona;
  leader?: TeamWorker;
  onSelect?: (id: string) => void;
  selected?: string;
  running?: boolean;
}) {
  const live = !!onSelect;
  const active = (worker?: TeamWorker) => !!running && worker?.status === "running";
  const count = roster.filter(({ worker }) => worker?.status === "completed").length;
  function station({ name, persona, worker }: Station, hub = false) {
    const title = persona?.display_name || name;
    const state = worker ? worker.status.replaceAll("_", " ") : "Not started";
    const details = live ? state : hub ? "Synthesis" : "";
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
          {details && (
            <small className="station-status" data-state={worker?.status}>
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
          <div key={member.name}>{station(member)}</div>
        ))}
      </div>
      <svg className="swarm-routes" viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
        {roster.map(({ name, worker, persona }, i) => {
          const y = ((i + 0.5) * 100) / roster.length;
          const path = `M0 ${y} C53 ${y} 47 50 100 50`;
          return (
            <g key={name} data-shape={persona?.avatar}>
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
        {station({ name: "Coordinator", persona: coordinator, worker: leader }, true)}
        {live && (
          <small>
            {count} of {roster.length} completed
          </small>
        )}
      </div>
    </div>
  );
}
