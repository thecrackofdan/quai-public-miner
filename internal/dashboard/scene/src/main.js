// SPDX-License-Identifier: GPL-3.0-only
// Interactive 3D operations deck. Bundled by esbuild into ../web/scene.js as
// a classic same-origin IIFE. Rebuild: npm ci && npm run build.

import {
  createPulseEngine, formatSceneReadout, describeTarget, targetCatalog, zoneTarget,
} from './model.js';
import { createCircuitScene } from './scene.js';

export * from './model.js';
export { createCircuitScene, clampDpr, defaultMotionEnabled, parseCssColor } from './scene.js';

const THEME_VARS = ['--accent', '--line-strong', '--muted', '--mint', '--warn', '--subtle', '--series-sha', '--series-scrypt', '--series-kawpow'];
const sectionNames = {
  overview: 'verified frontier', circuit: 'live circuit', 'workers-panel': 'fleet',
  'publication-panel': 'workshare handoff', 'activity-panel': 'workshare ledger',
  rejections: 'refusal diagnostics', 'sha-chart': 'SHA-BCH signal',
  'scrypt-chart': 'Scrypt signal', 'kawpow-chart': 'KawPoW signal',
  'shares-chart': 'share-decision signal', 'memory-chart': 'memory signal',
};

function readPalette() {
  const style = getComputedStyle(document.documentElement);
  const palette = {};
  for (const name of THEME_VARS) palette[name] = style.getPropertyValue(name).trim();
  return palette;
}

const textElement = (tag, value, parent) => {
  const node = document.createElement(tag);
  node.textContent = value;
  if (parent) parent.append(node);
  return node;
};

export function initDashboardScene(root) {
  const {
    canvas, frame, figure, readout, motionButton, resetButton, modeButton,
    expandButton, inspectorTitle, inspectorDetails, openButton, targetsRoot,
    zoneButtons = [], subscribe,
  } = root;
  const reducedQuery = window.matchMedia('(prefers-reduced-motion: reduce)');
  let currentData = null;
  let currentState = 'waiting';
  let currentTarget = null;
  let inViewport = true;
  let fallback = false;
  let mode3d = true;
  let scene;
  const listenerCleanups = [];
  const listen = (target, type, listener, options) => {
    if (!target?.addEventListener) return;
    target.addEventListener(type, listener, options);
    listenerCleanups.push(() => target.removeEventListener(type, listener, options));
  };

  const renderInspector = () => {
    const description = describeTarget(currentData, currentTarget, currentState);
    inspectorTitle.textContent = description.title;
    inspectorDetails.replaceChildren();
    for (const row of description.details) {
      const group = textElement('div', '', inspectorDetails);
      textElement('dt', row.label, group);
      textElement('dd', row.value, group);
    }
    openButton.hidden = !description.section;
    openButton.textContent = description.section ? `Open ${sectionNames[description.section] || 'details'}` : 'Open details';
    openButton.dataset.targetSection = description.section || '';
    openButton.dataset.targetQuery = description.query || '';
    const selectedZone = currentTarget?.kind === 'frontier' ? 'frontier' : currentTarget?.kind === 'worker' ? 'fleet'
      : currentTarget?.kind === 'signal' ? 'signals' : currentTarget?.kind === 'publication' ? 'handoff'
        : currentTarget?.kind === 'ledger' ? 'ledger' : currentTarget?.kind === 'refusal' ? 'refusals'
          : currentTarget?.kind === 'lane' ? 'lanes' : currentTarget?.kind === 'peers' ? 'peers' : '';
    zoneButtons.forEach(button => button.setAttribute('aria-pressed', String(button.dataset.sceneZone === selectedZone)));
  };

  scene = createCircuitScene({
    canvas, palette: readPalette(), reducedMotion: reducedQuery.matches,
    onSelect(target) { currentTarget = target; renderInspector(); },
  });

  const updateVisibility = () => {
    if (scene.ok) scene.setVisible(mode3d && inViewport && !fallback && document.visibilityState !== 'hidden');
  };
  const enterFallback = () => {
    fallback = true;
    canvas.hidden = true;
    frame.classList.add('scene-flat');
    motionButton.hidden = true;
    resetButton.hidden = true;
    modeButton.hidden = true;
    if (expandButton) expandButton.hidden = true;
    updateVisibility();
  };

  let motionPaused = reducedQuery.matches;
  let manualMotion = false;
  const applyMotion = () => {
    const enabled = scene.ok && mode3d && !motionPaused;
    if (scene.ok) scene.setMotion(enabled);
    motionButton.textContent = motionPaused ? 'Resume motion' : 'Pause motion';
    motionButton.setAttribute('aria-pressed', String(motionPaused));
  };

  const selectTarget = target => {
    currentTarget = target;
    if (scene.ok) scene.select(target);
    else renderInspector();
  };
  zoneButtons.forEach(button => listen(button, 'click', () => selectTarget(zoneTarget(currentData, button.dataset.sceneZone))));

  let targetSignature = '';
  const updateTargetBrowser = () => {
    const catalog = targetCatalog(currentData);
    const signature = JSON.stringify(catalog);
    if (signature === targetSignature) return;
    targetSignature = signature;
    targetsRoot.replaceChildren();
    for (const target of catalog) {
      const button = textElement('button', target.label, targetsRoot);
      button.type = 'button';
      button.dataset.sceneKind = target.kind;
      button.dataset.sceneIndex = String(target.index);
      button.addEventListener('click', () => selectTarget({ kind: target.kind, index: target.index }));
    }
  };

  listen(openButton, 'click', () => {
    const section = openButton.dataset.targetSection;
    if (!section) return;
    if (openButton.dataset.targetQuery) {
      const search = document.getElementById('activity-search');
      search.value = openButton.dataset.targetQuery;
      search.dispatchEvent(new Event('input', { bubbles: true }));
    }
    document.getElementById(section)?.scrollIntoView({ behavior: reducedQuery.matches ? 'auto' : 'smooth', block: 'start' });
  });

  listen(motionButton, 'click', () => {
    manualMotion = true;
    motionPaused = !motionPaused;
    applyMotion();
  });
  listen(resetButton, 'click', () => scene.ok && scene.resetCamera());
  listen(modeButton, 'click', () => {
    mode3d = !mode3d;
    canvas.hidden = !mode3d;
    frame.classList.toggle('scene-flat', !mode3d);
    motionButton.hidden = !mode3d;
    resetButton.hidden = !mode3d;
    modeButton.textContent = mode3d ? 'Show 2D' : 'Show 3D';
    modeButton.setAttribute('aria-pressed', String(mode3d));
    applyMotion();
    updateVisibility();
    if (mode3d) resizeScene();
  });

  if (expandButton && figure) {
    if (!figure.requestFullscreen) expandButton.hidden = true;
    else {
      listen(expandButton, 'click', async () => {
        try {
          if (document.fullscreenElement) await document.exitFullscreen();
          else await figure.requestFullscreen();
        } catch {
          // Fullscreen can be refused by browser policy; the normal scene remains usable.
          expandButton.textContent = 'Fullscreen unavailable';
          expandButton.disabled = true;
        }
      });
      listen(document, 'fullscreenchange', () => {
        const expanded = document.fullscreenElement === figure;
        expandButton.textContent = expanded ? 'Exit full screen' : 'Full screen';
        expandButton.setAttribute('aria-pressed', String(expanded));
        resizeScene();
      });
    }
  }

  const resizeScene = () => {
    if (!scene.ok) return;
    const rect = frame.getBoundingClientRect();
    scene.resize(rect.width, rect.height, window.devicePixelRatio || 1, window.matchMedia('(max-width: 520px)').matches);
  };

  const pulseEngine = createPulseEngine();
  const onData = payload => {
    currentData = payload?.data || null;
    currentState = payload?.state || 'waiting';
    const delta = currentData?.totals ? pulseEngine.update(currentData.totals) : null;
    if (scene.ok) {
      scene.renderState(currentData, { stale: Boolean(currentData) && currentState !== 'online' });
      if (delta) scene.pulse(delta);
    }
    readout.textContent = formatSceneReadout(currentData, currentState);
    updateTargetBrowser();
    renderInspector();
  };

  if (!scene.ok) enterFallback();
  const unsubscribe = subscribe ? subscribe(onData) : null;
  if (!subscribe) onData(null);

  const resizeObserver = typeof ResizeObserver === 'function' ? new ResizeObserver(resizeScene) : null;
  resizeObserver?.observe(frame);
  const intersectionObserver = 'IntersectionObserver' in window ? new IntersectionObserver(entries => {
    inViewport = entries.some(entry => entry.isIntersecting);
    updateVisibility();
  }) : null;
  intersectionObserver?.observe(frame);
  listen(document, 'visibilitychange', updateVisibility);
  const themeObserver = new MutationObserver(() => scene.ok && scene.applyPalette(readPalette()));
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
  listen(window, 'resize', resizeScene);
  listen(canvas, 'webglcontextlost', event => { event.preventDefault(); enterFallback(); });
  listen(reducedQuery, 'change', event => {
    if (!manualMotion) { motionPaused = event.matches; applyMotion(); }
  });

  applyMotion();
  resizeScene();
  renderInspector();
  return {
    scene, onData, selectTarget,
    destroy() {
      unsubscribe?.();
      resizeObserver?.disconnect();
      intersectionObserver?.disconnect();
      themeObserver.disconnect();
      listenerCleanups.splice(0).forEach(cleanup => cleanup());
      targetsRoot.replaceChildren();
      scene.destroy?.();
    },
  };
}

if (typeof document !== 'undefined' && typeof window !== 'undefined') {
  const canvas = document.getElementById('scene-canvas');
  if (canvas) {
    window.QuaiDashboardScene = initDashboardScene({
      canvas,
      frame: document.getElementById('scene-frame'),
      figure: document.getElementById('circuit-scene'),
      readout: document.getElementById('scene-readout'),
      motionButton: document.getElementById('scene-motion'),
      resetButton: document.getElementById('scene-reset'),
      modeButton: document.getElementById('scene-mode'),
      expandButton: document.getElementById('scene-expand'),
      inspectorTitle: document.getElementById('scene-inspector-title'),
      inspectorDetails: document.getElementById('scene-inspector-details'),
      openButton: document.getElementById('scene-open'),
      targetsRoot: document.getElementById('scene-targets'),
      zoneButtons: Array.from(document.querySelectorAll('[data-scene-zone]')),
      subscribe: window.QuaiDashboard?.subscribe,
    });
  }
}
