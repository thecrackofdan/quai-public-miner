// SPDX-License-Identifier: GPL-3.0-only
// Bundled as a classic same-origin script after the shared telemetry adapter.
import { createSceneTelemetry, describeTarget, targetCatalog, connectedWorkers, LANES } from './model.js';
import { createCircuitScene } from './scene.js';

export * from './model.js';
export { createCircuitScene, clampDpr, defaultMotionEnabled, parseCssColor } from './scene.js';

const paletteNames = ['--accent', '--line-strong', '--muted', '--mint', '--warn', '--subtle', '--series-sha', '--series-scrypt', '--series-kawpow'];
const pressed = (element, on) => element.setAttribute('aria-pressed', String(on));
const fromButton = element => ({ kind: element.dataset.sceneKind, index: Number(element.dataset.sceneIndex) });
const element = (tag, text, parent) => {
  const node = document.createElement(tag);
  node.textContent = text;
  parent.append(node);
  return node;
};

export function initDashboardScene(root, subscribe) {
  const find = id => document.getElementById(id);
  const canvas = find('scene-canvas');
  const frame = find('scene-frame');
  const readout = find('scene-readout');
  const inspector = find('scene-inspector');
  const inspectorTitle = find('scene-inspector-title');
  const inspectorDetails = find('scene-inspector-details');
  const relatedRoot = find('scene-related');
  const dismiss = find('scene-dismiss');
  const browser = find('scene-targets');
  const objects = find('scene-objects');
  const mode = find('scene-mode');
  const motion = find('scene-motion');
  const rotate = find('scene-rotate');
  const reset = find('scene-reset');
  const quality = find('scene-quality');
  const expand = find('scene-expand');
  const staticTargets = [...document.querySelectorAll('[data-scene-kind]')];
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)');
  const style = getComputedStyle(document.documentElement);
  const palette = Object.fromEntries(paletteNames.map(name => [name, style.getPropertyValue(name).trim()]));
  const stops = [];
  const listen = (target, name, listener) => {
    if (!target?.addEventListener) return;
    target.addEventListener(name, listener);
    stops.push(() => target.removeEventListener(name, listener));
  };
  let target = null;
  let returnFocus = null;
  let data = null;
  let state = 'waiting';
  let receivedAt = null;
  let visible = true;
  let flat = false;
  let unavailable = false;
  let motionAllowed = !reduced.matches;
  let rotation = false;
  let destroyed = false;
  let browserOpen = false;
  let browserSignature = '';
  let relatedSignature = '';
  let detailSignature = '';
  const nextTelemetry = createSceneTelemetry();

  const scene = createCircuitScene({ canvas, palette, reducedMotion: reduced.matches, onSelect: setTarget });
  const sceneReady = scene.ok;

  function syncVisibility() {
    if (sceneReady && !unavailable) scene.setVisible(!flat && visible && document.visibilityState !== 'hidden');
  }

  function resize() {
    if (!sceneReady || unavailable || flat) return;
    const rect = frame.getBoundingClientRect();
    scene.resize(rect.width, rect.height, window.devicePixelRatio, window.matchMedia('(max-width: 740px)').matches);
  }

  function showBrowser(open) {
    browserOpen = open;
    browser.hidden = !(open || flat);
    objects.setAttribute('aria-expanded', String(!browser.hidden));
    if (!browser.hidden) renderBrowser();
  }

  function applyMode(enable2D, lost = false) {
    unavailable = unavailable || lost;
    flat = enable2D || unavailable;
    canvas.hidden = flat;
    frame.classList.toggle('scene-flat', flat);
    mode.textContent = flat ? '3D view' : '2D view';
    mode.hidden = unavailable;
    for (const control of [motion, rotate, reset, quality.parentElement]) control.hidden = flat;
    expand.hidden = !root.requestFullscreen;
    objects.hidden = flat;
    showBrowser(browserOpen);
    syncVisibility();
    resize();
  }

  function applyMotion() {
    if (sceneReady && !unavailable) {
      scene.setMotion(motionAllowed);
      scene.setRotation(rotation && motionAllowed);
    }
    pressed(motion, motionAllowed);
    pressed(rotate, rotation && motionAllowed);
    rotate.disabled = !motionAllowed;
  }

  function addTarget(parent, item) {
    const button = element('button', item.label, parent);
    button.type = 'button';
    button.dataset.sceneKind = item.kind;
    button.dataset.sceneIndex = item.index;
  }

  function browserTargets() {
    const targets = targetCatalog(data).filter(item => item.kind !== 'worker');
    return targets.concat(connectedWorkers(data).map(({ worker, index }) => ({
      kind: 'worker', index, label: `${worker.name || 'Default worker'} · ${LANES.find(lane => lane.stats === worker.algorithm)?.name || worker.algorithm}`,
    })));
  }

  function renderBrowser() {
    const targets = browserTargets();
    const signature = JSON.stringify(targets);
    if (signature === browserSignature) return;
    browserSignature = signature;
    const focused = browser.contains(document.activeElement) ? fromButton(document.activeElement) : null;
    browser.replaceChildren();
    for (const item of targets) addTarget(browser, item);
    if (focused) browser.querySelector(`[data-scene-kind="${focused.kind}"][data-scene-index="${focused.index}"]`)?.focus();
  }

  function renderInspector() {
    inspector.hidden = !target;
    staticTargets.forEach(button => {
      const own = fromButton(button);
      pressed(button, target?.kind === own.kind && target.index === own.index);
    });
    if (!target) return;

    const description = describeTarget(data, target, state);
    inspectorTitle.textContent = description.title;
    const signature = JSON.stringify(description.details);
    if (signature !== detailSignature) {
      detailSignature = signature;
      inspectorDetails.replaceChildren();
      for (const field of description.details) {
        const wrapper = element('div', '', inspectorDetails);
        element('dt', field.label, wrapper);
        element('dd', field.value, wrapper);
      }
    }
    const related = target.kind === 'lane' ? [
      { kind: 'publication', index: target.index, label: 'Inspect recorded handoffs' },
      ...connectedWorkers(data).filter(({ worker }) => worker.algorithm === LANES[target.index]?.stats)
        .map(({ worker, index }) => ({ kind: 'worker', index, label: worker.name || 'Default worker' })),
    ] : target.kind === 'publication' ? targetCatalog(data).filter(item => item.kind === 'ledger' && data?.activity?.[item.index]?.algorithm === LANES[target.index]?.wire)
      : [];
    const nextRelatedSignature = JSON.stringify(related);
    if (nextRelatedSignature !== relatedSignature) {
      relatedSignature = nextRelatedSignature;
      relatedRoot.replaceChildren();
      for (const item of related) addTarget(relatedRoot, item);
    }
  }

  function setTarget(next) {
    target = next;
    renderInspector();
  }

  function select(next, trigger = null) {
    if (trigger && !inspector.contains(trigger)) returnFocus = trigger;
    if (sceneReady && !unavailable && !flat) scene.select(next);
    else setTarget(next);
  }

  function clearSelection(restoreFocus = false) {
    select(null);
    if (restoreFocus && returnFocus?.isConnected) returnFocus.focus();
  }

  function targetClick(event) {
    const button = event.target.closest('button[data-scene-kind]');
    if (!button) return;
    select(fromButton(button), button);
    if (browser.contains(button)) showBrowser(false);
    dismiss.focus({ preventScroll: true });
  }

  staticTargets.forEach(button => listen(button, 'click', targetClick));
  listen(browser, 'click', targetClick);
  listen(relatedRoot, 'click', targetClick);
  listen(dismiss, 'click', () => clearSelection(true));
  listen(objects, 'click', () => showBrowser(!browserOpen));
  listen(mode, 'click', () => applyMode(!flat));
  listen(motion, 'click', () => { motionAllowed = !motionAllowed; applyMotion(); });
  listen(rotate, 'click', () => { rotation = !rotation; applyMotion(); });
  listen(reset, 'click', () => { clearSelection(); scene.resetCamera(); });
  listen(quality, 'change', () => { scene.setQuality(quality.value); resize(); });
  listen(reduced, 'change', event => { motionAllowed = !event.matches; applyMotion(); });
  listen(window, 'resize', resize);
  listen(document, 'visibilitychange', syncVisibility);
  listen(canvas, 'webglcontextlost', event => { event.preventDefault(); scene.destroy(); applyMode(true, true); });
  listen(document, 'keydown', event => {
    if (event.key !== 'Escape' || event.target === canvas) return;
    if (target) clearSelection(true);
    else if (!flat && browserOpen) { showBrowser(false); objects.focus(); }
  });
  listen(expand, 'click', async () => {
    try {
      if (document.fullscreenElement) await document.exitFullscreen();
      else await root.requestFullscreen();
    } catch {
      expand.disabled = true;
      expand.title = 'Full screen unavailable';
    }
  });
  listen(document, 'fullscreenchange', () => {
    const full = document.fullscreenElement === root;
    pressed(expand, full);
    expand.title = full ? 'Exit full screen' : 'Full screen';
    resize();
  });

  function update(payload) {
    const previousData = data;
    const previousState = state;
    data = payload?.data || null;
    state = payload?.state || 'waiting';
    receivedAt = payload?.receivedAt;
    const stale = state !== 'online' || ['shutdown', 'shutting_down'].includes(data?.status);
    const status = document.getElementById('mining-status').textContent;
    readout.textContent = stale
      ? `${status}${data && receivedAt ? ' · Last sample ' + new Date(receivedAt).toLocaleTimeString() : ''}`
      : 'Live telemetry · Share decisions and local handoffs';
    if (target && previousData && data) {
      const old = target.kind === 'worker' ? previousData.workers?.[target.index] : target.kind === 'ledger' ? previousData.activity?.[target.index] : null;
      if (old) {
        const next = target.kind === 'worker'
          ? data.workers?.findIndex(worker => worker.name === old.name && worker.algorithm === old.algorithm && worker.payout_address === old.payout_address)
          : data.activity?.findIndex(row => row.workshare === old.workshare && row.proof === old.proof);
        if (next !== target.index) select(next >= 0 ? { ...target, index: next } : null);
      }
    }
    const changes = nextTelemetry(payload);
    if (sceneReady && !unavailable && (previousData !== data || state !== previousState)) {
      scene.renderState(data, { stale });
      scene.pulse(changes.delta);
      scene.handoff(changes.handoffs);
    }
    if (!browser.hidden) renderBrowser();
    renderInspector();
  }

  const unsubscribe = subscribe?.(update);
  if (!subscribe) update(null);
  const sizeObserver = typeof ResizeObserver === 'function' ? new ResizeObserver(resize) : null;
  sizeObserver?.observe(frame);
  const intersection = typeof IntersectionObserver === 'function' ? new IntersectionObserver(entries => {
    visible = entries.some(entry => entry.isIntersecting);
    syncVisibility();
  }) : null;
  intersection?.observe(frame);

  function destroy() {
    if (destroyed) return;
    destroyed = true;
    unsubscribe?.();
    sizeObserver?.disconnect();
    intersection?.disconnect();
    stops.splice(0).forEach(stop => stop());
    browser.replaceChildren();
    relatedRoot.replaceChildren();
    scene.destroy?.();
  }
  listen(window, 'pagehide', event => { if (!event.persisted) destroy(); });
  applyMode(!sceneReady, !sceneReady);
  applyMotion();
  return { scene, destroy };
}

if (typeof document !== 'undefined') {
  const root = document.getElementById('circuit-scene');
  if (root) window.QuaiDashboardScene = initDashboardScene(root, window.QuaiDashboard?.subscribe);
}
