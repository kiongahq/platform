"use client";
import { useSyncExternalStore } from "react";
import { lateFailures } from "@/lib/lateFailure";
const NONE: ReturnType<typeof lateFailures.current> = [];
/** Failures that had no place on the page when they arrived. */
export function LateFailures() {
  const failures = useSyncExternalStore(lateFailures.subscribe, lateFailures.current, () => NONE);
  if (!failures.length) return null;
  // Two actions refused in the same words are two failures, so say how many.
  const times = new Map<string, number>();
  for (const { text } of failures) times.set(text, (times.get(text) || 0) + 1);
  return (
    <aside className="feedback error" role="alert" aria-label="Earlier actions">
      {[...times].map(([text, count]) => (
        <p key={text}>
          {count === 1
            ? "An action you started earlier did not succeed: "
            : `${count} actions you started earlier did not succeed: `}
          {text}
        </p>
      ))}
      <button type="button" onClick={lateFailures.dismiss}>Dismiss</button>
    </aside>
  );
}
