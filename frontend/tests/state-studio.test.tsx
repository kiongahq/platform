import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { act, fireEvent, render, waitFor, within } from "@testing-library/react";
import { StudioContext } from "../components/studio/StudioShell";
import { AuthorsView, MediaView, PostsView, SettingsView } from "../components/studio/StudioViews";
import { PostEditor } from "../components/studio/PostEditor";
import { freshPage, gateway, held, refused, settle } from "./console.gateway";

freshPage();
Object.assign(globalThis, { self: window });
const said: string[] = [];
const notify = (text: string) => { said.push(text); };
const setGuard = () => {};
const session: any = { member: { subject: "ada", display_name: "Ada", role: "editorial_admin" } };
const context = { session, notify, setGuard };
const studio = (children: React.ReactNode) => <StudioContext.Provider value={context}>{children}</StudioContext.Provider>;

/** Uploads use XMLHttpRequest. The test decides when each one ends. */
function uploads() {
  const sent: any[] = [];
  class Request {
    upload: any = {}; status = 200; responseText = ""; onload?: () => void; onerror?: () => void;
    open() {} send() { sent.push(this); }
    end(status: number, body: unknown) { this.status = status; this.responseText = JSON.stringify(body); this.onload!(); }
  }
  (globalThis as any).XMLHttpRequest = Request;
  return sent;
}
const file = (name: string) => new window.File(["x"], name, { type: "image/png" });

test("a list of posts is never shown under the title of another", async () => {
  const drafts = held();
  gateway({
    "GET /api/v1/editorial/posts?": { items: [{ id: "1", title: "A published post", slug: "a", status: "published", tags: [], updated_at: "2026-12-27T08:00:00Z" }] },
    "GET /api/v1/editorial/posts?status=draft": drafts.answer,
  });
  const view = render(studio(<PostsView view="posts" />));
  await view.findByText("A published post");
  view.rerender(studio(<PostsView view="drafts" />));
  await waitFor(() => assert.equal(drafts.asked.length, 1));
  assert.equal(view.queryAllByText("A published post").length, 0);
  view.rerender(studio(<PostsView view="posts" />));
  await view.findByText("A published post");
  drafts.asked[0]({ items: [] });
  await settle();
  assert.equal(view.queryAllByText("A published post").length, 1, "the late list of drafts is dropped");
});

test("two uploads with the same file name each show their own result", async () => {
  const sent = uploads();
  gateway({ "GET /api/v1/editorial/media": { items: [] } });
  const view = render(studio(<MediaView />));
  const drop = view.container.querySelector(".media-drop")!;
  fireEvent.drop(drop, { dataTransfer: { files: [file("photo.png")] } });
  fireEvent.drop(drop, { dataTransfer: { files: [file("photo.png")] } });
  await waitFor(() => assert.equal(sent.length, 2));
  await act(async () => { sent[1].end(413, { message: "The file is too large" }); });
  await waitFor(() => assert.equal(view.getAllByText("The file is too large").length, 1));
  await act(async () => { sent[0].end(200, { file: { media_id: "m1" } }); });
  await settle();
  assert.deepEqual([...drop.querySelectorAll("progress")].map((bar) => bar.value), [100, 0]);
});

test("a caption that is not saved stays when the images load again", async () => {
  let alt = "First";
  gateway({
    "GET /api/v1/editorial/media": () => ({ items: [{ id: "m1", alt, caption: "", attribution: "", width: 1, height: 1, status: "attached", created_at: "2026-12-27T08:00:00Z" }, { id: "m2", alt: "Other", caption: "", attribution: "", width: 1, height: 1, status: "attached", created_at: "2026-12-27T08:00:00Z" }] }),
    "PATCH /api/v1/editorial/media/m2": {},
  });
  const view = render(studio(<MediaView />));
  await view.findByDisplayValue("First");
  const card = (id: string) => within(view.container.querySelector<HTMLElement>(`[data-media="${id}"]`)!);
  fireEvent.change(card("m1").getByLabelText("Caption"), { target: { value: "typed" } });
  alt = "Changed elsewhere";
  fireEvent.click(card("m2").getByRole("button", { name: "Save details" }));
  await view.findByDisplayValue("Changed elsewhere");
  assert.equal((card("m1").getByLabelText("Caption") as HTMLInputElement).value, "typed");
});

test("a new member's fields take no input until the answer clears them", async () => {
  const add = held();
  gateway({ "GET /api/v1/editorial/members": { items: [], can_manage: true }, "PUT /api/v1/editorial/members/ben": add.answer });
  const view = render(studio(<AuthorsView />));
  const field = (await view.findByLabelText("Platform identity")) as HTMLInputElement;
  fireEvent.change(field, { target: { value: "ben" } });
  fireEvent.change(view.getByLabelText("Display name"), { target: { value: "Ben" } });
  fireEvent.submit(field.closest("form")!);
  await waitFor(() => assert.equal(add.asked.length, 1));
  assert.ok(field.matches(":disabled"));
  add.asked[0]({});
  await waitFor(() => assert.equal(field.matches(":disabled"), false));
  assert.equal(field.value, "");
});

const post = { id: "p1", title: "My post", slug: "my-post", summary: "Before", blocks: [], tags: [], cover: null, seo: {}, revision: 2, status: "draft", can_edit: true, actions: ["publish"], author: "Ada", created_at: "2026-12-27T08:00:00Z", updated_at: "2026-12-27T08:00:00Z" };
const POST = "/api/v1/editorial/posts/p1";
async function open(extra: Record<string, unknown>) {
  history.replaceState(null, "", "/studio/edit?post=p1");
  gateway({ [`GET ${POST}`]: post, [`GET ${POST}/revisions`]: { items: [3, 2, 1].map((number) => ({ number, created_at: post.created_at, created_by: "Ada", reason: "save" })) }, [`PUT ${POST}`]: (body: any) => ({ ...post, ...body }), ...extra });
  const view = render(studio(<PostEditor />));
  const summary = (await view.findByLabelText("Summary")) as HTMLTextAreaElement;
  return { view, summary };
}

test("a preview shows the text that was checked", async () => {
  const check = held();
  const { view, summary } = await open({ "POST /api/v1/editorial/preview": check.answer });
  fireEvent.click(view.getByRole("button", { name: "Preview" }));
  await waitFor(() => assert.equal(check.asked.length, 1));
  fireEvent.change(summary, { target: { value: "After" } });
  check.asked[0]({});
  const dialog = await view.findByRole("dialog", { name: "Preview", hidden: true });
  within(dialog).getByText("Before");
  assert.equal(within(dialog).queryAllByText("After").length, 0);
});

test("a comparison of revisions is the one asked for last", async () => {
  const compare = held();
  const result = (from: number, to: number) => ({ from, to, summary: { added: 0, removed: 0, changed: 0 }, fields: [], blocks: [] });
  const { view } = await open({ [`GET ${POST}/compare?from=1&to=2`]: compare.answer, [`GET ${POST}/compare?from=2&to=3`]: result(2, 3) });
  fireEvent.click(view.getByRole("button", { name: "History" }));
  const dialog = within(await view.findByRole("dialog", { name: "Revision history", hidden: true }));
  const pick = (number: number) => fireEvent.click(dialog.getByLabelText(`Select revision ${number} to compare`));
  const ask = () => fireEvent.click(dialog.getByRole("button", { name: "Compare selected", hidden: true }));
  pick(1); pick(2); ask();
  await waitFor(() => assert.equal(compare.asked.length, 1));
  pick(1); pick(3); ask();
  await dialog.findByText("Revision 2 to 3");
  compare.asked[0](result(1, 2));
  await settle();
  assert.equal(dialog.queryAllByText("Revision 2 to 3").length, 1);
});

test("the draft takes no input while an earlier revision replaces it", async () => {
  const restore = held();
  const { view, summary } = await open({ [`POST ${POST}/revisions/1/restore`]: restore.answer });
  fireEvent.click(view.getByRole("button", { name: "History" }));
  const dialog = await view.findByRole("dialog", { name: "Revision history", hidden: true });
  fireEvent.click(dialog.querySelector('[data-restore="1"]')!);
  await waitFor(() => assert.equal(restore.asked.length, 1));
  assert.ok(summary.matches(":disabled"));
  restore.asked[0]({ ...post, revision: 4, summary: "Restored" });
  await waitFor(() => assert.equal(summary.value, "Restored"));
  await waitFor(() => assert.equal(summary.matches(":disabled"), false));
});

test("a cover that finishes uploading late does not replace a later choice", async () => {
  const sent = uploads();
  const { view } = await open({});
  const choose = (name: string) => fireEvent.change(view.container.querySelector("#ed-cover-file")!, { target: { files: [file(name)] } });
  choose("first.png");
  choose("second.png");
  await waitFor(() => assert.equal(sent.length, 2));
  await act(async () => { sent[1].end(200, { file: { media_id: "second" } }); });
  await act(async () => { sent[0].end(200, { file: { media_id: "first" } }); });
  await settle();
  const covers = [...view.container.querySelectorAll<HTMLImageElement>('img[src^="/media/blog/"]')].map((image) => image.getAttribute("src"));
  assert.deepEqual(covers, ["/media/blog/second/480"]);
});

test("Markdown is not added after its dialog was closed", async () => {
  const convert = held();
  const { view } = await open({ "POST /api/v1/editorial/markdown": convert.answer });
  fireEvent.click(view.getByRole("button", { name: "Import Markdown" }));
  const dialog = await view.findByRole("dialog", { name: "Import Markdown", hidden: true });
  fireEvent.submit(dialog.querySelector("form")!);
  await waitFor(() => assert.equal(convert.asked.length, 1));
  fireEvent.click(within(dialog).getByRole("button", { name: "Close Import Markdown", hidden: true }));
  convert.asked[0]({ blocks: [{ type: "paragraph", data: { text: "imported words here" } }] });
  await settle();
  assert.equal(view.container.querySelector("#ed-words")!.textContent, "0 words");
});

test("a refused publication names its post after the person left the editor", async () => {
  const publish = held();
  const { view } = await open({ [`POST ${POST}/transition`]: publish.answer });
  fireEvent.click(view.container.querySelector('[data-action="publish"]')!);
  await waitFor(() => assert.equal(publish.asked.length, 1));
  view.unmount();
  said.length = 0;
  publish.asked[0](refused("The slug is taken", 409));
  await settle();
  assert.deepEqual(said, ["My post: The slug is taken"]);
});

test("the blog settings take no input while they are saved", async () => {
  const save = held();
  gateway({ "GET /api/v1/editorial/settings": { title: "Blog", description: "" }, "PUT /api/v1/editorial/settings": save.answer });
  const view = render(studio(<SettingsView />));
  const headline = await view.findByLabelText("Blog headline");
  fireEvent.submit(headline.closest("form")!);
  await waitFor(() => assert.equal(save.asked.length, 1));
  assert.ok(headline.matches(":disabled"), "nothing is typed that is not sent");
  save.asked[0]({});
  await waitFor(() => assert.equal(headline.matches(":disabled"), false));
});

test("an image that is uploaded after its article was closed says where it is", async () => {
  const sent = uploads();
  const { view } = await open({});
  fireEvent.change(await view.findByLabelText("Upload article image"), { target: { files: [file("photo.png")] } });
  await waitFor(() => assert.equal(sent.length, 1));
  view.unmount();
  // The editor is taken down shortly after its page.
  await settle();
  said.length = 0;
  await act(async () => { sent[0].end(200, { file: { media_id: "m1" } }); });
  await settle();
  assert.deepEqual(said, ["The image is in the media library. Its article was closed before the image could be added."]);
});

test("members and images leave the screen when the studio refuses them", async () => {
  const member = { subject: "bo", display_name: "Bo", email: "bo@example.com", role: "author", disabled: false };
  for (const [Page, address, answer, text] of [
    [AuthorsView, "members", { can_manage: true, items: [member] }, "Bo"],
    [MediaView, "media", { items: [{ id: "m1", alt: "A bicycle", width: 1, height: 1 }] }, "A bicycle"],
  ] as const) {
    let now: unknown = answer;
    gateway({ [`GET /api/v1/editorial/${address}`]: () => now, "PUT /api/v1/editorial/members/bo": {} });
    const view = render(studio(<Page />));
    const shown = () => view.container.innerHTML.includes(text);
    await waitFor(() => assert.ok(shown(), address));
    if (Page === AuthorsView) {
      now = refused("Bad gateway", 502);
      fireEvent.change(view.getByLabelText("Role for Bo"), { target: { value: "editor" } });
      await view.findByText("Bad gateway");
      assert.ok(shown(), "a passing fault leaves the list");
      now = refused("You are no longer a member", 403);
      fireEvent.click(view.getByRole("button", { name: "Retry" }));
      await view.findByText("You are no longer a member");
      assert.ok(!shown() && !view.container.innerHTML.includes("bo@example.com"));
      assert.equal(view.queryAllByRole("button", { name: "Add member" }).length, 0);
    } else {
      const sent = uploads();
      now = refused("You are no longer a member", 403);
      fireEvent.drop(view.container.querySelector(".media-drop")!, { dataTransfer: { files: [file("photo.png")] } });
      await waitFor(() => assert.equal(sent.length, 1));
      await act(async () => { sent[0].end(200, { file: { media_id: "m2" } }); });
      await view.findByText("You are no longer a member");
      assert.ok(!shown());
    }
    view.unmount();
  }
});

test("a cover that is still uploading does not replace the cover of a restored revision", async () => {
  const sent = uploads();
  const { view, summary } = await open({ [`POST ${POST}/revisions/1/restore`]: { ...post, revision: 4, summary: "Restored", cover: { media_id: "old", alt: "" } } });
  fireEvent.change(view.container.querySelector("#ed-cover-file")!, { target: { files: [file("late.png")] } });
  await waitFor(() => assert.equal(sent.length, 1));
  fireEvent.click(view.getByRole("button", { name: "History" }));
  const dialog = await view.findByRole("dialog", { name: "Revision history", hidden: true });
  fireEvent.click(dialog.querySelector('[data-restore="1"]')!);
  await waitFor(() => assert.equal(summary.value, "Restored"));
  await act(async () => { sent[0].end(200, { file: { media_id: "late" } }); });
  await settle();
  const covers = [...view.container.querySelectorAll<HTMLImageElement>('img[src^="/media/blog/"]')].map((image) => image.getAttribute("src"));
  assert.deepEqual(covers, ["/media/blog/old/480"]);
});
