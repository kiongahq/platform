import { dom } from "./setup-dom";
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { render, cleanup, waitFor, fireEvent } from "@testing-library/react";
import { OperationsView } from "../features/operations/OperationsView";
import type { Identity } from "../lib/types";

const identity: Identity = {
  subject: "admin",
  email: "admin@example.com",
  roles: ["admin"],
  services: [],
  mode: "local",
  permissions: { git_write: true },
  provisioned: true,
};
const calls: { path: string; method: string; body: any }[] = [];
let project: any, refusal: string;
function open(view: string, resource: string) {
  calls.length = 0;
  refusal = "";
  history.replaceState(null, "", `http://localhost/console/${view}`);
  Object.assign(globalThis, { localStorage: dom.window.localStorage });
  dom.window.HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  dom.window.HTMLDialogElement.prototype.close = function () {
    this.open = false;
  };
  globalThis.fetch = async (input, options) => {
    const path = String(input),
      method = options?.method || "GET",
      body = options?.body ? JSON.parse(String(options.body)) : undefined;
    calls.push({ path, method, body });
    if (method === "PUT" && refusal)
      return new Response(JSON.stringify({ error: "validation_error", message: refusal }), { status: 422, headers: { "Content-Type": "application/json" } });
    if (method === "PUT") project = { ...project, repository: { ...body, provider: "github", synced_at: "2026-12-27T14:08:59Z" } };
    const value = path.startsWith("/api/v1/models/huggingface")
      ? { items: [
          { id: "acme/licensed", pipeline_tag: "text-generation", downloads: 1234567, tags: ["license:apache-2.0"] },
          { id: "acme/unstated", pipeline_tag: "text-generation", tags: [] },
        ] }
      : path === "/api/v1/projects/p1" || method === "PUT"
        ? project
        : path === "/api/v1/settings/github"
          ? { connected: false, configured: false }
          : { items: path === "/api/v1/projects" ? [project] : [] };
    return new Response(JSON.stringify(value), { status: 200, headers: { "Content-Type": "application/json" } });
  };
  return render(<OperationsView view={view as any} identity={identity} project="" resource={resource} onNavigate={() => {}} />);
}
afterEach(cleanup);

test("a project shows its repository as a link and says what was not checked", async () => {
  project = { id: "p1", name: "Harbor", template: "none", status: "ready", repository: { url: "https://github.com/acme/model", provider: "github", default_branch: "dev" } };
  const view = open("projects", "p1");
  const link = await view.findByRole("link", { name: "https://github.com/acme/model" });
  assert.equal(link.getAttribute("href"), "https://github.com/acme/model");
  assert.equal(link.getAttribute("rel"), "noopener noreferrer");
  const panel = view.getByRole("region", { name: "Git repository" });
  assert.match(panel.textContent || "", /Default branchdev/);
  assert.match(panel.textContent || "", /did not check that the repository exists/);
  assert.ok(view.getByRole("button", { name: "Change repository" }));
  assert.equal(view.queryByText("View repository"), null, "the raw record no longer repeats it");
});

test("an SSH address is shown as text, never as a link", async () => {
  project = { id: "p1", name: "Harbor", template: "none", status: "ready", repository: { url: "git@github.com:acme/model.git", provider: "github", default_branch: "main" } };
  const view = open("projects", "p1");
  await view.findByText("git@github.com:acme/model.git");
  assert.equal(view.queryByRole("link", { name: /acme\/model/ }), null);
});

test("connecting a repository shows the server's refusal, then confirms the save", async () => {
  project = { id: "p1", name: "Harbor", template: "none", status: "ready" };
  const view = open("projects", "p1");
  await view.findByText("No repository is connected to this project.");
  fireEvent.click(view.getByRole("button", { name: "Connect repository" }));
  const dialog = view.container.ownerDocument.querySelector("dialog")!;
  const url = dialog.querySelector<HTMLInputElement>('input[name="url"]') || (view.getByLabelText(/Repository URL/) as HTMLInputElement);
  const submit = () => fireEvent.submit(dialog.querySelector("form")!);
  refusal = "repository URL must name the owner and the repository, such as https://github.com/owner/name";
  fireEvent.change(url, { target: { value: "https://github.com" } });
  submit();
  await waitFor(() => assert.match(dialog.textContent || "", /must name the owner and the repository/));
  assert.equal(url.value, "https://github.com", "what was typed stays");
  assert.equal(view.queryByText("Repository saved."), null);
  refusal = "";
  fireEvent.change(url, { target: { value: "https://github.com/acme/model" } });
  submit();
  await view.findByText("Repository saved.");
  await view.findByRole("link", { name: "https://github.com/acme/model" });
  assert.deepEqual(calls.filter((call) => call.method === "PUT").at(-1), {
    path: "/api/v1/projects/p1/repository", method: "PUT", body: { url: "https://github.com/acme/model", default_branch: "main" },
  });
});

test("Hugging Face results show a readable license and download count", async () => {
  project = { id: "p1", name: "Harbor", template: "none", status: "ready" };
  const view = open("models", "");
  fireEvent.click(await view.findByRole("button", { name: "Search models" }));
  await view.findByText("acme/licensed");
  assert.ok(view.getByText("apache-2.0"));
  assert.ok(view.getByText((1234567).toLocaleString()));
  assert.ok(view.getByText("Not stated. Review the model card."));
});
