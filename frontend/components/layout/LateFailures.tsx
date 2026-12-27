"use client";
import { useSyncExternalStore } from "react";
import { lateFailures } from "@/lib/lateFailure";
const NONE: ReturnType<typeof lateFailures.current> = [];
/** Failures that had no place on the page when they arrived. */
export function LateFailures() {
  const failures = useSyncExternalStore(lateFailures.subscribe, lateFailures.current, () => NONE);
  if (!failures.length) return null;
  return (
    <aside className="feedback error" role="alert" aria-label="Earlier actions">
      {[...new Set(failures.map(({ text }) => text))].map((text) => (
        <p key={text}>An action you started earlier did not succeed: {text}</p>
      ))}
      <button type="button" onClick={lateFailures.dismiss}>Dismiss</button>
    </aside>
  );
}
