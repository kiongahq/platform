"use client";
import { useLayoutEffect, useRef } from "react";
import { errorMessage } from "./api";

// One failure can pass through several parts, such as a page action inside a form.
// The part that shows it holds it here, with the way to take it back.
const holders = new WeakMap<object, () => void>();
const key = (failure: unknown) =>
  failure && typeof failure === "object" ? failure : null;
/** Show a failure in one place only. Whoever showed it before takes it back. */
export function holdFailure(failure: unknown, withdraw: () => void) {
  const known = key(failure);
  if (!known) return;
  const earlier = holders.get(known);
  holders.set(known, withdraw);
  earlier?.();
}
/** The holder could not show it after all, so another part may report it. */
export function releaseFailure(failure: unknown) {
  const known = key(failure);
  if (known) holders.delete(known);
}

type Late = { text: string };
let late: Late[] = [];
const listeners = new Set<() => void>();
function change(next: Late[]) {
  late = next;
  listeners.forEach((listener) => listener());
}
/** Tell the person about a failure that has no place on screen. The console shows
 * it above every page until it is dismissed. A failure that another part already
 * shows is left there. */
export function reportLateFailure(failure: unknown) {
  const known = key(failure);
  if (known && holders.has(known)) return;
  const entry = { text: typeof failure === "string" ? failure : errorMessage(failure) };
  holdFailure(failure, () => change(late.filter((item) => item !== entry)));
  change([...late, entry]);
}
export const lateFailures = {
  subscribe(listener: () => void) {
    listeners.add(listener);
    return () => void listeners.delete(listener);
  },
  current: () => late,
  dismiss: () => change([]),
};
/** Whether the component is still on screen, for code that waits for an answer. */
export function useOnScreen() {
  const onScreen = useRef(false);
  useLayoutEffect(() => {
    onScreen.current = true;
    return () => {
      onScreen.current = false;
    };
  }, []);
  return onScreen;
}
