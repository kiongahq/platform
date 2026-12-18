"use client";
import { useEffect, useRef, useState } from "react";
import { Portrait, Speak } from "./Persona";
import { renderForm, type Form } from "./art";
import type { Persona } from "./profiles";

function Illustration({
  shape,
  speaking,
  disabled,
}: {
  shape: Form;
  speaking: boolean;
  disabled?: boolean;
}) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const [paused, setPaused] = useState(false);
  const [ready, setReady] = useState(false);
  const time = useRef(0);
  const voice = useRef(false);
  useEffect(() => {
    voice.current = speaking;
  }, [speaking]);

  useEffect(() => {
    const el = canvas.current;
    if (!el || !window.CanvasRenderingContext2D || !window.matchMedia) return;
    const ctx = el.getContext("2d");
    if (!ctx) return;
    setReady(true);
    const motion = window.matchMedia("(prefers-reduced-motion: reduce)");
    let visible = !window.IntersectionObserver;
    let disposed = false;
    let frame = 0,
      previous = 0;
    const tick = (now: number) => {
      if (now - previous >= 1000 / 30) {
        time.current += Math.min(60, now - previous) / 1000;
        previous = now;
        renderForm(ctx, shape, time.current, voice.current);
      }
      frame = window.requestAnimationFrame(tick);
    };
    function sync() {
      window.cancelAnimationFrame(frame);
      if (!disposed && visible && !document.hidden && !motion.matches && !paused && !disabled) {
        previous = performance.now();
        frame = window.requestAnimationFrame(tick);
      }
    }
    renderForm(ctx, shape, time.current, false);
    const observer =
      window.IntersectionObserver &&
      new IntersectionObserver((entries) => {
        visible = entries[entries.length - 1].isIntersecting;
        sync();
      });
    observer?.observe(el);
    document.addEventListener("visibilitychange", sync);
    motion.addEventListener("change", sync);
    sync();
    return () => {
      disposed = true;
      observer?.disconnect();
      motion.removeEventListener("change", sync);
      document.removeEventListener("visibilitychange", sync);
      window.cancelAnimationFrame(frame);
    };
  }, [shape, paused, disabled]);

  return (
    <>
      <canvas ref={canvas} width={640} height={440} aria-hidden="true" hidden={!ready} />
      {!ready && <Portrait shape={shape} />}
      {ready && !disabled && (
        <button
          type="button"
          className="persona-motion"
          onClick={() => setPaused(!paused)}
          aria-label={paused ? "Play animation" : "Pause animation"}
          title={paused ? "Play animation" : "Pause animation"}
        >
          <svg aria-hidden="true" viewBox="0 0 16 16" width="16" height="16" fill="currentColor">
            <path d={paused ? "M4 2 14 8 4 14Z" : "M4 2H7V14H4ZM9 2H12V14H9Z"} />
          </svg>
        </button>
      )}
    </>
  );
}

export function Preview({
  persona,
  name,
  sample,
  disabled,
}: {
  persona: Persona;
  name: string;
  sample: string;
  disabled?: boolean;
}) {
  const [speaking, setSpeaking] = useState(false);
  const shape = persona.avatar;
  return (
    <div className="persona-sample" data-shape={shape} data-speaking={speaking}>
      {shape && shape !== "none" && <Illustration shape={shape} speaking={speaking} disabled={disabled} />}
      <strong>{name}</strong>
      <p>{sample}</p>
      <Speak text={sample} voice={persona.voice} label="Preview voice" onSpeaking={setSpeaking} />
    </div>
  );
}
