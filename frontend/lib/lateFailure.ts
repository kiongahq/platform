"use client";
import { useLayoutEffect, useRef } from "react";
import { errorMessage } from "./api";

export const LATE_FAILURE = "kionga:late-failure";
const shown = new WeakSet<object>();
/** Remember that the person can already read this failure on the page. */
export function markShown(failure: unknown) {
  if (failure && typeof failure === "object") shown.add(failure);
}
/** Tell the person about a failure whose control is no longer on screen. The
 * console shows it above every page, because the part that asked is gone. */
export function reportLateFailure(failure: unknown) {
  if (failure && typeof failure === "object" && shown.has(failure)) return;
  markShown(failure);
  const detail = typeof failure === "string" ? failure : errorMessage(failure);
  window.dispatchEvent(new window.CustomEvent(LATE_FAILURE, { detail }));
}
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
