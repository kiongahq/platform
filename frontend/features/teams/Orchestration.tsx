import { Portrait } from "../persona/Persona";
import type { AgentDefinition, Team, TeamRun, TeamWorker } from "./types";

export function Orchestration({ team, members, disabled, change }: {
  team: Team; members: AgentDefinition[]; disabled: boolean; change: (value: Team["orchestration"]) => void;
}) {
  const swarm = team.orchestration === "swarm";
  const size = team.members.length;
  const parallel = Math.min(size, team.limits.max_concurrent_workers);
  return (
    <fieldset className="field-wide team-strategy" disabled={disabled}>
      <legend>How the team works</legend>
      <div className="strategy-options">
        <button type="button" aria-pressed={!swarm} onClick={() => change("adaptive")}>
          Adaptive
          <small>The coordinator chooses who to start and assigns tasks as the run unfolds.</small>
        </button>
        <button type="button" aria-pressed={swarm} onClick={() => change("swarm")}>
          Parallel swarm
          <small>Every member tackles the same task independently. The coordinator combines their reports.</small>
        </button>
      </div>
      {swarm && (size ? <>
        <div className="strategy-map">
          {team.members.map(id => {
            const member = members.find(item => item.id === id);
            return <div key={id}><Portrait shape={member?.persona?.avatar} />{member?.name || id}</div>;
          })}
          <strong><Portrait shape={team.coordinator.persona?.avatar} />{team.coordinator.persona?.display_name || "Coordinator"} · synthesis</strong>
        </div>
        {parallel > 0 && <small>{size} selected · Up to {parallel} at once. Each member receives the entire task. More members can use more tokens.</small>}
      </> : <small>Select members below to build your swarm.</small>)}
    </fieldset>
  );
}

export function workerPersona(run: TeamRun, worker: TeamWorker) {
  return worker.role === "coordinator" || worker.id === run.coordinator_id
    ? run.snapshot?.team?.coordinator?.persona
    : run.snapshot?.members?.find(item => item.name === worker.agent)?.persona;
}

export function SwarmProgress({ run, workers, onSelect, selected }: {
  run: TeamRun; workers: TeamWorker[]; onSelect: (id: string) => void; selected?: string;
}) {
  if (run.snapshot?.team?.orchestration !== "swarm") return null;
  const members = run.snapshot.members ?? [];
  const byName = new Map(workers.filter(w => w.role !== "coordinator").map(w => [w.agent, w]));
  return (
    <section aria-label="Swarm progress" className="swarm-progress">
      <h2>Parallel swarm</h2>
      <div className="swarm-workers">
        {members.map(member => {
          const worker = member.name && byName.get(member.name);
          return <button key={member.id || member.name} type="button" disabled={!worker}
            aria-pressed={!!worker && selected === worker.id} onClick={() => worker && onSelect(worker.id)}>
            <Portrait shape={member.persona?.avatar} active={!!worker && worker.status === "running"} />
            <span>{member.persona?.display_name || member.name}
              <small>{member.persona?.display_name && member.name + " · "}{worker ? worker.status.replaceAll("_", " ") : "Not started"}</small>
            </span>
          </button>;
        })}
      </div>
    </section>
  );
}
