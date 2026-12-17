"use client";
import { useState } from "react";
import { Select } from "@/components/ui/Select";
import { Speak } from "@/features/persona/Persona";
import { PROFILES } from "@/features/persona/profiles";

// Keep the graph portable. A preset is an ordinary paragraph in the model's
// system instructions. Only a complete, unedited final paragraph can be swapped.
export function ModelPersonality({ system, limit, onApply }: {
  system: string;
  limit: number;
  onApply: (value: string) => void;
}) {
  const applied = PROFILES.find(({ style }) => system === style || system.endsWith("\n\n" + style));
  const [choice, setChoice] = useState("");
  const preview = PROFILES.find(({ name }) => name === choice) || applied || PROFILES[0];
  const existing = system.includes(preview.style);
  const prefix = applied
    ? system.slice(0, -applied.style.length)
    : system ? system + "\n\n" : "";
  const next = prefix + preview.style;
  const tooLong = Array.from(next).length > limit;
  return (
    <fieldset className="field">
      <legend>Personality</legend>
      <Select aria-label="Personality" value={preview.name} onChange={event => setChoice(event.target.value)}>
        {PROFILES.map(profile => (
          <option key={profile.name} value={profile.name}>{profile.name} · {profile.role}</option>
        ))}
      </Select>
      <q>{preview.sample}</q>
      <Speak text={preview.sample} avatar={preview.avatar} voice={preview.voice} label="Preview voice" />
      <small>{preview.style}</small>
      {existing ? (
        <small role="status">This style is in your system instructions. Edit it below to make it your own.</small>
      ) : (
        <>
          <button type="button" disabled={tooLong} onClick={() => onApply(next)}>
            {applied ? "Replace style" : "Add style"}
          </button>
          <small role="status">
            {tooLong
              ? `Shorten the instructions to fit the ${limit.toLocaleString("en")}-character limit with this style.`
              : applied
                ? `Replace only the ${applied.name} paragraph in your system instructions.`
                : "Add this paragraph to your system instructions, then edit it below."}
          </small>
        </>
      )}
    </fieldset>
  );
}
