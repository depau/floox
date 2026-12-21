// The screen wake lock against a fake browser. Run: node --test test/web/*.test.mjs
import assert from "node:assert/strict";
import { test } from "node:test";
import { stayAwake } from "../../internal/web/static/pair-usb-awake.js";

const settle = () => new Promise((resolve) => setImmediate(resolve));

class Page extends EventTarget {
  visibilityState = "visible";

  turn(state) {
    this.visibilityState = state;
    this.dispatchEvent(new Event("visibilitychange"));
  }
}

function browser() {
  const locks = [];
  const request = async (type) => {
    assert.equal(type, "screen");
    const lock = { released: false, release: async () => void (lock.released = true) };
    locks.push(lock);
    return lock;
  };
  return { locks, wakeLock: { request } };
}

test("the screen stays on until the work ends", async () => {
  const { locks, wakeLock } = browser();
  const page = new Page();
  const work = Promise.withResolvers();
  const done = stayAwake(() => work.promise, { wakeLock }, page);
  await settle();
  assert.deepEqual(locks.map((lock) => lock.released), [false]);
  work.resolve("paired");
  assert.equal(await done, "paired");
  await settle();
  assert.deepEqual(locks.map((lock) => lock.released), [true]);
  page.turn("visible");
  assert.equal(locks.length, 1);
});

test("the lock is requested again when the page is back", async () => {
  const { locks, wakeLock } = browser();
  const page = new Page();
  const work = Promise.withResolvers();
  const done = stayAwake(() => work.promise, { wakeLock }, page);
  page.turn("hidden");
  assert.equal(locks.length, 1);
  page.turn("visible");
  assert.equal(locks.length, 2);
  work.resolve();
  await done;
  await settle();
  assert.ok(locks.every((lock) => lock.released));
});

test("failed work releases the lock and keeps its error", async () => {
  const { locks, wakeLock } = browser();
  await assert.rejects(stayAwake(() => Promise.reject(new Error("unplugged")), { wakeLock }, new Page()), /unplugged/);
  await settle();
  assert.deepEqual(locks.map((lock) => lock.released), [true]);
});

test("a lock granted after the work ends is released", async () => {
  const grant = Promise.withResolvers();
  let released = false;
  await stayAwake(async () => {}, { wakeLock: { request: () => grant.promise } }, new Page());
  grant.resolve({ release: async () => void (released = true) });
  await settle();
  assert.ok(released);
});

test("work runs without a wake lock", async () => {
  const refused = { request: () => Promise.reject(new Error("NotAllowedError")) };
  for (const wakeLock of [undefined, refused]) {
    assert.equal(await stayAwake(async () => "paired", { wakeLock }, new Page()), "paired");
  }
});
