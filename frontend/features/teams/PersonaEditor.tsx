"use client";
import { Preview } from "../persona/Preview";
import { Portrait } from "../persona/Persona";
import { PROFILES, type Persona } from "../persona/profiles";
import { SelectField, TextField } from "./shared";
import type { FieldErrors } from "./validation";

export function PersonaEditor({ value, onChange, disabled, errors, coordinator = false }: {
  value?: Persona;
  onChange: (next?: Persona) => void;
  disabled: boolean;
  errors: FieldErrors;
  coordinator?: boolean;
}) {
  const id = coordinator ? "team-coordinator-persona" : "definition-persona";
  const key = coordinator ? "coordinator.persona" : "persona";
  const profile = PROFILES.find(item => item.style === value?.style);
  const sample = profile?.sample ?? "Let’s look at the evidence and decide what to do next.";
  return (
    <fieldset className="field-wide persona-editor" disabled={disabled}>
      <legend>{coordinator ? "Coordinator personality" : "Personality"}</legend>
      <p className="team-muted">{disabled ? "Saved personality settings" : "Presets replace the personality fields. You can edit every detail."}</p>
      <div className="persona-presets">
        {PROFILES.map(item => (
          <button type="button" key={item.name} aria-pressed={profile === item}
            onClick={() => onChange({ display_name: item.name, style: item.style, voice: item.voice, avatar: item.avatar })}>
            <Portrait shape={item.avatar} />
            <span>{item.name}<small>{item.role}</small></span>
          </button>
        ))}
        <button type="button" aria-pressed={!!value && !profile}
          onClick={() => onChange({ voice: "off", avatar: "none" })}>
          <svg width="40" height="40" viewBox="0 0 40 40" fill="none" stroke="currentColor" aria-hidden="true">
            <circle cx="20" cy="20" r="18" strokeDasharray="2 3" />
            <path d="M13 20h14M20 13v14" strokeWidth="2" strokeLinecap="round" />
          </svg>
          <span>Custom<small>Start blank</small></span>
        </button>
      </div>
      {value && <>
        <div className="persona-fields">
          <Preview persona={value} disabled={disabled} sample={sample}
            name={value.display_name?.trim() || (coordinator ? "Coordinator" : "Agent")} />
          <div className="persona-controls">
            <TextField id={id + "-display_name"} label="Display name" disabled={disabled}
              value={value.display_name ?? ""} error={errors[key + ".display_name"]}
              onChange={display_name => onChange({ ...value, display_name })} />
            <TextField id={id + "-style"} label="Communication style" disabled={disabled}
              multiline rows={4} value={value.style ?? ""} error={errors[key + ".style"]}
              help="Describe tone, habits and how to explain decisions. Up to 1,200 characters."
              onChange={style => onChange({ ...value, style })} />
            <div className="form-grid">
              <SelectField id={id + "-avatar"} label="Avatar" disabled={disabled} value={value.avatar || "none"}
                options={[{value:"none",label:"None"}, {value:"orbit",label:"Orbit"}, {value:"spark",label:"Spark"}, {value:"wave",label:"Wave"}]}
                onChange={avatar => onChange({ ...value, avatar: avatar as Persona["avatar"] })} />
              <SelectField id={id + "-voice"} label="Voice" disabled={disabled} value={value.voice || "off"}
                options={[{value:"off",label:"Off"}, {value:"calm",label:"Calm"}, {value:"bright",label:"Bright"}, {value:"steady",label:"Steady"}]}
                onChange={voice => onChange({ ...value, voice: voice as Persona["voice"] })} />
            </div>
          </div>
        </div>
        <div className="persona-note">
          <small>Playback starts on request using an on-device voice. The sound depends on your device.</small>
          {!disabled && <button type="button" onClick={() => onChange(undefined)}>Remove personality</button>}
        </div>
      </>}
    </fieldset>
  );
}
