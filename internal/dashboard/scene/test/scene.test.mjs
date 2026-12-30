// SPDX-License-Identifier: GPL-3.0-only
// Pure-logic and controller unit tests. Node has no requestAnimationFrame,
// so the render loop stays parked here by design.
import test from 'node:test';
import assert from 'node:assert/strict';
import {
  aggregateTotals, createPulseEngine, createSceneTelemetry, clampDpr, defaultMotionEnabled,
  loadDisplayPreferences, presentationSnapshot,
  parseCssColor, formatSceneReadout, createCircuitScene, PULSE_LIMIT, PEER_DOT_LIMIT,
  describeTarget, targetCatalog, refusalRows, signalRows,
  WORKER_NODE_LIMIT, LEDGER_BLOCK_LIMIT, REFUSAL_BAR_LIMIT,
} from '../src/main.js';

const fakeCanvas = () => ({
  addEventListener() {}, removeEventListener() {}, setPointerCapture() {}, hidden: false,
  style: {}, getBoundingClientRect: () => ({ left: 0, top: 0, width: 640, height: 360 }),
});
const fakeRenderer = () => {
  const calls = { pixelRatio: null, size: null, renders: 0 };
  return {
    calls,
    setPixelRatio(value) { calls.pixelRatio = value; },
    setSize(width, height) { calls.size = { width, height }; },
    render() { calls.renders += 1; },
  };
};

test('aggregateTotals sums lanes and tolerates gaps', () => {
  assert.deepEqual(aggregateTotals({ sha256: { accepted: 3, rejected: 1 }, kawpow: { accepted: 2, rejected: 4 } }), { accepted: 5, rejected: 5 });
  assert.deepEqual(aggregateTotals(null), { accepted: 0, rejected: 0 });
  assert.deepEqual(aggregateTotals({ scrypt: {} }), { accepted: 0, rejected: 0 });
});

test('pulse engine baselines, deltas, re-baselines and clamps', () => {
  const engine = createPulseEngine(10);
  assert.equal(engine.update({ a: { accepted: 5, rejected: 2 } }), null); // first observation is the baseline
  assert.deepEqual(engine.baseline, { accepted: 5, rejected: 2 });
  assert.deepEqual(engine.update({ a: { accepted: 8, rejected: 2 } }), { accepted: 3, rejected: 0 });
  assert.equal(engine.update({ a: { accepted: 8, rejected: 2 } }), null); // unchanged counters pulse nothing
  assert.equal(engine.update({ a: { accepted: 1, rejected: 0 } }), null); // counter decrease re-baselines
  assert.deepEqual(engine.baseline, { accepted: 1, rejected: 0 });
  assert.deepEqual(engine.update({ a: { accepted: 99, rejected: 0 } }), { accepted: 10, rejected: 0 }); // clamped to limit
  assert.equal(createPulseEngine().update({ a: { accepted: 1 } }), null); // default limit is PULSE_LIMIT
});

test('clampDpr caps desktop at 2 and mobile at 1.5', () => {
  assert.equal(clampDpr(3, false), 2);
  assert.equal(clampDpr(3, true), 1.5);
  assert.equal(clampDpr(0.5, false), 1);
  assert.equal(clampDpr(undefined, true), 1);
});

test('reduced motion disables default motion', () => {
  assert.equal(defaultMotionEnabled(true), false);
  assert.equal(defaultMotionEnabled(false), true);
});

test('parseCssColor converts oklch and hex, rejects the rest', () => {
  const bright = parseCssColor('oklch(0.85 0.05 220)');
  const dark = parseCssColor('oklch(0.2 0.05 220)');
  assert.ok(bright && dark);
  assert.ok(bright.r + bright.g + bright.b > dark.r + dark.g + dark.b, 'higher L must be brighter');
  for (const part of [bright, dark]) {
    for (const channel of [part.r, part.g, part.b]) assert.ok(channel >= 0 && channel <= 1);
  }
  assert.deepEqual(parseCssColor('oklch(0.14 0.035 255 / 0.92)'), parseCssColor('oklch(0.14 0.035 255)')); // alpha ignored
  assert.deepEqual(parseCssColor('#ffffff'), { r: 1, g: 1, b: 1 });
  assert.deepEqual(parseCssColor('#000'), { r: 0, g: 0, b: 0 });
  assert.equal(parseCssColor('var(--x)'), null);
  assert.equal(parseCssColor(null), null);
});

test('readout uses real snapshot fields only', () => {
  assert.equal(formatSceneReadout(null), 'Connecting to telemetry…');
  const text = formatSceneReadout({
    frontier: { prime: 1234, region: 5, zone: 2 },
    template_ready: [true, false, true],
    peer_count: 7,
    status: 'mining',
  });
  assert.match(text, /Prime 1,234/);
  assert.match(text, /Region 5/);
  assert.match(text, /Zone 2/);
  assert.match(text, /2\/3 lane templates ready/);
  assert.match(text, /7 peers/);
  assert.match(text, /status mining/);
  assert.match(formatSceneReadout({}), /Frontier awaiting verified evidence/);
  assert.doesNotMatch(formatSceneReadout({ peer_count: 3 }), /peers ·/); // no trailing junk
  assert.equal(formatSceneReadout(null, 'offline'), 'Telemetry offline — no snapshot yet');
  assert.match(formatSceneReadout({ frontier: { prime: 1, region: 1, zone: 1 }, status: 'mining' }, 'offline'), /^Telemetry offline — last snapshot: /);
  assert.match(formatSceneReadout({ frontier: { prime: 1, region: 1, zone: 1 }, status: 'mining' }, 'error'), /^Display error — telemetry received: /);
  const fenced = formatSceneReadout({
    frontier: { prime: 1, region: 1, zone: 1 }, template_ready: [true, true, true],
    peer_count: 0, status: 'mining', issuance_ready: false, local_ready: false, publication_mode: 'off',
  });
  assert.match(fenced, /issuance fenced/);
  assert.match(fenced, /local credit fenced/);
  assert.match(fenced, /publication disabled/);
  assert.doesNotMatch(formatSceneReadout({ issuance_ready: true, local_ready: true, publication_mode: 'pilot' }), /fenced|publication disabled/);
});

test('scene falls back without WebGL and renders with one', () => {
  const broken = createCircuitScene({ canvas: fakeCanvas(), makeRenderer: () => { throw new Error('no webgl'); } });
  assert.equal(broken.ok, false);
  assert.equal(broken.reason, 'webgl-unavailable');

  let renderer;
  const scene = createCircuitScene({ canvas: fakeCanvas(), makeRenderer: () => (renderer = fakeRenderer()), reducedMotion: true });
  assert.equal(scene.ok, true);
  assert.equal(scene.motionEnabled, false); // reduced motion parks idle motion
  scene.renderState(null); // waiting: no throw
  scene.renderState({ template_ready: [true, true, false], peer_count: 40, local_ready: true }); // peer_count clamps to the dot budget
  scene.pulse({ accepted: 2, rejected: 1 });
  scene.pulse(null); // no-op
  scene.applyPalette({ '--accent': 'oklch(0.82 0.14 210)' });
  scene.applyPalette(null);
  scene.resetCamera();
  scene.resize(640, 360, 3, false);
  assert.equal(renderer.calls.pixelRatio, 1.5); // Balanced default
  assert.deepEqual(renderer.calls.size, { width: 640, height: 360 });
  scene.setMotion(true);
  assert.equal(scene.motionEnabled, true);
  assert.equal(typeof scene.setVisible, 'function');
  scene.setVisible(false);
  scene.setVisible(true);
  assert.deepEqual(scene.rendererInfo(), { calls: 0, triangles: 0, geometries: 0, textures: 0 });
  scene.renderState({ template_ready: [true], peer_count: 1, local_ready: true }, { stale: true }); // stale path parks idle motion
  scene.destroy();
});

test('dot and pulse budgets stay inside the perf envelope', () => {
  assert.equal(PEER_DOT_LIMIT, 24);
  assert.equal(PULSE_LIMIT, 24);
});

test('interactive targets expose exact telemetry and useful destinations', () => {
  const data = {
    frontier: { prime: 111, region: 222, zone: 333 },
    template_ready: [true, false, true], peer_count: 37,
    stratum_endpoints: ['127.0.0.1:3333', '', '127.0.0.1:3335'],
    issuance_ready: true, local_ready: true, publication_mode: 'sustained',
    totals: { sha256: { submitted: 12, accepted: 10, rejected: 2, rejected_by_reason: { Authorization_Stale: 2 } } },
    workers: [{ name: 'rig-a', algorithm: 'sha256', connection_status: 'connected', sessions: 1, estimated_hashes_per_second: 1.5e12, shares: { submitted: 12, accepted: 10, rejected: 2 } }],
    publication: { SHA_BCH: { ordinary_qualified: 12, publication_attempts: 10, local_gossip_accepted: 9, publication_withheld: 1 } },
    activity: [{ time: '2026-01-01T00:00:00Z', worker: 'rig-a', algorithm: 'SHA_BCH', outcome: 'published', workshare: `0x${'a'.repeat(64)}`, proof: `0x${'b'.repeat(64)}` }],
    history: [{ unix: 1, accepted: 10, rejected: 2, rss_bytes: 104857600, hashrate: [1.5e12, 0, 0] }],
  };
  assert.equal(describeTarget(data, { kind: 'frontier', index: 1 }).details[0].value, '222');
  assert.equal(describeTarget(data, { kind: 'peers' }).details[0].value, '37');
  assert.equal(describeTarget(data, { kind: 'lane', index: 0 }).title, 'SHA-BCH lane');
  assert.equal(describeTarget(data, { kind: 'worker', index: 0 }).details[2].value, '1.5 TH/s');
  assert.equal(describeTarget(data, { kind: 'publication', index: 0 }).section, 'publication-panel');
  assert.equal(describeTarget(data, { kind: 'ledger', index: 0 }).query, data.activity[0].workshare);
  assert.equal(describeTarget(data, { kind: 'refusal', index: 0 }).details[0].value, '2');
  assert.equal(signalRows(data).length, 5);
  assert.equal(refusalRows(data.totals)[0].reason, 'Authorization_Stale');
  assert.equal(describeTarget(data, { kind: 'worker', index: 4 }).title, 'Fleet empty');
});

test('catalog and object pools remain bounded at maximum retained input', () => {
  const data = {
    workers: Array.from({ length: 40 }, (_, index) => ({ name: `worker-${index}`, algorithm: 'scrypt', connection_status: 'connected', shares: {} })),
    activity: Array.from({ length: 40 }, (_, index) => ({ worker: `worker-${index}`, algorithm: 'Scrypt' })),
    totals: { scrypt: { rejected_by_reason: Object.fromEntries(Array.from({ length: 12 }, (_, index) => [`reason_${index}`, index + 1])) } },
  };
  const catalog = targetCatalog(data);
  assert.equal(catalog.filter(target => target.kind === 'worker').length, WORKER_NODE_LIMIT);
  assert.equal(catalog.filter(target => target.kind === 'ledger').length, LEDGER_BLOCK_LIMIT);
  assert.equal(catalog.filter(target => target.kind === 'refusal' && target.index >= 0).length, REFUSAL_BAR_LIMIT);
  const scene = createCircuitScene({ canvas: fakeCanvas(), makeRenderer: fakeRenderer, reducedMotion: true });
  scene.renderState(data);
  // The hierarchy has three shell targets, two decks and the outer track.
  // Signals, rejection reasons and ledger rows are contextual details.
  assert.equal(scene.metrics().interactiveCount, 6 + 1 + 3 + 3 + WORKER_NODE_LIMIT);
  scene.destroy();
});

test('Escape clears both the selected object and inspector target', () => {
  const handlers = {};
  const canvas = {
    ...fakeCanvas(),
    addEventListener(type, handler) { handlers[type] = handler; },
  };
  let selected = null;
  const scene = createCircuitScene({
    canvas, makeRenderer: fakeRenderer, reducedMotion: true,
    onSelect(target) { selected = target; },
  });
  scene.select({ kind: 'frontier', index: 1 });
  assert.deepEqual(selected, { kind: 'frontier', index: 1 });
  handlers.keydown({ key: 'Escape', preventDefault() {} });
  assert.equal(selected, null);
  scene.destroy();
});

test('pause and reduced motion suppress aggregate pulse animation', () => {
  const reduced = createCircuitScene({ canvas: fakeCanvas(), makeRenderer: fakeRenderer, reducedMotion: true });
  reduced.pulse({ accepted: 4, rejected: 2 });
  assert.equal(reduced.metrics().pulses, 0);
  reduced.setMotion(true);
  reduced.pulse({ accepted: 4, rejected: 2 });
  assert.equal(reduced.metrics().pulses, 2);
  reduced.setMotion(false);
  assert.equal(reduced.metrics().pulses, 0);
  reduced.resize(390, 540, 3, true);
  assert.equal(reduced.metrics().pixelRatio, 1.25);
  assert.equal(reduced.metrics().frameCap, 30);
  reduced.destroy();
});

test('handoffs and counter deltas ignore initial records, reconnects and resets', () => {
  const update = createSceneTelemetry();
  const record = (workshare, outcome = 'published') => ({ algorithm: 'SHA_BCH', outcome, workshare });
  const send = (uptime, accepted, activity, state = 'online', pid = 4) =>
    update({ state, data: { process_id: pid, uptime_seconds: uptime, totals: { sha256: { accepted, rejected: 1 } }, activity } });
  assert.deepEqual(send(5, 10, [record('old')]), { delta: null, handoffs: [] });
  assert.deepEqual(send(10, 12, [record('new'), record('old'), record('ignored', 'withheld')]),
    { delta: { accepted: 2, rejected: 0 }, handoffs: [0], acceptedByLane: [{index: 0, increase: 2}] });
  assert.deepEqual(send(15, 12, [record('new')]), { delta: null, handoffs: [] });
  assert.deepEqual(send(15, 12, [record('new')], 'offline'), {});
  assert.deepEqual(send(25, 16, [record('offline')]), { delta: null, handoffs: [] });
  assert.deepEqual(send(1, 2, [record('restart')], 'online', 5), { delta: null, handoffs: [] });
});

test('quality presets, suspended scheduling and disposal are explicit', () => {
  let disposed = 0;
  const instance = fakeRenderer();
  instance.dispose = () => { disposed++; };
  const scene = createCircuitScene({ canvas: fakeCanvas(), makeRenderer: () => instance });
  scene.resize(390, 540, 3, true);
  scene.setQuality('low');
  assert.equal(scene.metrics().frameCap, 20);
  assert.equal(scene.metrics().pixelRatio, 1);
  assert.equal(scene.metrics().atmosphere, 0);
  scene.setQuality('balanced');
  assert.equal(scene.metrics().atmosphere, 62);
  scene.setQuality('high');
  assert.equal(scene.metrics().atmosphere, 150);
  assert.equal(scene.metrics().frameCap, 45);
  assert.equal(scene.metrics().pixelRatio, 1.5);
  scene.setVisible(false);
  scene.renderState({peer_count: 23});
  scene.handoff([0]);
  assert.equal(scene.metrics().scheduled, false);
  assert.equal(scene.metrics().handoffs, 0);
  scene.destroy();
  scene.destroy();
  assert.equal(disposed, 1);
  assert.equal(scene.metrics().disposed, true);
});

test('the frontier only illuminates on forward observations from the same live process', () => {
  const scene = createCircuitScene({ canvas: fakeCanvas(), makeRenderer: fakeRenderer });
  const observe = (phase, zone, uptime, process = 1, stale = false) => {
    scene.renderState({
      status: phase, issuance_ready: phase === 'ready',
      process_id: process, uptime_seconds: uptime,
      frontier: { prime: 50, region: 500, zone },
    }, { stale });
  };
  observe('startup', 100, 5);
  assert.equal(scene.metrics().phase, 'startup');
  assert.equal(scene.metrics().frontierPulse, false);
  observe('fresh_bootstrap', 100, 10);
  assert.equal(scene.metrics().phase, 'recovery');
  observe('frontier_verification', 100, 15);
  assert.equal(scene.metrics().phase, 'verification');
  observe('ready', 101, 20);
  assert.equal(scene.metrics().phase, 'mining');
  assert.equal(scene.metrics().frontierPulse, true);
  observe('ready', 101, 20, 1, true);
  assert.equal(scene.metrics().phase, 'offline');
  assert.equal(scene.metrics().frontierPulse, false);
  observe('ready', 110, 25);
  assert.equal(scene.metrics().frontierPulse, false);
  observe('ready', 112, 5, 2);
  assert.equal(scene.metrics().frontierPulse, false);
  scene.setMotion(false);
  observe('ready', 113, 10, 2);
  assert.equal(scene.metrics().frontierPulse, false);
  scene.destroy();
});

test('per-lane packets need a positive accepted delta and stop under reduced motion', () => {
  const scene = createCircuitScene({ canvas: fakeCanvas(), makeRenderer: fakeRenderer });
  scene.pulse({accepted: 0, rejected: 3});
  assert.equal(scene.metrics().sharePackets, 0);
  scene.pulse({accepted: 2, rejected: 0},[{index: 1, increase: 2}]);
  assert.equal(scene.metrics().sharePackets, 1);
  scene.setVisible(false);
  assert.equal(scene.metrics().sharePackets, 0);
  scene.setVisible(true);
  scene.playIntro();
  assert.equal(scene.metrics().intro, true);
  scene.setMotion(false);
  assert.equal(scene.metrics().intro, false);
  scene.playIntro();
  assert.equal(scene.metrics().intro, false);
  scene.destroy();
});

test('streaming presentation removes identifying fields without mutating telemetry', () => {
  const data = {
    stratum_endpoints: ['192.0.2.5:3334'],
    workers: [{ name: 'Private alias', payout_address: 'private payout', payout_ledger: 'Qi', estimated_hashes_per_second: 123, difficulty: 456, last_accepted: 'a timestamp' }],
    historical_workers: [{ name: 'Private previous alias' }],
    activity: [{ worker: 'Private alias', workshare: 'workshare hash', proof: 'proof hash', time: 'a timestamp', outcome: 'published' }],
  };
  const view = presentationSnapshot(data, true);
  assert.equal(view.workers[0].name, 'Worker 1');
  assert.equal(view.activity[0].outcome, 'published');
  assert.doesNotMatch(JSON.stringify(view), /192\.0\.2\.5|Private|private payout|workshare hash|proof hash|a timestamp/);
  assert.equal(data.workers[0].name, 'Private alias');
  assert.equal(presentationSnapshot(data, false), data);
  assert.equal(describeTarget(view, { kind: 'ledger', index: 0 }).details.some(detail => detail.copy), false);
});

test('display preferences validate persisted values and tolerate unavailable storage', () => {
  const valid = loadDisplayPreferences({getItem: () => '{"privacy":true,"quality":"high","speed":1.5,"motion":false,"expanded":false}'});
  assert.deepEqual([valid.privacy, valid.quality, valid.speed, valid.motion, valid.expanded], [true, 'high', 1.5, false, false]);
  const invalid = loadDisplayPreferences({getItem: () => '{"privacy":"false","quality":"ultra","speed":50}'});
  assert.deepEqual([invalid.privacy, invalid.quality, invalid.speed], [false, 'balanced', 1]);
  assert.deepEqual(loadDisplayPreferences({getItem() { throw new Error('storage denied'); }}), loadDisplayPreferences());
});
