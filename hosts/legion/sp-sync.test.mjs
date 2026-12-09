// Tests for sp-sync.mjs: `node --test hosts/legion/sp-sync.test.mjs`. No live SP, T3 or registry: SP is a fake
// object, the registry is passed in (or read through a fake `work` script), roots and state live in a temp dir.
import {test, beforeEach, after} from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const TMP = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), "sp-sync-test-"));
const ROOT = path.join(TMP, "root");
const STATE_DIR = path.join(TMP, "state");
process.env.SP_SYNC_ROOTS = `${ROOT}=proj`;
process.env.XDG_STATE_HOME = STATE_DIR;
process.env.SP_SYNC_CREATE_TAGS = "0";
process.env.SP_SYNC_WORK = path.join(TMP, "no-such-work");
const STATE_FILE = path.join(STATE_DIR, "sp-sync/state.json");

const m = await import("./sp-sync.mjs");

const TAGS = [
  {id: "tw", title: "waiting-on-me"},
  {id: "ta", title: "in-progress"},
  {id: "tp", title: "partial"},
];

after(() => fs.rmSync(TMP, {recursive: true, force: true}));

// A fake SP REST API: `tasks` is what GET /tasks lists; `gone` holds ids it lists but answers 404 TASK_NOT_FOUND for;
// `fail` maps an id to the {status, code} error SP answers for it.
class FakeSP {
  constructor(tasks = [], gone = [], fail = {}) {
    this.tasks = tasks;
    this.gone = new Set(gone);
    this.fail = fail;
    this.calls = [];
  }
  async req(method, p, body) {
    this.calls.push({method, p, body});
    if (p === "/projects") return [{id: "p1", title: "proj", isArchived: false}];
    if (p === "/tags") return TAGS;
    if (method === "GET" && p.startsWith("/tasks")) return this.tasks;
    if (method === "POST" && p === "/tasks") return {id: `new-${this.calls.length}`};
    const id = p.split("/")[2];
    if (this.gone.has(id)) {
      const e = new Error(`SP ${method} /tasks/${id} -> 404 {"ok":false,"error":{"code":"TASK_NOT_FOUND"}}`);
      e.status = 404;
      e.code = "TASK_NOT_FOUND";
      throw e;
    }
    if (this.fail[id]) {
      const e = new Error(`SP ${method} /tasks/${id} -> ${this.fail[id].status}`);
      Object.assign(e, this.fail[id]);
      throw e;
    }
    return {};
  }
  writes() {
    return this.calls.filter((c) => c.method !== "GET");
  }
}
const t3 = {archived: async () => null, archive: async () => {}};

function writeRecord(rel, line3, extra = "") {
  const file = path.join(ROOT, rel);
  fs.mkdirSync(path.dirname(file), {recursive: true});
  fs.writeFileSync(file, `# ${path.basename(rel, ".md")}\n\n${line3}\n${extra}`);
  return file;
}
const task = (file, over = {}) => ({id: `t-${path.basename(file, ".md")}`, title: path.basename(file), notes: `sp-sync: ${file}`, isDone: false, tagIds: [], projectId: "p1", ...over});
const registry = (items) => m.parseRegistry(JSON.stringify({schema: 2, items: items.map((i) => ({next_owner: "none", live_partial: false, source_path: null, ...i}))}));
const readState = () => JSON.parse(fs.readFileSync(STATE_FILE, "utf8"));
const writeState = (units = {}) => {
  fs.mkdirSync(path.dirname(STATE_FILE), {recursive: true});
  fs.writeFileSync(STATE_FILE, JSON.stringify({version: 1, units}));
};
async function run(sp, opts, t) {
  const lines = [];
  t.mock.method(console, "log", (s) => lines.push(String(s)));
  await m.sync(sp, t3, opts);
  t.mock.restoreAll();
  return lines;
}

beforeEach(() => {
  fs.rmSync(ROOT, {recursive: true, force: true});
  fs.rmSync(STATE_DIR, {recursive: true, force: true});
  fs.mkdirSync(ROOT, {recursive: true});
  writeState();
});

// ---------- 1. STATE_LINE ----------

test("STATE_LINE accepts every registry state word", () => {
  assert.deepEqual(m.STATES.toSorted(), ["active", "blocked", "cancelled", "done", "failed", "partially-applied", "proposed", "waiting-owner"]);
  for (const w of m.STATES) {
    assert.deepEqual(m.parseLine3(`Work state: ${w}`), {state: w, note: ""}, w);
    assert.equal(m.parseLine3(`Work state: ${w} (why, 2026-12-01)`)?.note, "why, 2026-12-01", w);
    assert.equal(m.parseLine3(`Work state: ${w} - free text`)?.note, "free text", w);
  }
  assert.deepEqual(m.parseLine3("Work state: active (blocked: waits on X)"), {state: "active", note: "blocked: waits on X"});
  assert.equal(m.parseLine3("Work state: cancelled\r")?.state, "cancelled");
  for (const bad of ["Work state: dropped", "Work state: activex", "Work state: paused", "Work state:", "work state: done", "x Work state: done"]) {
    assert.equal(m.parseLine3(bad), null, bad);
  }
  assert.deepEqual([...m.CLOSED].toSorted(), ["cancelled", "done"]);
});

test("a cancelled record closes its open SP task; a cancelled record without a task gets none", async (t) => {
  const a = writeRecord("a.md", "Work state: cancelled (dropped, 2026-12-08)");
  writeRecord("b.md", "Work state: cancelled");
  const sp = new FakeSP([task(a, {tagIds: ["tw"]})]);
  const out = await run(sp, {registry: registry([{id: "a", state: "cancelled"}, {id: "b", state: "cancelled"}])}, t);
  assert.deepEqual(sp.writes().map((c) => [c.method, c.p, c.body?.isDone]), [["PATCH", "/tasks/t-a", true]]);
  assert.equal(readState().units[a].recState, "cancelled");
  assert.match(out.at(-1), /SP tasks done 1,.* errors 0/);
});

test("a cancelled record does not reopen a task sp-sync closed, and an owner-closed task does not rewrite it", async (t) => {
  const a = writeRecord("a.md", "Work state: cancelled");
  writeState({[a]: {taskId: "t-a", recState: "cancelled", seenOpen: true, closedBy: "owner"}});
  const sp = new FakeSP([task(a, {isDone: true})]);
  await run(sp, {registry: registry([{id: "a", state: "cancelled"}])}, t);
  assert.deepEqual(sp.writes(), []);
  assert.match(fs.readFileSync(a, "utf8"), /Work state: cancelled\n/);
});

test("a stale record (line 3 active) of a closed registry item does not reopen its done SP task", async (t) => {
  const a = writeRecord("a.md", "Work state: active");
  writeState({[a]: {taskId: "t-a", recState: "done", seenOpen: false, closedBy: "sp-sync"}});
  const sp = new FakeSP([task(a, {isDone: true})]);
  const out = await run(sp, {registry: registry([{id: "a", state: "done"}])}, t);
  assert.deepEqual(sp.writes(), []);
  assert.match(out.at(-1), /reopened 0, .*errors 0/);
});

// ---------- 2. 404 ----------

test("404 on the reopen PATCH drops taskId, counts no error, and is not retried", async (t) => {
  const a = writeRecord("a.md", "Work state: active");
  writeState({[a]: {taskId: "t-a", recState: "done", seenOpen: false, closedBy: "sp-sync"}});
  const sp = new FakeSP([task(a, {isDone: true})], ["t-a"]);
  const reg = registry([{id: "a", state: "active"}]);
  const out1 = await run(sp, {registry: reg}, t);
  assert.deepEqual(sp.writes().map((c) => [c.method, c.p]), [["PATCH", "/tasks/t-a"]]);
  const st = readState().units[a];
  assert.equal(st.taskId, undefined);
  assert.deepEqual(st.gone, {taskId: "t-a", recState: "active"});
  assert.equal(out1.filter((l) => /404/.test(l)).length, 1);
  assert.match(out1.at(-1), /gone 1, errors 0/);

  sp.calls = [];
  const out2 = await run(sp, {registry: reg}, t);
  assert.deepEqual(sp.writes(), [], "no retry, no new task");
  assert.equal(out2.filter((l) => /404|not found/.test(l)).length, 0, "logged once");
  assert.match(out2.at(-1), /gone 0, errors 0/);
});

test("404 on an update PATCH of an open task is handled the same way", async (t) => {
  const a = writeRecord("a.md", "Work state: active", "Next: agent does X\n");
  writeState({[a]: {taskId: "t-a", recState: "active", seenOpen: true}});
  const sp = new FakeSP([task(a, {notes: `stale\nsp-sync: ${a}`})], ["t-a"]);
  const out = await run(sp, {registry: registry([{id: "a", state: "active"}])}, t);
  assert.equal(readState().units[a].taskId, undefined);
  assert.match(out.at(-1), /gone 1, errors 0/);
});

test("after a 404 the record is synced again once its state changes, never through the dead task", async (t) => {
  const a = writeRecord("a.md", "Work state: waiting-owner");
  writeState({[a]: {recState: "active", gone: {taskId: "t-a", recState: "active"}}});
  const sp = new FakeSP([task(a, {isDone: true})], ["t-a"]);
  await run(sp, {registry: registry([{id: "a", state: "waiting-owner"}])}, t);
  assert.deepEqual(sp.writes().map((c) => [c.method, c.p]), [["POST", "/tasks"]]);
  const st = readState().units[a];
  assert.equal(st.gone, undefined);
  assert.match(st.taskId, /^new-/);
  assert.deepEqual(st.dead, ["t-a"], "a legacy gone id is kept as dead");
});

test("a dead task id is never picked again, even after its record's state changed twice", async (t) => {
  const a = writeRecord("a.md", "Work state: waiting-owner");
  writeState({[a]: {recState: "active", gone: {taskId: "t-a", recState: "active"}, dead: ["t-a"]}});
  const reg = registry([{id: "a", state: "waiting-owner"}]);
  const sp = new FakeSP([task(a, {isDone: true})], ["t-a"]);
  await run(sp, {registry: reg}, t);
  const live = readState().units[a].taskId;
  // SP now lists the dead archived task (done) and the new one; the record moves on again.
  writeRecord("a.md", "Work state: active");
  sp.tasks = [task(a, {isDone: true}), task(a, {id: live, isDone: false})];
  sp.calls = [];
  await run(sp, {registry: reg}, t);
  assert.ok(!sp.calls.some((c) => c.p === "/tasks/t-a"), "the dead task is not touched");
  assert.ok(!sp.writes().some((c) => c.method === "POST"), "no duplicate task");
  assert.equal(readState().units[a].taskId, live);
  // Only the dead task is listed: no reopen of it, a fresh task instead.
  sp.tasks = [task(a, {isDone: true})];
  sp.calls = [];
  await run(sp, {registry: reg}, t);
  assert.deepEqual(sp.writes().map((c) => [c.method, c.p]), [["POST", "/tasks"]]);
});

test("404 TASK_NOT_FOUND on the rule-2 mark-done call drops the task id", async (t) => {
  const a = writeRecord("a.md", "Work state: done");
  writeState({[a]: {taskId: "t-a", recState: "active", seenOpen: true}});
  const sp = new FakeSP([task(a)], ["t-a"]);
  const out = await run(sp, {registry: registry([{id: "a", state: "done"}])}, t);
  assert.deepEqual(sp.writes().map((c) => [c.method, c.p, c.body?.isDone]), [["PATCH", "/tasks/t-a", true]]);
  const st = readState().units[a];
  assert.equal(st.taskId, undefined);
  assert.deepEqual(st.dead, ["t-a"]);
  assert.match(out.at(-1), /gone 1, errors 0/);
});

test("a 404 with another code, or a 500, is an ordinary error: the task id is kept and retried", async (t) => {
  for (const fail of [{status: 404, code: "ROUTE_NOT_FOUND"}, {status: 404}, {status: 500, code: "INTERNAL"}]) {
    const a = writeRecord("a.md", "Work state: done");
    writeState({[a]: {taskId: "t-a", recState: "active", seenOpen: true}});
    const sp = new FakeSP([task(a)], [], {"t-a": fail});
    const out = await run(sp, {registry: registry([{id: "a", state: "done"}])}, t);
    const st = readState().units[a];
    assert.equal(st.taskId, "t-a", JSON.stringify(fail));
    assert.equal(st.gone, undefined);
    assert.equal(st.dead, undefined);
    assert.match(out.at(-1), /gone 0, errors 1/);
  }
});

test("taskNotFound: only a 404 whose code is TASK_NOT_FOUND", () => {
  assert.equal(m.taskNotFound({status: 404, code: "TASK_NOT_FOUND"}), true);
  assert.equal(m.taskNotFound({status: 404, code: "X"}), false);
  assert.equal(m.taskNotFound({status: 404}), false);
  assert.equal(m.taskNotFound({status: 500, code: "TASK_NOT_FOUND"}), false);
});

test("404 when closing a deleted record's task is not an error and not retried", async (t) => {
  const gone = path.join(ROOT, "deleted.md");
  writeState({[gone]: {taskId: "t-deleted", missing: 1, seenOpen: true}});
  const sp = new FakeSP([task(gone)], ["t-deleted"]);
  const reg = registry([{id: "other", state: "active"}]);
  const out1 = await run(sp, {registry: reg}, t);
  assert.match(out1.at(-1), /gone 1, errors 0/);
  sp.calls = [];
  await run(sp, {registry: reg}, t);
  assert.deepEqual(sp.writes(), []);
});

// ---------- 3. waiting-on-me ----------

test("waiting-on-me comes from the registry item, not from the word owner in Next", () => {
  const rec = (state, next = "") => ({state, next, note: ""});
  const tags = m.desiredTagNames;
  assert.deepEqual(tags(rec("active", "ask the owner"), {state: "active", next_owner: "agent"}), ["in-progress"]);
  assert.deepEqual(tags(rec("active"), {state: "active", next_owner: "owner"}), ["waiting-on-me"]);
  assert.deepEqual(tags(rec("active"), {state: "waiting-owner", next_owner: "none"}), ["waiting-on-me"]);
  assert.deepEqual(tags(rec("waiting-owner"), {state: "active", next_owner: "agent"}), ["in-progress"]);
  assert.deepEqual(tags(rec("active"), {state: "done", next_owner: "owner"}), ["in-progress"], "a closed item waits on no one");
  assert.deepEqual(tags(rec("partially-applied"), {state: "active", next_owner: "none"}), ["partial"]);
  assert.deepEqual(tags(rec("active"), {state: "active", next_owner: "none", live_partial: true}), ["partial"]);
  assert.deepEqual(tags(rec("blocked"), {state: "blocked", next_owner: "agent"}), ["in-progress"]);
  assert.deepEqual(tags(rec("cancelled"), {state: "cancelled", next_owner: "owner"}), []);
  assert.deepEqual(tags(rec("done"), {state: "active", next_owner: "owner"}), []);
  // The owner queue's rule (dispatcher owner_queue._items / brief_text.owner_step).
  assert.deepEqual(tags(rec("active"), {state: "proposed", next_owner: "none"}), ["waiting-on-me"], "proposed waits on approval");
  assert.deepEqual(tags(rec("active"), {state: "active", next_owner: "agent", next_action: "agent: build; owner: approve"}), ["waiting-on-me"]);
  assert.deepEqual(tags(rec("active"), {state: "active", next_owner: "none", next_action: "Owner:"}), ["waiting-on-me"], "an empty owner step counts");
  assert.deepEqual(tags(rec("active"), {state: "active", next_owner: "agent", next_action: "agent: ask the owner: later"}), ["in-progress"], "owner: mid-segment is not a segment");
  assert.deepEqual(tags(rec("active"), {state: "done", next_owner: "agent", next_action: "owner: x"}), ["in-progress"]);
  // Registry unreachable: the record alone, as before.
  assert.deepEqual(tags(rec("active", "owner: approve")), ["waiting-on-me"]);
  assert.deepEqual(tags(rec("active", "agent: build")), ["in-progress"]);
  for (const w of ["waiting-owner", "proposed", "failed"]) assert.deepEqual(tags(rec(w)), ["waiting-on-me"], w);
  assert.deepEqual(tags(rec("partially-applied")), ["partial"]);
  assert.deepEqual(tags(rec("blocked")), ["in-progress"]);
});

test("sync retags a task whose Next mentions the owner but whose item waits on an agent", async (t) => {
  const a = writeRecord("a.md", "Work state: active", "Next: owner later; agent now\n");
  writeState({[a]: {taskId: "t-a", recState: "active", seenOpen: true, title: "a"}});
  const sp = new FakeSP([task(a, {tagIds: ["tw", "own"], title: "a"})]);
  await run(sp, {registry: registry([{id: "a", state: "active", next_owner: "agent"}])}, t);
  const patch = sp.writes().find((c) => c.method === "PATCH");
  assert.deepEqual(patch.body.tagIds, ["own", "ta"]);
});

// ---------- 4. registry gating ----------

test("itemFor: source_path, the file stem, the directory for progress/handoff/record.md", () => {
  const own = writeRecord("x/HANDOFF.md", "Work state: active");
  const reg = registry([{id: "stem", state: "active"}, {id: "dir", state: "active"}, {id: "owned", state: "active", source_path: own}, {id: "x", state: "active"}]);
  assert.equal(m.itemFor(reg, path.join(ROOT, "stem.md"), ROOT)?.id, "stem");
  assert.equal(m.itemFor(reg, path.join(ROOT, "dir/progress.md"), ROOT)?.id, "dir");
  assert.equal(m.itemFor(reg, path.join(ROOT, "dir/Record.md"), ROOT)?.id, "dir");
  assert.equal(m.itemFor(reg, path.join(ROOT, "dir/notes.md"), ROOT), undefined);
  assert.equal(m.itemFor(reg, path.join(ROOT, "progress.md"), ROOT), undefined, "progress.md at the root is named by its stem");
  assert.equal(m.itemFor(reg, own, ROOT)?.id, "owned", "source_path wins over the directory name");
});

test("itemFor: the header's item wins (Registry item / Registry / Item / Work item), else the fallbacks", () => {
  const reg = registry([{id: "item-x", state: "active"}, {id: "x", state: "active"}, {id: "y", state: "active"}]);
  const head = (l) => m.headerItemId(["# t", "", "Work state: active", "", l]);
  assert.equal(head("Item: item-x"), "item-x");
  assert.equal(head("Registry item: `item-x`. Parent: other"), "item-x");
  assert.equal(head("Registry: item-x"), "item-x");
  assert.equal(head("Work item: item-x,"), "item-x");
  assert.equal(head("**Work item:** item-x."), "item-x");
  assert.equal(head("Next: agent"), null);
  const file = writeRecord("x/progress.md", "Work state: active", "\nItem: item-x\n");
  const rec = m.parseRecord(file);
  assert.equal(rec.itemId, "item-x");
  assert.equal(m.itemFor(reg, file, ROOT, rec.itemId)?.id, "item-x", "header beats the directory name");
  assert.equal(m.itemFor(reg, file, ROOT, "not-in-registry")?.id, "x", "an unknown header id falls back");
  assert.equal(m.itemFor(reg, file, ROOT)?.id, "x");
});

test("sync gates a record by its header item", async (t) => {
  const file = writeRecord("some-item/progress.md", "Work state: active", "\nItem: item-ru\n");
  const sp = new FakeSP([]);
  const out = await run(sp, {registry: registry([{id: "item-ru", state: "active", next_owner: "owner"}])}, t);
  const post = sp.writes().find((c) => c.method === "POST");
  assert.match(post.body.notes, new RegExp(`sp-sync: ${file}`));
  assert.deepEqual(post.body.tagIds, ["tw"]);
  assert.match(out.at(-1), /created 1, .*unregistered 0, .*errors 0/);
});

test("registry-gated creation: unregistered records get no new task, but their existing tasks keep syncing", async (t) => {
  const reg1 = writeRecord("reg.md", "Work state: active");
  writeRecord("new-unreg.md", "Work state: active");
  const oldUnreg = writeRecord("old-unreg.md", "Work state: done");
  const openUnreg = writeRecord("open-unreg.md", "Work state: active", "Next: agent builds\n");
  writeState({
    [oldUnreg]: {taskId: "t-old-unreg", recState: "active", seenOpen: true},
    [openUnreg]: {taskId: "t-open-unreg", recState: "active", seenOpen: true, title: "open-unreg"},
  });
  const sp = new FakeSP([task(oldUnreg), task(openUnreg, {title: "open-unreg", notes: `stale\nsp-sync: ${openUnreg}`})]);
  const out = await run(sp, {registry: registry([{id: "reg", state: "active"}])}, t);
  const writes = sp.writes();
  const posts = writes.filter((c) => c.method === "POST");
  assert.equal(posts.length, 1);
  assert.match(posts[0].body.notes, new RegExp(`sp-sync: ${reg1}`));
  assert.deepEqual(
    writes.filter((c) => c.method === "PATCH").map((c) => [c.p, c.body.isDone]).toSorted(),
    [
      ["/tasks/t-old-unreg", true],
      ["/tasks/t-open-unreg", undefined],
    ],
    "the done unregistered record closes its task; the open one is kept current",
  );
  assert.ok(!writes.some((c) => c.method === "DELETE"), "never deleted");
  assert.equal(readState().units[oldUnreg].recState, "done");
  assert.match(out.at(-1), /created 1, .*SP tasks done 1, .*unregistered 3, .*errors 0/);
  assert.equal(out.filter((l) => /not a scanned record/.test(l)).length, 0, "an unregistered record is not reported as unscanned");
});

test("registry unreadable (or empty): no task created, tags left alone, record-driven closures still run", async (t) => {
  const empty = () => {
    t.mock.method(console, "log", () => {});
    const r = registry([]);
    t.mock.restoreAll();
    return r;
  };
  for (const reg of [null, empty()]) {
    fs.rmSync(ROOT, {recursive: true, force: true});
    fs.mkdirSync(ROOT, {recursive: true});
    writeRecord("new.md", "Work state: active", "Next: owner approves\n");
    const open = writeRecord("open.md", "Work state: active", "Next: owner approves\n");
    const done = writeRecord("done.md", "Work state: done");
    writeState({
      [open]: {taskId: "t-open", recState: "active", seenOpen: true, title: "open"},
      [done]: {taskId: "t-done", recState: "active", seenOpen: true},
    });
    const sp = new FakeSP([task(open, {title: "open", tagIds: ["ta", "own"], notes: `stale\nsp-sync: ${open}`}), task(done)]);
    const out = await run(sp, {registry: reg}, t);
    const writes = sp.writes();
    assert.equal(writes.filter((c) => c.method === "POST").length, 0, "no task created");
    const upd = writes.find((c) => c.p === "/tasks/t-open");
    assert.ok(upd.body.notes, "notes still kept current");
    assert.equal(upd.body.tagIds, undefined, "tags left alone");
    assert.deepEqual(writes.find((c) => c.p === "/tasks/t-done").body, {isDone: true}, "a done record still closes its task");
    assert.match(out.at(-1), /created 0, .*unregistered 0, held 1, .*errors 0/);
  }
});

test("loadRegistry: a missing binary, a failing one or bad JSON is null; a good answer maps ids and source paths", async (t) => {
  const quiet = () => t.mock.method(console, "log", () => {});
  quiet();
  assert.equal(await m.loadRegistry(path.join(TMP, "missing-work")), null);
  const script = (name, body) => {
    const p = path.join(TMP, name);
    fs.writeFileSync(p, `#!${process.execPath}\n${body}\n`, {mode: 0o755});
    return p;
  };
  assert.equal(await m.loadRegistry(script("fail", "process.exit(3)")), null);
  assert.equal(await m.loadRegistry(script("junk", "console.log('not json')")), null);
  assert.equal(await m.loadRegistry(script("shape", "console.log(JSON.stringify({items: [{id: 1}]}))")), null);
  const argsFile = path.join(TMP, "args.json");
  const ok = script(
    "ok",
    `require("fs").writeFileSync(${JSON.stringify(argsFile)}, JSON.stringify(process.argv.slice(2)));` +
      `console.log(JSON.stringify({schema: 2, items: [{id: "a", state: "active", next_owner: "owner", source_path: "/nowhere/a.md"}]}))`,
  );
  const reg = await m.loadRegistry(ok);
  t.mock.restoreAll();
  assert.equal(reg.byId.get("a").next_owner, "owner");
  assert.equal(reg.byPath.get("/nowhere/a.md").id, "a");
  assert.deepEqual(JSON.parse(fs.readFileSync(argsFile, "utf8")), ["list", "--all", "--json", "--no-sync"]);
});

test("sync reads the registry itself when none is passed (SP_SYNC_WORK unreachable -> nothing created)", async (t) => {
  writeRecord("a.md", "Work state: active");
  const sp = new FakeSP([]);
  const out = await run(sp, {}, t);
  assert.ok(out.some((l) => /registry unreachable/.test(l)));
  assert.equal(sp.writes().length, 0);
  assert.match(out.at(-1), /held 1, /);
});
