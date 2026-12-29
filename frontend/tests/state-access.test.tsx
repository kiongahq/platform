import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import { fireEvent, waitFor, within } from "@testing-library/react";
import { freshPage, gateway, held, page, settle, type View } from "./console.gateway";

freshPage();
const count = (view: View, text: string | RegExp) => view.queryAllByText(text).length;
const CATALOG = { "GET /api/v1/iam/catalog": { actions: [{ action: "pipelines.read" }], profiles: [] } };
async function simulator(answers: Record<string, unknown>) {
  gateway({ ...CATALOG, ...answers });
  const view = page("access");
  fireEvent.click(await view.findByRole("tab", { name: "Simulator" }));
  await view.findByRole("option", { name: "pipelines.read" });
  fireEvent.change(view.getByLabelText(/^Action/), { target: { value: "pipelines.read" } });
  fireEvent.change(view.getByLabelText(/^Resource(?! profile)/), { target: { value: "kionga:project/p1" } });
  const ask = (principal: string) => {
    fireEvent.change(view.getByLabelText(/^Account subject/), { target: { value: principal } });
    fireEvent.submit(view.getByRole("button", { name: "Explain access" }).closest("form")!);
  };
  return { view, ask };
}
const explain = (who: string) => `GET /api/v1/iam/explain?action=pipelines.read&resource=kionga%3Aproject%2Fp1&principal=${who}`;
const effective = (who: string) => `GET /api/v1/iam/effective?principal=${who}`;

test("an explanation of one account is gone while the next is asked, and names its account", async () => {
  const ben = held();
  const { view, ask } = await simulator({
    [explain("ada")]: { decision: { allowed: true }, reason: "reason-ada" }, [effective("ada")]: { policies: ["policy-ada"] },
    [explain("ben")]: ben.answer, [effective("ben")]: { policies: ["policy-ben"] },
  });
  ask("ada");
  await view.findByText(/policy-ada/);
  ask("ben");
  await waitFor(() => assert.equal(ben.asked.length, 1));
  assert.equal(count(view, /policy-ada|reason-ada/), 0, "nothing about Ada stands above the question about Ben");
  ben.asked[0]({ decision: { allowed: false }, reason: "reason-ben" });
  await view.findByText(/policy-ben/);
  view.getByRole("heading", { name: "Decision for ben" });
});

test("the decision and the effective policies of one account appear together", async () => {
  const policies = held();
  const { view, ask } = await simulator({ [explain("ada")]: { decision: { allowed: true }, reason: "reason-ada" }, [effective("ada")]: policies.answer });
  ask("ada");
  await waitFor(() => assert.equal(policies.asked.length, 1));
  await settle();
  assert.equal(count(view, /reason-ada/), 0, "a decision does not wait for its policies on screen");
  policies.asked[0]({ policies: ["policy-ada"] });
  await view.findByText(/policy-ada/);
  assert.ok(count(view, /reason-ada/) > 0);
});

test("an explanation leaves with the simulator tab", async () => {
  const { view, ask } = await simulator({ [explain("ada")]: { decision: { allowed: true } }, [effective("ada")]: { policies: ["policy-ada"] } });
  ask("ada");
  await view.findByText(/policy-ada/);
  fireEvent.click(view.getByRole("tab", { name: "Groups" }));
  fireEvent.click(view.getByRole("tab", { name: "Simulator" }));
  assert.equal(count(view, /policy-ada/), 0);
});

test("removing a policy statement leaves the others as they were on screen", async () => {
  gateway({ ...CATALOG, "GET /api/v1/admin/iam/policies": { items: [] } });
  const view = page("access");
  fireEvent.click(await view.findByRole("tab", { name: "Policies" }));
  fireEvent.click(await view.findByRole("button", { name: /(Create|New) policy/ }));
  const add = await view.findByRole("button", { name: "Add statement", hidden: true });
  fireEvent.click(add);
  fireEvent.click(add);
  const statements = () => [...view.container.ownerDocument.querySelectorAll("dialog fieldset:not(.form-lock)")].filter((item) => item.querySelector("button"));
  assert.equal(statements().length, 2);
  const second = statements()[1];
  fireEvent.click(within(statements()[0] as HTMLElement).getByRole("button", { name: /Remove/, hidden: true }));
  assert.equal(statements().length, 1);
  assert.ok(statements()[0] === second, "the second statement keeps its own fields");
});

test("choosing a resource profile keeps what was typed about the account", async () => {
  const profiles = held();
  let sent: any;
  gateway({
    "GET /api/v1/admin/resource-profiles": profiles.answer,
    "PUT /api/v1/admin/users/ada": (body: any) => { sent = body; return {}; },
  });
  const view = page("access");
  fireEvent.click(await view.findByRole("button", { name: "Provision user" }));
  const dialog = within(await view.findByRole("dialog", { name: "Provision user", hidden: true }));
  const type = (label: RegExp, value: string) => fireEvent.change(dialog.getByLabelText(label), { target: { value } });
  type(/^Account subject/, "ada");
  type(/^Email/, "ada@example.com");
  type(/^vCPU/, "3");
  profiles.asked[0]({ items: [{ name: "custom", compute: {} }, { name: "team", label: "Team", storage_gb: 100, compute: { vcpus: 4, memory_gb: 8 } }] });
  await dialog.findByRole("option", { name: "Team", hidden: true });
  assert.equal((dialog.getByLabelText(/^vCPU/) as HTMLInputElement).value, "3", "a custom allocation stays when the profiles arrive");
  type(/^Resource profile/, "team");
  assert.equal((dialog.getByLabelText(/^Email/) as HTMLInputElement).value, "ada@example.com");
  fireEvent.submit(dialog.getByLabelText(/^Email/).closest("form")!);
  await waitFor(() => assert.ok(sent, "the account is saved"));
  assert.deepEqual([sent.email, sent.compute.profile, sent.compute.vcpus, sent.storage.size_gb], ["ada@example.com", "team", 4, 100]);
});

test("a policy takes no input while it is saved", async () => {
  const save = held();
  gateway({ ...CATALOG, "GET /api/v1/admin/iam/policies": { items: [] }, "POST /api/v1/admin/iam/policies": save.answer });
  const view = page("access");
  fireEvent.click(await view.findByRole("tab", { name: "Policies" }));
  fireEvent.click(await view.findByRole("button", { name: /(Create|New) policy/ }));
  const id = await view.findByLabelText("Policy ID");
  fireEvent.submit(id.closest("form")!);
  await waitFor(() => assert.equal(save.asked.length, 1));
  assert.ok(id.matches(":disabled"), "nothing is typed that is not sent");
  save.asked[0]({});
});
