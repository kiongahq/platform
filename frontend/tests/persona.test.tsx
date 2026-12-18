import "./setup-dom";
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { act, cleanup, fireEvent, render } from "@testing-library/react";
import { Preview } from "../features/persona/Preview";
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

function delayedDevice() {
  const deviceState = device();
  const events = new window.EventTarget();
  const engine = window.speechSynthesis;
  const voices = engine.getVoices;
  Object.assign(engine, {
    getVoices: () => [],
    addEventListener: events.addEventListener.bind(events),
    removeEventListener: events.removeEventListener.bind(events),
  });
  return {
    ...deviceState,
    load: () => act(() => {
      engine.getVoices = voices;
      events.dispatchEvent(new window.Event("voiceschanged"));
    }),
  };
}

test("a first click waits for a local voice and starts only once", () => {
  const engine = delayedDevice();
  const view = render(<Speak voice="steady" text="Hello" />);
  fireEvent.click(view.getByRole("button"));
  assert.equal(view.queryByRole("status"), null);
  assert.equal(engine.spoken.length, 0);
  engine.load();
  engine.load();
  assert.equal(engine.spoken.length, 1);
  assert.equal(engine.spoken[0].voice?.localService, true);
});

test("a pending request can be stopped or discarded without cancelling other audio", () => {
  const engine = delayedDevice();
  const view = render(<Speak voice="calm" text="First" />);
  fireEvent.click(view.getByRole("button"));
  fireEvent.click(view.getByRole("button", { name: "Stop playback" }));
  fireEvent.click(view.getByRole("button"));
  view.rerender(<Speak voice="calm" text="Second" />);
  fireEvent.click(view.getByRole("button", { name: "Listen" }));
  view.unmount();
  engine.load();
  assert.equal(engine.spoken.length, 0);
  assert.equal(engine.cancelled(), 0);
});

test("a voice list that stays empty times out and ignores late arrivals", (context) => {
  const engine = delayedDevice();
  const view = render(<Speak voice="steady" text="Hello" />);
  const schedule = context.mock.method(window, "setTimeout");
  fireEvent.click(view.getByRole("button"));
  const timeout = schedule.mock.calls.find(call => call.arguments[1] === 3000);
  assert.ok(timeout, "expected a bounded wait for voices");
  act(() => timeout.arguments[0]());
  view.getByText(/No on-device voice/);
  engine.load();
  assert.equal(engine.spoken.length, 0);
  assert.equal(engine.cancelled(), 0);
});

test("the preview reacts to a real speech start and ignores cancelled callbacks", () => {
  const engine = device();
  const view = render(<Preview name="Mira" persona={{avatar:"orbit",voice:"calm"}} sample="Hello" />);
  const speaking = () => view.container.querySelector(".persona-sample")?.getAttribute("data-speaking");
  fireEvent.click(view.getByRole("button", {name:"Preview voice"}));
  const [utterance] = engine.spoken;
  assert.equal(speaking(), "false");
  const start = () => act(() => utterance.onstart!.call(utterance, {} as SpeechSynthesisEvent));
  start();
  assert.equal(speaking(), "true");
  fireEvent.click(view.getByRole("button", {name:"Stop playback"}));
  start();
  assert.equal(speaking(), "false");
});
