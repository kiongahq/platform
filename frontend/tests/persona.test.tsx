import "./setup-dom";
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { act, cleanup, fireEvent, render } from "@testing-library/react";
import { Speak } from "../features/persona/Persona";

afterEach(cleanup);
function device(local = true) {
  const spoken: SpeechSynthesisUtterance[] = [];
  let cancelled = 0;
  class Utterance { constructor(public text: string) {} }
  Object.assign(window, {
    SpeechSynthesisUtterance: Utterance,
    speechSynthesis: {
      getVoices: () => [{default:true,localService:false,lang:"en"}, ...(local ? [{localService:true,lang:"sw"}] : [])],
      speak: (line: SpeechSynthesisUtterance) => spoken.push(line),
      cancel: () => cancelled++,
    },
  });
  Object.assign(globalThis, { SpeechSynthesisUtterance: Utterance });
  return { spoken, cancelled: () => cancelled };
}
test("voice stays off until requested and remote services never receive reports", () => {
  const engine = device(false);
  const view = render(<Speak text="Private" voice="off" />);
  assert.equal(view.queryByRole("button"), null);
  view.rerender(<Speak text="Private" voice="calm"/>);
  fireEvent.click(view.getByRole("button"));
  view.getByText(/No on-device voice/);
  assert.equal(engine.spoken.length, 0);
});
test("local playback splits reports, ignores stale callbacks and stops on navigation", () => {
  const engine = device();
  const text = "a".repeat(199) + "🌱 Done.";
  const view = render(<><Speak voice="bright" text={text} avatar="spark" /><Speak voice="steady" text="Next" label="Other" /></>);
  assert.equal(engine.spoken.length, 0);
  fireEvent.click(view.getByRole("button",{name:"Listen"}));
  const [first] = engine.spoken;
  assert.equal(first.text, "a".repeat(199));
  assert.equal(first.voice?.localService, true);
  assert.equal(first.pitch, 1.15);
  assert.ok(view.container.querySelector('svg[data-active="true"]'));
  act(()=>first.onend!.call(first, {} as SpeechSynthesisEvent));
  assert.equal(engine.spoken[1].text, "🌱 Done.");
  fireEvent.click(view.getByRole("button",{name:"Other"}));
  assert.equal(engine.cancelled(),1);
  act(()=>first.onend!.call(first, {} as SpeechSynthesisEvent));
  assert.equal(engine.spoken.length,3);
  view.unmount();
  assert.equal(engine.cancelled(),2);
});
