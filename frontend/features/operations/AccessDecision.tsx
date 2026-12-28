import { Status, type RecordData } from "./shared";

const OUTCOMES: Record<string, string> = {
  allowed: "Allowed",
  denied: "Denied",
  limited: "Refused by a limit",
  partly: "Depends on where",
  not_enforced: "Not decided by policies",
};

// The answer of the access simulator: the policies and the limits outside
// them. A gateway that reports no limits only answers for the policies.
export function AccessDecision({ value }: { value: RecordData }) {
  const access: RecordData | undefined = value.access;
  if (!access)
    return (
      <>
        <Status value={value.decision?.allowed ? "Allowed by policies" : "Denied"} />
        {value.decision?.allowed && (
          <p>This gateway does not report limits outside the policies.</p>
        )}
      </>
    );
  const routes: RecordData[] = access.routes || [];
  return (
    <>
      <Status value={OUTCOMES[access.outcome] || access.outcome} />
      <p>{access.summary}</p>
      {access.note && <p>{access.note}</p>}
      {routes.length > 0 && (
        <>
          <h3>Limits outside the policies</h3>
          <ul aria-label="Limits outside the policies">
            {routes.map((route) => (
              <li key={`${route.name} ${route.route}`}>
                <strong>{route.name}</strong>: {route.allowed ? "allowed" : "refused"}{" "}
                <code>{route.route}</code>
                {route.ignores_policies && " (does not ask the policies)"}
                <ul>
                  {(route.limits || []).map((limit: RecordData) => (
                    <li key={limit.name}>
                      {limit.passed ? "Passes" : "Refuses"}: {limit.name}. {limit.reason}
                    </li>
                  ))}
                  {route.on_request && <li>Checked on the request: {route.on_request}</li>}
                </ul>
              </li>
            ))}
          </ul>
        </>
      )}
    </>
  );
}
