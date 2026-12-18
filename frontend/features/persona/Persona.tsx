"use client";
import { useEffect, useRef, useState } from "react";
import type { Avatar, Voice } from "./profiles";

export function Portrait({ shape, active = false }: { shape?: Avatar; active?: boolean }) {
  if (!shape || shape === "none") return null;
  return (
    <svg className="persona-portrait" data-shape={shape} data-active={active} viewBox="0 0 64 64" aria-hidden="true" fill="none" stroke="currentColor">
      <circle cx="32" cy="32" r="31" fill="#0a1629" strokeOpacity=".45" />
      <circle cx="32" cy="32" r="27" strokeDasharray="1 4.3" opacity=".56" />
      <g className="portrait-form" strokeLinejoin="round">
        {shape === "orbit" && <>
          {Array.from({length: 10}, (_, i) =>
            <ellipse key={i} cx="32" cy="32" rx="22" ry="11" strokeWidth={i%2 ? "1.8" : "1.1"}
              opacity={i%2 ? ".89" : ".43"} transform={`rotate(${i*18} 32 32)`} />)}
          <circle cx="32" cy="32" r="5" fill="currentColor"/>
          <circle cx="32" cy="32" r="2" fill="white"/>
        </>}
        {shape === "spark" && <>
          {[0,22.5,45,67.5].map((a,i) =>
            <path key={a} transform={`rotate(${a} 32 32)`} opacity={i%2 ? ".46" : "1"}
              d="M32 6 38 26 58 32 38 38 32 58 26 38 6 32 26 26Z" fill="currentColor" fillOpacity=".12" strokeWidth="1.7" />)}
          <path d="M32 26 38 32 32 38 26 32Z" fill="white" />
        </>}
        {shape === "wave" && Array.from({length: 8}, (_,i) => (
          <path key={i} strokeWidth="1.8" opacity={1-i*.065}
            d={`M6 32 Q17 ${28-i*3} 24 ${38-i*3} T40 ${30+i*2} Q48 ${20+i*4} 58 32`}
            transform="rotate(-22 32 32)" />
        ))}
      </g>
    </svg>
  );
}

const tuning = {
  calm: { rate: 0.9, pitch: 0.92 },
  bright: { rate: 1.06, pitch: 1.15 },
  steady: { rate: 1, pitch: 1 },
};

// Speech synthesis has one queue per window. Only stop playback we started.
// Split long reports at word boundaries for engines with utterance length limits.
let stopCurrent: (() => void) | undefined;
export function Speak({ text, voice, avatar, onSpeaking, label = "Listen" }: {
  text: string; voice?: Voice; avatar?: Avatar; label?: string; onSpeaking?: (active: boolean) => void;
}) {
  const [playing, setPlaying] = useState(false);
  const [error, setError] = useState("");
  const stop = useRef<(() => void) | undefined>(undefined);
  useEffect(() => {
    if (voice && voice !== "off") window.speechSynthesis?.getVoices();
  }, [voice]);
  useEffect(() => {
    setError("");
    return () => stop.current?.();
  }, [text, voice]);
  if (!voice || voice === "off" || !text.trim()) return null;

  function play() {
    if (stop.current) return stop.current();
    const engine = window.speechSynthesis;
    const unavailable = "No on-device voice available. Enable a local system voice and try again.";
    if (!engine || !window.SpeechSynthesisUtterance) {
      setError(unavailable);
      return;
    }
    stopCurrent?.();
    setError("");
    let offset = 0;
    let timer: number | undefined;
    let local: SpeechSynthesisVoice | undefined;
    const clearWait = () => {
      if (timer === undefined) return;
      window.clearTimeout(timer);
      timer = undefined;
      engine.removeEventListener("voiceschanged", start);
    };
    const finish = (cancel = true) => {
      if (stop.current !== finish) return;
      clearWait();
      stopCurrent = stop.current = undefined;
      setPlaying(false);
      onSpeaking?.(false);
      if (cancel && local) engine.cancel();
    };
    stopCurrent = stop.current = finish;
    setPlaying(true);

    // Some browsers populate the voice list asynchronously on first use.
    function start() {
      if (stop.current !== finish || local) return;
      const available = engine.getVoices();
      if (!available.length && timer !== undefined) return;
      clearWait();
      // Do not send private reports to a hosted voice service.
      const voices = available.filter(item => item.localService);
      local = voices.find(item => item.default) ||
        voices.find(item => item.lang.split("-")[0] === navigator.language.split("-")[0]) || voices[0];
      if (!local) {
        finish(false);
        setError(unavailable);
        return;
      }
      next();
    }
    function next() {
      if (!local || stop.current !== finish) return;
      if (offset >= text.length) return finish(false);
      let end = Math.min(offset + 200, text.length);
      if (end < text.length) {
        const boundary = text.lastIndexOf(" ", end - 1);
        if (boundary > offset) end = boundary + 1;
        if (/[\uD800-\uDBFF]/.test(text[end - 1])) end--;
      }
      const part = text.slice(offset, end);
      offset = end;
      const fail = () => {
        if (stop.current !== finish) return;
        finish(false);
        setError("Could not play this voice. Check your device’s speech settings.");
      };
      try {
        const utterance = new SpeechSynthesisUtterance(part);
        Object.assign(utterance, tuning[voice as keyof typeof tuning], { voice: local, lang: local.lang });
        utterance.onstart = () => {
          if (stop.current === finish) onSpeaking?.(true);
        };
        utterance.onend = next;
        utterance.onerror = fail;
        engine.speak(utterance);
      } catch { fail(); }
    }
    if (!engine.getVoices().length && engine.addEventListener) {
      engine.addEventListener("voiceschanged", start);
      timer = window.setTimeout(() => {
        clearWait();
        start();
      }, 3000);
    } else {
      start();
    }
  }

  return (
    <span className="persona-speech">
      <button type="button" className="persona-listen" onClick={play} aria-pressed={playing}>
        {avatar && avatar !== "none" ? <Portrait shape={avatar} active={playing} /> :
          <svg aria-hidden="true" viewBox="0 0 20 20" width="16" height="16" fill="currentColor">
            <path d={playing ? "M4 4H16V16H4Z" : "M5 3L17 10 5 17Z"} />
          </svg>}
        {playing ? "Stop playback" : label}
      </button>
      {error && <small role="status">{error}</small>}
    </span>
  );
}
