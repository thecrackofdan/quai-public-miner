// SPDX-License-Identifier: GPL-3.0-only
// Loads the real web/app.js against a minimal DOM shim and exercises the
// window.QuaiDashboard.subscribe adapter: replay on register, publication
// after latestData updates, subscriber fault containment, unsubscribe.
import test from 'node:test';
import assert from 'node:assert/strict';

const makeEl = tag => ({
  tag,
  children: [],
  dataset: {},
  style: { setProperty() {} },
  classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
  textContent: '',
  hidden: false,
  disabled: false,
  value: '',
  hash: '',
  clientWidth: 640,
  clientHeight: 160,
  listeners: {},
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); },
  removeEventListener() {},
  setAttribute(key, value) { this.dataset[key] = value; },
  removeAttribute(key) { delete this.dataset[key]; },
  append(child) { this.children.push(child); },
  appendChild(child) { this.children.push(child); },
  replaceChildren() { this.children = []; },
  querySelector() { return makeEl('div'); },
  querySelectorAll() { return []; },
  getBoundingClientRect() { return { width: 640, height: 360, top: 0, left: 0 }; },
  getContext() {
    return new Proxy({}, {
      get: (target, prop) => (prop in target ? target[prop] : () => ({ addColorStop() {} })),
      set: (target, prop, value) => { target[prop] = value; return true; },
    });
  },
});

const elements = new Map();
const getEl = id => {
  if (!elements.has(id)) elements.set(id, makeEl('div'));
  return elements.get(id);
};

const snapshot = value => ({
  status: value,
  peer_count: 4,
  frontier: { prime: 1, region: 1, zone: 1 },
  template_ready: [true, true, true],
  totals: { sha256: { submitted: 0, accepted: 0, rejected: 0, rejected_by_reason: {} } },
  workers: [],
  history: [],
});
let current = snapshot('mining');

globalThis.window = globalThis;
globalThis.document = {
  documentElement: makeEl('html'),
  body: makeEl('body'),
  getElementById: getEl,
  createElement: makeEl,
  querySelector: () => makeEl('meta'),
  querySelectorAll: () => [],
};
globalThis.getComputedStyle = () => ({ getPropertyValue: () => 'oklch(0.6 0.05 220)' });
globalThis.addEventListener = () => {};
globalThis.setInterval = () => 0; // clock/refresh timers must not keep the loop alive
globalThis.setTimeout = () => 0;
globalThis.AbortSignal = { timeout: () => undefined };
globalThis.fetch = () => Promise.resolve({ ok: true, json: () => Promise.resolve(current) });

const flush = () => new Promise(resolve => setImmediate(resolve));

test('QuaiDashboard replays, publishes, contains faults and unsubscribes', async () => {
  await import('../../web/app.js');
  await flush();

  assert.equal(typeof globalThis.QuaiDashboard?.subscribe, 'function');

  const events = [];
  const unsubscribe = globalThis.QuaiDashboard.subscribe(payload => events.push(payload));

  // Replay: the latest snapshot arrives synchronously on register.
  assert.equal(events.length, 1);
  assert.equal(events[0].state, 'online');
  assert.equal(events[0].data, current);
  assert.equal(typeof events[0].receivedAt, 'number');

  // Registering another consumer replays only to that consumer.
  const other = [];
  globalThis.QuaiDashboard.subscribe(payload => other.push(payload));
  assert.equal(events.length, 1, 'existing subscriber did not receive a duplicate replay');
  assert.equal(other.length, 1);

  // A throwing subscriber never breaks the refresh cycle.
  globalThis.QuaiDashboard.subscribe(() => { throw new Error('bad subscriber'); });
  current = { ...snapshot('mining'), peer_count: 9 };
  getEl('refresh-button').listeners.click[0]();
  await flush();

  const updates = events.filter(event => event.data.peer_count === 9);
  assert.ok(updates.length >= 1, 'updated snapshot published after refresh');
  assert.equal(updates[0].state, 'online');
  assert.ok(updates[0].receivedAt >= events[0].receivedAt);

  // Unsubscribe stops further events.
  unsubscribe();
  const before = events.length;
  current = { ...snapshot('mining'), peer_count: 11 };
  getEl('refresh-button').listeners.click[0]();
  await flush();
  assert.equal(events.length, before, 'unsubscribed listener receives nothing');
});