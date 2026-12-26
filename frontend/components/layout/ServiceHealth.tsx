"use client";

import { useEffect } from "react";
import { useQuery } from "@/hooks/useQuery";

type Service = {name: string; type: string; status: string; checked_at?: string};

export function useServiceHealth(enabled: boolean) {
  const {data, error, reload, loading} = useQuery<Service[]>(enabled ? "/api/v1/components/health" : null);
  useEffect(() => {
    if (!enabled) return;
    const refresh = () => { if (!document.hidden) reload(); };
    const timer = window.setInterval(refresh, 60000);
    document.addEventListener("visibilitychange", refresh);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", refresh);
    };
  }, [enabled, reload]);

  const services = !error && Array.isArray(data) ? data : [];
  const healthy = services.filter(item => item.status === "healthy").length;
  const problem = services.some(item => ["unhealthy", "unavailable", "degraded"].includes(item.status));
  const state = error || !services.length ? "unknown" : problem ? "problem" :
    healthy === services.length ? "healthy" : "pending";
  const label = services.length ? `${healthy}/${services.length} healthy` :
    loading ? "Checking…" : "Unavailable";

  return {label, state, services, error, reload, loading};
}

export function ServiceHealth({inactive, health}: {inactive: boolean; health: ReturnType<typeof useServiceHealth>}) {
  const {label, state, services, error, reload, loading} = health;
  return (
    <div id="live-indicator" inert={inactive}>
      <button type="button" className="health-trigger" aria-label={`System health, ${label}`} popoverTarget="service-health">
        <span className="health-dot" data-health={state} aria-hidden="true" />
        <span className="health-heading">System health</span>
        <span role="status">{label}</span>
      </button>
      <section popover="auto" id="service-health" aria-label="System health">
        <div className="toolbar">
          <strong>System health</strong>
          <button type="button" disabled={loading} onClick={reload}>Refresh status</button>
        </div>
        {services.length ? <>
          <p>Refresh checks the gateway and configured agent runner. Other services show saved checks. A responding runner may still lack a usable model.</p>
          <ul>
            {services.map(({name, type, status, checked_at}, index) => (
              <li key={index}>
                <div><strong>{name}</strong><small>{type}</small></div>
                <div>{["pending", "configured"].includes(status) ? "Not checked" : status}
                  {checked_at && <small><time dateTime={checked_at}>{new Date(checked_at).toLocaleString()}</time></small>}
                </div>
              </li>
            ))}
          </ul>
        </> : <p>{loading ? "Checking service health…" : "Service health is unavailable. Try refreshing."}</p>}
      </section>
    </div>
  );
}
