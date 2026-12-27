"use client";
import { useState } from "react";
import { shortRevision } from "@/lib/labels";
import { Icon } from "./Icon";

/** A version. A long commit is cut to its first 12 characters, and its button copies
 * all of it. The whole value is also the button's name and its tooltip. */
export function Revision({ value }: { value: unknown }) {
  const full = String(value ?? "—"),
    short = shortRevision(full);
  // The answer names the value it is about, because a table can reuse this place.
  const [answer, setAnswer] = useState({ about: "", text: "" });
  if (short === full) return <>{full}</>;
  const said = answer.about === full ? answer.text : "";
  return (
    <span className="revision">
      <button
        type="button"
        className="text-button"
        title={full}
        aria-label={`Copy revision ${full}`}
        onClick={async () => {
          try {
            await navigator.clipboard.writeText(full);
            setAnswer({ about: full, text: "Copied" });
          } catch {
            // Without the clipboard the whole value is shown, to select it by hand.
            setAnswer({ about: full, text: full });
          }
        }}
      >
        {short}
        <Icon name="copy" />
      </button>
      <small role="status">{said}</small>
    </span>
  );
}
