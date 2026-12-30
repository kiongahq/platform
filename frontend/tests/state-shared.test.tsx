import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { fireEvent, render, waitFor } from "@testing-library/react";
import { Form } from "../features/operations/shared";
import { ResourceTable } from "../features/shared/View";
import { LATE, freshPage, gateway, held, loseFocus, page, refused } from "./console.gateway";

freshPage();
test("a form takes no input while its answer is pending, and then gives the focus back", async () => {
  const save = held();
  const view = render(<Form fields={[{ name: "name", label: "Name" }]} submit="Save" onSubmit={async () => { await save.answer(); }} />);
  const field = view.getByLabelText("Name") as HTMLInputElement, control = view.getByRole("button", { name: "Save" }) as HTMLButtonElement;
  control.focus();
  fireEvent.submit(field.closest("form")!);
  await waitFor(() => assert.equal(save.asked.length, 1));
  assert.ok(field.matches(":disabled"), "nothing is typed that is not sent");
  await loseFocus(control);
  save.asked[0]({});
  await waitFor(() => assert.equal(field.matches(":disabled"), false));
  assert.ok(document.activeElement === control, "the keyboard stays on Save");
});

test("two rows with one name keep what is open in them apart", () => {
  const row = (version: string) => ({ name: "greeting", version });
  const table = (versions: string[]) => (
    <ResourceTable rows={versions.map(row)} columns={[{ key: "version", label: "Version" }]} actions={(item) => <button>{`Open ${item.version}`}</button>} />
  );
  const errors: unknown[] = [], log = console.error;
  console.error = (...all: unknown[]) => { errors.push(all[0]); };
  let page!: ReturnType<typeof render>;
  try {
    page = render(table(["1", "2"]));
  } finally { console.error = log; }
  assert.deepEqual(errors.filter((text) => /same key/.test(String(text))), []);
  // What a person opened in the second row stays with it when the first one goes.
  const { rerender, getByRole } = page;
  const second = getByRole("button", { name: "Open 2" });
  second.focus();
  rerender(table(["2"]));
  assert.ok(second.isConnected && document.activeElement === second, "version 2 keeps its own row");
});

test("two actions refused in the same words are reported as two", async () => {
  const revoke = held();
  gateway({
    "GET /api/v1/admin/users": { items: [{ subject: "ada", role: "user" }] },
    "DELETE /api/v1/admin/users/ada": revoke.answer,
  });
  const view = page("access");
  for (const asked of [1, 2]) {
    fireEvent.click(await view.findByRole("button", { name: "Revoke access" }));
    await waitFor(() => assert.equal(revoke.asked.length, asked));
    fireEvent.click(view.getByRole("tab", { name: "Groups" }));
    revoke.asked[asked - 1](refused("The last administrator cannot be removed"));
    if (asked === 1) {
      await view.findByText(LATE + "The last administrator cannot be removed");
      fireEvent.click(view.getByRole("tab", { name: "Users" }));
    }
  }
  await view.findByText("2 actions you started earlier did not succeed: The last administrator cannot be removed");
});
