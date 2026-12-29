/** Measured values as people read them, with the unit beside the number. */

/** A duration: "4.5 ms", "640 ms", "1.2 s", "26 s", "2 min 5 s", "1 h 5 min". */
export function duration(milliseconds: unknown): string {
  if (typeof milliseconds !== "number" || !Number.isFinite(milliseconds) || milliseconds < 0) return "Not measured";
  if (milliseconds < 9.95) return `${Math.round(milliseconds * 10) / 10} ms`;
  if (milliseconds < 999.5) return `${Math.round(milliseconds)} ms`;
  const tenths = Math.round(milliseconds / 100) / 10;
  if (tenths < 60) return `${tenths} s`;
  const seconds = Math.round(milliseconds / 1000),
    minutes = Math.floor(seconds / 60);
  const parts = minutes < 60 ? [minutes, "min", seconds % 60, "s"] : [Math.floor(minutes / 60), "h", minutes % 60, "min"];
  return (parts[2] ? parts : parts.slice(0, 2)).join(" ");
}

/**
 * A cost. The gateway adds up `cost_usd`, which the agent runner works out from the
 * prices per token it was given. Without prices it reports 0, so 0 means that nothing
 * was priced, not that the runs were free.
 */
export function cost(usd: unknown): string {
  if (typeof usd !== "number" || !Number.isFinite(usd) || usd <= 0) return "Not measured";
  if (usd < 0.0001) return "Under $0.0001";
  return `$${usd.toFixed(usd < 1 ? 4 : 2)}`;
}
