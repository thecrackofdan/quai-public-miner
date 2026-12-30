// SPDX-License-Identifier: GPL-3.0-only
// Bundled as a classic same-origin script after the shared telemetry adapter.
import { createSceneTelemetry, describeTarget, targetCatalog, connectedWorkers, formatRate, presentationSnapshot, LANES } from './model.js';
import { createCircuitScene } from './scene.js';

export * from './model.js';
export { createCircuitScene, clampDpr, defaultMotionEnabled, parseCssColor } from './scene.js';

const paletteNames = ['--accent', '--line-strong', '--muted', '--mint', '--warn', '--subtle', '--series-sha', '--series-scrypt', '--series-kawpow'];
const preferenceKey = 'quai-dashboard-display-v1';
const profiles = ['low','balanced','high'];
const speeds = [.5,1,1.5,2];

export function loadDisplayPreferences(storage) {
  let values;
  try { values=JSON.parse(storage?.getItem(preferenceKey)) || {}; } catch { values={}; }
  return {
    quality: profiles.includes(values.quality) ? values.quality : 'balanced',
    speed: speeds.includes(values.speed) ? values.speed : 1,
    privacy: values.privacy === true,
    labels: values.labels === true,
    motion: values.motion !== false,
    rotate: values.rotate === true,
    flat: values.flat === true,
    expanded: values.expanded !== false,
  };
}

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
  const navigation = find('scene-navigation');
  const copyFeedback = find('scene-copy-feedback');
  const privacyToggle = find('scene-privacy');
  const privacyIndicator = find('privacy-indicator');
  const speed = find('showcase-speed');
  let storage;
  try { storage=window.localStorage; } catch {}
  const preferences=loadDisplayPreferences(storage);
  const save = () => { try { storage?.setItem(preferenceKey,JSON.stringify(preferences)); } catch {} };
  const applyPrivacy = () => {
    pressed(privacyToggle,preferences.privacy);
    privacyIndicator.hidden=!preferences.privacy;
  };
  let viewData = null;
  let copyEpoch = 0;
  navigation.open=preferences.expanded;
  speed.value=String(preferences.speed);
  const dismiss = find('scene-dismiss');
  const browser = find('scene-targets');
  const objects = find('scene-objects');
  const mode = find('scene-mode');
  const motion = find('scene-motion');
  const rotate = find('scene-rotate');
  const reset = find('scene-reset');
  const quality = find('scene-quality');
  const expand = find('scene-expand');
  const display = find('scene-display');
  const labelLayer = find('worker-label-layer');
  const labelToggle = find('scene-labels');
  const intro = find('scene-intro');
  const showcaseButton = find('scene-showcase');
  const exitShowcase = find('showcase-exit');
  const labels = new Map();
  let labelPreference = preferences.labels;
  let showcasing = false;
  let pendingSelection = null;
  const staticTargets = [...document.querySelectorAll('[data-scene-kind]')];
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)');
  const style = getComputedStyle(document.documentElement);
  const palette = Object.fromEntries(paletteNames.map(name => [name, style.getPropertyValue(name).trim()]));
  const stops = [];
  const listen = (target, name, listener, options) => {
    if (!target?.addEventListener) return;
    target.addEventListener(name, listener, options);
    stops.push(() => target.removeEventListener(name, listener, options));
  };
  let target = null;
  let returnFocus = null;
  let data = null;
  let state = 'waiting';
  let receivedAt = null;
  let visible = true;
  let flat = false;
  let unavailable = false;
  let motionAllowed = !reduced.matches && preferences.motion;
  let rotation = preferences.rotate;
  quality.value=preferences.quality;
  applyPrivacy();
  let destroyed = false;
  let browserOpen = false;
  let browserSignature = '';
  let relatedSignature = '';
  let detailSignature = '';
  const nextTelemetry = createSceneTelemetry();

  const scene = createCircuitScene({
    canvas,palette,reducedMotion:reduced.matches,initialQuality:preferences.quality,onSelect:setTarget,onProject:displayLabels,
  });
  const sceneReady = scene.ok;

  function displayLabels(anchors) {
    // Keep labels pointer-transparent. Canvas targets and the object browser
    // provide the same data through keyboard and screen-reader controls.
    const occupied = [];
    const shown = new Set();
    const narrow = window.innerWidth < 740;
    const bounds = canvas.getBoundingClientRect();
    const panel = inspector.hidden ? null : inspector.getBoundingClientRect();
    const ordered = anchors.sort((a,b) => (b.index===target?.index && target?.kind==='worker')
      - (a.index===target?.index && target?.kind==='worker') || a.depth-b.depth);
    for (const anchor of ordered) {
      if (occupied.length >= (narrow ? 4 : 8)) break;
      if (anchor.x < 64 || anchor.x > canvas.clientWidth-64 || anchor.y < 90 || anchor.y > canvas.clientHeight-135) continue;
      if (panel && bounds.left+anchor.x+62 > panel.left && bounds.left+anchor.x-62 < panel.right
        && bounds.top+anchor.y > panel.top && bounds.top+anchor.y-46 < panel.bottom) continue;
      if (occupied.some(([x,y])=>Math.abs(x-anchor.x)<130 && Math.abs(y-anchor.y)<47)) continue;
      occupied.push([anchor.x,anchor.y]);
      shown.add(anchor.index);
      let label=labels.get(anchor.index);
      if (!label) {
        const card=element('div','',labelLayer);
        card.className='worker-label';
        label={card,name:element('strong','',card),rate:element('span','',card),readiness:element('span','',card)};
        labels.set(anchor.index,label);
      }
      label.card.dataset.lane=LANES[anchor.lane].color;
      const worker=viewData?.workers?.[anchor.index];
      if (!worker) continue;
      const name=worker.name || 'Default worker';
      const readiness=anchor.stale ? 'Stale' : anchor.ready ? 'Lane ready' : 'Lane waiting';
      const rate=preferences.privacy ? 'Rate hidden' : formatRate(worker.estimated_hashes_per_second);
      if (label.name.textContent !== name) label.name.textContent=name;
      if (label.rate.textContent !== rate) label.rate.textContent=rate;
      if (label.readiness.textContent !== readiness) label.readiness.textContent=readiness;
      label.card.style.transform=`translate(${Math.round(anchor.x)}px,${Math.round(anchor.y)}px) translate(-50%,-100%)`;
      label.card.hidden=false;
    }
    for (const [index,label] of labels) {
      if (!shown.has(index)) {
        label.card.remove();
        labels.delete(index);
      }
    }
  }

  function applyLabels() {
    const enabled=labelPreference && !flat && !unavailable && !showcasing;
    labelLayer.hidden=!enabled;
    pressed(labelToggle,labelPreference);
    scene.setWorkerLabels?.(enabled);
  }

  function setShowcase(enabled) {
    showcasing=enabled && !flat && !unavailable;
    document.body.classList.toggle('showcase-active',showcasing);
    root.classList.toggle('scene-showcase',showcasing);
    exitShowcase.hidden=!showcasing;
    scene.setShowcase?.(showcasing);
    if (showcasing) {
      document.querySelector('.scene-controls').inert=true;
      document.querySelector('.hierarchy').inert=true;
      document.querySelector('.lanes').inert=true;
      display.open=false;
      showBrowser(false);
      clearSelection();
      exitShowcase.focus({preventScroll:true});
    } else {
      document.querySelector('.scene-controls').inert=false;
      document.querySelector('.hierarchy').inert=false;
      document.querySelector('.lanes').inert=false;
    }
    applyLabels();
    resize();
  }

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
    if (flat && showcasing) setShowcase(false);
    canvas.hidden = flat;
    frame.classList.toggle('scene-flat', flat);
    mode.textContent = flat ? '3D view' : '2D view';
    mode.hidden = unavailable;
    for (const control of [motion, rotate, reset, quality.parentElement]) control.hidden = flat;
    expand.hidden = !root.requestFullscreen;
    objects.hidden = flat;
    display.hidden = false;
    labelToggle.disabled=flat;
    speed.disabled=flat;
    showcaseButton.disabled=flat;
    intro.disabled=flat || !motionAllowed;
    applyLabels();
    showBrowser(browserOpen);
    syncVisibility();
    resize();
    if (!flat && target) scene.select(target);
  }

  function applyMotion() {
    if (sceneReady && !unavailable) {
      scene.setMotion(motionAllowed);
      scene.setRotation(rotation && motionAllowed);
    }
    pressed(motion, motionAllowed);
    pressed(rotate, rotation && motionAllowed);
    rotate.disabled = !motionAllowed;
    motion.disabled = reduced.matches;
    intro.disabled = flat || !motionAllowed;
  }

  function addTarget(parent, item) {
    const button = element('button', item.label, parent);
    button.type = 'button';
    button.dataset.sceneKind = item.kind;
    button.dataset.sceneIndex = item.index;
  }

  function browserTargets() {
    const targets = targetCatalog(viewData).filter(item => item.kind !== 'worker');
    return targets.concat(connectedWorkers(viewData).map(({ worker, index }) => ({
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

    const description = describeTarget(viewData, target, state);
    inspectorTitle.textContent = description.title;
    const signature = JSON.stringify(description.details);
    if (signature !== detailSignature) {
      detailSignature = signature;
      inspectorDetails.replaceChildren();
      for (const field of description.details) {
        const wrapper = element('div', '', inspectorDetails);
        element('dt', field.label, wrapper);
        const value=element('dd', field.value, wrapper);
        if (field.copy && !preferences.privacy) {
          const button=element('button', 'Copy', value);
          button.type='button';
          button.className='copy-hash';
          button.setAttribute('aria-label', `Copy ${field.label.toLowerCase()} hash`);
          button.addEventListener('click',async () => {
            if (preferences.privacy) return;
            const epoch=copyEpoch;
            let message='Copied hash';
            try { await navigator.clipboard.writeText(field.value); }
            catch { message='Clipboard unavailable. Select the hash to copy it manually.'; }
            if (epoch !== copyEpoch || preferences.privacy || !button.isConnected) return;
            copyFeedback.textContent=message;
            copyFeedback.hidden=false;
          });
        }
      }
    }
    const related = target.kind === 'lane' ? [
      { kind: 'publication', index: target.index, label: 'Inspect recorded handoffs' },
      ...connectedWorkers(viewData).filter(({ worker }) => worker.algorithm === LANES[target.index]?.stats)
        .map(({ worker, index }) => ({ kind: 'worker', index, label: worker.name || 'Default worker' })),
    ] : target.kind === 'publication' ? targetCatalog(viewData).filter(item => item.kind === 'ledger' && data?.activity?.[item.index]?.algorithm === LANES[target.index]?.wire)
      : [];
    navigation.hidden=!related.length;
    const nextRelatedSignature = JSON.stringify(related);
    if (nextRelatedSignature !== relatedSignature) {
      relatedSignature = nextRelatedSignature;
      relatedRoot.replaceChildren();
      for (const item of related) addTarget(relatedRoot, item);
    }
  }

  function setTarget(next) {
    if (showcasing && next) setShowcase(false);
    target = next;
    copyEpoch++;
    copyFeedback.hidden=true;
    copyFeedback.textContent='';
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
  listen(labelToggle, 'click', () => { labelPreference=!labelPreference; preferences.labels=labelPreference; save(); applyLabels(); });
  listen(navigation, 'toggle', () => { preferences.expanded=navigation.open; save(); });
  listen(speed, 'change', () => {
    if (speeds.includes(Number(speed.value))) preferences.speed=Number(speed.value);
    scene.setShowcaseSpeed?.(preferences.speed);
    save();
  });
  listen(privacyToggle, 'click', () => {
    preferences.privacy=!preferences.privacy;
    viewData=presentationSnapshot(data,preferences.privacy);
    save();
    applyPrivacy();
    copyEpoch++;
    copyFeedback.textContent='';
    copyFeedback.hidden=true;
    inspectorTitle.textContent='';
    inspectorDetails.replaceChildren();
    relatedRoot.replaceChildren();
    browser.replaceChildren();
    browserSignature=relatedSignature=detailSignature='';
    displayLabels([]);
    applyLabels();
    if (!browser.hidden) renderBrowser();
    renderInspector();
  });
  listen(intro, 'click', () => { display.open=false; canvas.focus({preventScroll:true}); scene.playIntro(); });
  listen(showcaseButton, 'click', () => setShowcase(true));
  listen(exitShowcase, 'click', () => {
    setShowcase(false);
    display.querySelector('summary').focus({preventScroll:true});
  });
  listen(document, 'keydown', event => {
    if (event.key === 'Escape' && showcasing) {
      event.preventDefault();
      event.stopPropagation();
      exitShowcase.click();
    }
  }, true);
  listen(mode, 'click', () => { preferences.flat=!flat; save(); applyMode(preferences.flat); });
  listen(motion, 'click', () => { preferences.motion=!motionAllowed; motionAllowed=preferences.motion; save(); applyMotion(); });
  listen(rotate, 'click', () => { rotation = !rotation; preferences.rotate=rotation; save(); applyMotion(); });
  listen(reset, 'click', () => { clearSelection(); scene.resetCamera(); });
  listen(quality, 'change', () => { preferences.quality=quality.value; save(); scene.setQuality(quality.value); resize(); });
  listen(reduced, 'change', event => { motionAllowed = !event.matches && preferences.motion; applyMotion(); });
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
    viewData=presentationSnapshot(data,preferences.privacy);
    state = payload?.state || 'waiting';
    receivedAt = payload?.receivedAt;
    const stale = state !== 'online' || ['shutdown', 'shutting_down'].includes(data?.status);
    const status = document.getElementById('mining-status').textContent;
    readout.textContent = stale
      ? `${status}${data && receivedAt ? ' · Last sample ' + new Date(receivedAt).toLocaleTimeString() : ''}`
      : 'Live telemetry · Pulses show recorded activity';
    if (target && previousData && data) {
      const old = target.kind === 'worker' ? previousData.workers?.[target.index] : target.kind === 'ledger' ? previousData.activity?.[target.index] : null;
      if (old) {
        const next = target.kind === 'worker'
          ? data.workers?.findIndex(worker => worker.name === old.name && worker.algorithm === old.algorithm && worker.payout_address === old.payout_address)
          : data.activity?.findIndex(row => row.workshare === old.workshare && row.proof === old.proof);
        if (next !== target.index) pendingSelection = next >= 0 ? { ...target, index: next } : false;
      }
    }
    const changes = nextTelemetry(payload);
    if (sceneReady && !unavailable && (previousData !== data || state !== previousState)) {
      scene.renderState(data, { stale });
      scene.pulse(changes.delta,changes.acceptedByLane);
      scene.handoff(changes.handoffs);
    }
    if (pendingSelection !== null) {
      select(pendingSelection || null);
      pendingSelection=null;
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
    labelLayer.replaceChildren();
    labels.clear();
    scene.destroy?.();
  }
  listen(window, 'pagehide', event => { if (!event.persisted) destroy(); });
  scene.setShowcaseSpeed?.(preferences.speed);
  applyMode(preferences.flat || !sceneReady, !sceneReady);
  applyMotion();
  return { scene, destroy };
}

if (typeof document !== 'undefined') {
  const root = document.getElementById('circuit-scene');
  if (root) window.QuaiDashboardScene = initDashboardScene(root, window.QuaiDashboard?.subscribe);
}
