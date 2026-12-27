"use client";
import { useEffect, useId, useRef, useState } from "react";
import { errorMessage } from "@/lib/api";
import type { Entity } from "@/lib/types";
import { Detail, Feedback } from "@/features/shared/View";

// The runner cuts the text of an approval step, and every preview, at this many characters.
const PREVIEW_LIMIT = 2000;
const cut = (text: string) => [...text].length >= PREVIEW_LIMIT;

/** Asks a person to decide one approval step. All texts come from the run, so they are shown as text only. */
export function ApprovalRequest({
  request: approval,
  label,
  passesOn = "",
  writable,
  onDecide,
}: {
  request: Entity;
  label: string;
  /** What the step received. The run continues with this, whatever the question quotes. */
  passesOn?: string;
  writable: boolean;
  onDecide: (body: { decision: string; comment: string }) => Promise<unknown>;
}) {
  const id = useId(),
    box = useRef<HTMLElement>(null);
  const [decision, setDecision] = useState(""),
    [comment, setComment] = useState(""),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const question = String(approval.message || approval.prompt || approval.output_preview || "");
  const extra = passesOn && !question.includes(passesOn) ? passesOn : "";
  // Bring the box into view, but never move the page under someone who works elsewhere on it.
  useEffect(() => {
    const active = document.activeElement;
    if (!active || active === document.body) box.current?.scrollIntoView?.({ block: "nearest" });
  }, []);
  return (
    <section ref={box} className="feedback approval-request" aria-labelledby={`${id}-title`}>
      <h3 id={`${id}-title`}>Approval needed: {label}</h3>
      <div className="approval-text">{question || "This step sent no text to review."}</div>
      {extra && (
        <>
          <h4>Text this step passes on</h4>
          <div className="approval-text">{extra}</div>
        </>
      )}
      {(cut(question) || cut(extra)) && (
        <p role="note">
          This text reached the limit of {PREVIEW_LIMIT.toLocaleString("en")} characters and was probably
          shortened. You may not be seeing all of it.
        </p>
      )}
      {(question + extra).includes("[REDACTED") && (
        <p role="note">
          Parts that look like secrets were replaced with [REDACTED], and a long text may also have been
          shortened.
        </p>
      )}
      <form
        aria-busy={busy}
        onSubmit={async (event) => {
          event.preventDefault();
          if (!decision || busy) return;
          setBusy(true);
          setError("");
          try {
            await onDecide({ decision, comment });
          } catch (failure) {
            setError(errorMessage(failure));
          } finally {
            setBusy(false);
          }
        }}
      >
        <fieldset disabled={!writable || busy}>
          <legend>Your decision</legend>
          {[
            ["approve", "Approve"],
            ["reject", "Reject"],
          ].map(([value, text]) => (
            <label key={value}>
              <input
                type="radio"
                name={`${id}-decision`}
                value={value}
                checked={decision === value}
                onChange={() => setDecision(value)}
              />
              {text}
            </label>
          ))}
        </fieldset>
        <label className="field">
          Comment (optional)
          <input
            value={comment}
            maxLength={1000}
            disabled={!writable || busy}
            onChange={(event) => setComment(event.target.value)}
          />
        </label>
        <Feedback error={error} />
        {!writable && <p>Deciding needs write access to agents in this project.</p>}
        <button type="submit" disabled={!writable || !decision || busy}>
          Submit decision
        </button>
      </form>
      <Detail value={approval} />
    </section>
  );
}
