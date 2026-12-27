"use client";
import { useEffect, useState } from "react";
import { LATE_FAILURE } from "@/lib/lateFailure";
/** Failures that arrived after the person left the part of the page that asked. */
export function LateFailures() {
  const [failures, setFailures] = useState<string[]>([]);
  useEffect(() => {
    const add = (event: Event) => {
      const { detail } = event as CustomEvent<string>;
      setFailures((old) => (old.includes(detail) ? old : [...old, detail]));
    };
    window.addEventListener(LATE_FAILURE, add);
    return () => window.removeEventListener(LATE_FAILURE, add);
  }, []);
  if (!failures.length) return null;
  return (
    <aside className="feedback error" role="alert" aria-label="Earlier actions">
      {failures.map((failure) => (
        <p key={failure}>An action you started earlier did not succeed: {failure}</p>
      ))}
      <button type="button" onClick={() => setFailures([])}>Dismiss</button>
    </aside>
  );
}
