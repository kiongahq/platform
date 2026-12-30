# Kionga interface design system

Kionga uses the Cobalt visual system across its console, workspaces, writing studio, API reference and public pages. The interface presents resources, their state and the next available action with minimal decoration.

## Foundations

Colors, typography, spacing, borders, elevation and motion are semantic tokens in `frontend/app/globals.css`. Components consume those tokens rather than declaring independent colors or font stacks.

- Light mode is the default, independent of the operating system. Dark mode applies only when explicitly selected and uses the corresponding graphite surface hierarchy. Surfaces use cool near-white paper steps with blue-grey rules.
- Cobalt marks primary actions, current selection and focus. Success, warning and failure have separate semantic colors and visible text.
- Familjen Grotesk provides headings, IBM Plex Sans provides application text, and JetBrains Mono provides code and machine values. Font files and licenses are self-hosted in `frontend/public/fonts/`.
- Controls use restrained keycap depth. Panels use a small radius, with cut corners where supported by the browser.
- Layouts use a four-pixel spacing scale. Content has a capped measure; wide displays increase the gutters rather than stretching text indefinitely.

## Operational screens

Console screens lead with the resource or task: a table, execution timeline, graph canvas, document or inspector. They use a fixed application type scale and compact, legible controls.

Navigation, filters, sorting, pagination and selected resources must have clear URL state. Every data region supports loading, empty, error and populated states. Access restrictions and unavailable dependencies are explicit states.

Prefer tables for comparable records, detail panels for resource context, and inline controls for small edits. Use dialogs for focused tasks that require a clear boundary. Dialogs manage focus, support Escape and return focus to their trigger.

## Public and editorial surfaces

Public pages use the same tokens and controls with more generous spacing. Product claims describe actual capabilities. Screenshots and figures must come from the product or a declared example; activity, statistics and testimonials are never invented.

Articles use a narrow reading measure, strong heading hierarchy and clear author/date metadata. The studio keeps formatting controls subordinate to the document and makes saving, review and publishing state explicit.

## Interaction and accessibility

- Interactive elements have visible keyboard focus and meaningful accessible names.
- Controls expose default, hover, active, focus, disabled, loading, error and success states as appropriate.
- Motion communicates state and respects reduced-motion preferences.
- Status does not rely on color alone. Text and icons convey meaning without decorative dots.
- Statuses, codes and record field names from the gateway go through `frontend/lib/labels.ts`. Never print a raw value such as `not_configured` as the text.
- Name a project wherever one is shown. The id is the fallback when the name is not available.
- An error stands beside the control that caused it, is announced to screen readers and stays until that part of the page changes or the action runs again. Use `usePlacedFeedback` for a page with several parts, and the place argument of `useAction` with the table's `note` for row actions. The top of a page is only for errors about the whole page. What a whole page reports after an action, such as "Saved.", is a `PageNotice`: it floats at the foot of the window, because the person can have scrolled anywhere, and it moves neither the page nor the focus. `useAction` does this by itself.
- What a person typed, loaded or was told about one item never reaches another. Give an editor or dialog that can switch items the item's id as its `key`, and keep the results of its requests inside it. Give `useAction` the item on screen as its subject, and put an answer on screen through `done`, not after `await`. In a `Form` or `ActionForm`, send the request and reload lists in `onSubmit`, and close the dialog or go to the new item in `onDone`. Open something with `read`, change something with `run`.
- An answer keeps its question. Store both in one state value, show the answer only while its question is the one on screen, and clear it before the next one is asked. Ask for answers that are shown together at once, and show them together.
- Rows that hold something on screen, such as an uncontrolled field or an open section, never take their key from their position. Use the id of the row, or `useRowKeys` when nothing names it.
- Content stays on screen while it loads again, and with it the keyboard focus and what was typed. Pass `data` to `State`, and `loading && !data` to `DataState`. A reload replaces no unsaved edits. A page that refreshes by itself also stays when one refresh fails: show the error with it, and go on refreshing. It leaves the screen only when the gateway refuses it. While a form is saving, its fields take no input: wrap them in `FormLock`, and call `useHeldFocus` so that the keyboard stays where it was.
- A refused change is never silent, and is shown once. Where it shows follows from what is on screen when the answer arrives: beside its control, or in the notice above every page when that place is gone or hidden. `useAction`, `Form`, `ActionForm` and `usePlacedFeedback` do this by themselves. Give them the failure, not only its text, so that a form around a page action can take the message over. Code with its own `catch` and its own error state calls `reportLateFailure` from `frontend/lib/lateFailure.ts` once it has left the screen.
- Use `Tabs` and `TabPanel` from `frontend/components/ui/Tabs.tsx` for tabs. They mark the selected tab and handle the arrow, Home and End keys, also when a change of tab is checked first.
- The Refresh button in the page header reloads every list on the page. Do not add a second one. A button that reloads less, or that stands in a dialog, names what it reloads. After creating or changing something that another list shows, dispatch `kionga:refresh`.
- The menu, the page heading and the browser tab use one name, from `frontend/lib/navigation.ts`.
- Destructive operations require confirmation or a recoverable action.
- Mobile layouts preserve access to navigation, forms, tables and workflow actions.

## Content and implementation

Use sentence-case labels and concrete product language. Avoid decorative eyebrow labels, tracked capitals, gradients, glass surfaces and unsupported claims.

React owns each application subtree and its interaction state. Shared layouts and controls follow this system; feature components do not introduce separate visual themes. Backend authorization and resource lifecycle remain authoritative.

## Code, fields and navigation

Structured data and source code use a shared numbered viewer with syntax treatment, wrapping and copy controls. Copying returns source text without line numbers. JSON and YAML editors share a scroll-synchronized gutter and an explicit format action; invalid input remains available for correction. Formatting preserves JSON numeric lexemes and YAML comments and anchors.

Dropdowns retain native selection, form and keyboard behavior inside a consistent field with a Material chevron. Icon controls use the bundled Material Design Icons sprite and expose accessible labels. Console navigation uses distinct Build, Agents, Models and data, and Operate groups. The Agents group starts with reusable agents, and each agent page explains which one to use. Resource search finds assigned records by name or ID and carries project context into the destination.

The landing hero uses a dense section-wide ASCII flow field with a quiet area around product copy. Mouse and pen movements leave a continuous character trail that fades over 1.2 seconds; reduced-motion and touch interactions do not generate the trail. Its movement is illustrative, has no playback controls, and stops for reduced-motion preferences or an inactive viewport. The footer renders the product name in responsive character art. Cobalt accents distinguish the access section, selected workspace and resource states; paper, graphite source panels and ruled editorial lists provide different section compositions.

The landing resource registry is explicitly an example. Selecting a resource updates its numbered configuration inspector without creating platform resources. Interactive workspace examples remain local to the browser and link to the corresponding authenticated workspace tools.

The product landing page carries product capabilities and interactive examples only. Editorial content belongs to a separate publication surface with reader navigation. Adopters manage their own publication through the console and studio; Kionga's engineering publication has independent editorial data and hosting. API documentation uses Swagger UI outside product navigation.

Operational graph surfaces use a shared dotted canvas with panning, zoom controls
and a minimap. Agent positions and port connections are controlled state saved
through the graph API; templates and expressions use numbered code editors.
Expanded mode dedicates the viewport to graph tools, palette and inspector.
Pipeline execution nodes expose status, details, filtered logs and permitted
checkpoint resume actions backed by preflight and saved-output reuse.

Resource records use scalar facts, compact value lists and expandable structured
data. Commands remain dedicated code blocks. Generated file manifests use an
expandable directory tree, and failures use distinct alert blocks beside their
output. Storage buckets have explicit icons and S3 segments are addressable links.
Dialog widths and internal tables adapt to the viewport. Select controls retain
native semantics with an explicitly styled picker in supporting browsers.
