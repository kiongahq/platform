"use client";
import { useRef, type KeyboardEvent, type ReactNode } from "react";

const tabId = (panel: string, value: string) => `${panel}-tab-${value}`;
/** A row of tabs. Only the selected tab is in the Tab order. Left, Right, Home and
 * End move between tabs and select them. `panel` is the id of the `TabPanel`.
 * `onChange` may check something first and refuse. The keys go on from the tab that
 * has focus, which can then differ from the selected one. */
export function Tabs({ label, panel, tabs, value, onChange }: {
  label: string;
  panel: string;
  tabs: [value: string, label: string][];
  value: string;
  onChange: (value: string) => void;
}) {
  const list = useRef<HTMLDivElement>(null);
  function move(event: KeyboardEvent) {
    const all = [...(list.current?.querySelectorAll<HTMLElement>("[role=tab]") || [])];
    const at = all.indexOf(event.target as HTMLElement), last = tabs.length - 1;
    const to = {
      ArrowRight: at === last ? 0 : at + 1,
      ArrowLeft: at <= 0 ? last : at - 1,
      Home: 0,
      End: last,
    }[event.key];
    if (to === undefined || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    event.preventDefault();
    onChange(tabs[to][0]);
    all[to]?.focus();
  }
  return (
    <div className="tabs" role="tablist" aria-label={label} ref={list} onKeyDown={move}>
      {tabs.map(([id, name]) => (
        <button
          key={id}
          type="button"
          role="tab"
          id={tabId(panel, id)}
          aria-selected={id === value}
          aria-controls={panel}
          tabIndex={id === value ? 0 : -1}
          onClick={() => onChange(id)}
        >
          {name}
        </button>
      ))}
    </div>
  );
}
/** The panel is in the Tab order, so a panel that holds only text can be reached. */
export function TabPanel({ id, value, children }: { id: string; value: string; children: ReactNode }) {
  return <div className="tab-panel" role="tabpanel" tabIndex={0} id={id} aria-labelledby={tabId(id, value)}>{children}</div>;
}
