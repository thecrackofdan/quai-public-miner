// SPDX-License-Identifier: GPL-3.0-only
import * as THREE from 'three';
import {
  LANES, PULSE_LIMIT, PEER_DOT_LIMIT, WORKER_NODE_LIMIT,
  LEDGER_BLOCK_LIMIT, REFUSAL_BAR_LIMIT, refusalRows, signalRows,
} from './model.js';

const PULSE_MS = 900;
const CAMERA_DEFAULT = Object.freeze({ theta: 0.65, phi: 1.12, radius: 12.5 });
const CAMERA_MIN = 6;
const CAMERA_MAX = 22;
const THEME_VARS = ['--accent', '--line-strong', '--muted', '--mint', '--warn', '--subtle', '--series-sha', '--series-scrypt', '--series-kawpow'];

export function clampDpr(devicePixelRatio, isMobile) {
  return Math.min(Math.max(devicePixelRatio || 1, 1), isMobile ? 1.5 : 2);
}

export function defaultMotionEnabled(prefersReducedMotion) {
  return !prefersReducedMotion;
}

// Parse the dashboard's hex/OKLCH tokens without relying on THREE.Color to
// understand CSS Color 4. Values are converted to sRGB channels explicitly.
export function parseCssColor(value) {
  if (typeof value !== 'string') return null;
  const text = value.trim();
  const oklch = /^oklch\(\s*([0-9.]+)%?\s+([0-9.]+)%?\s+([0-9.]+)(?:deg)?\s*(?:\/\s*[0-9.]+%?\s*)?\)$/.exec(text);
  if (oklch) {
    const L = parseFloat(oklch[1]);
    const C = parseFloat(oklch[2]);
    const H = parseFloat(oklch[3]) * Math.PI / 180;
    const a = C * Math.cos(H);
    const b = C * Math.sin(H);
    const l = (L + 0.3963377774 * a + 0.2158037573 * b) ** 3;
    const m = (L - 0.1055613458 * a - 0.0638541728 * b) ** 3;
    const s = (L - 0.0894841775 * a - 1.291485548 * b) ** 3;
    const gamma = channel => {
      const c = Math.min(Math.max(channel, 0), 1);
      return c <= 0.0031308 ? 12.92 * c : 1.055 * c ** (1 / 2.4) - 0.055;
    };
    return {
      r: gamma(4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s),
      g: gamma(-1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s),
      b: gamma(-0.0041960863 * l - 0.7034186147 * m + 1.707614701 * s),
    };
  }
  const hex = /^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$/.exec(text);
  if (!hex) return null;
  const full = hex[1].length === 3 ? hex[1].split('').map(c => c + c).join('') : hex[1];
  const int = parseInt(full, 16);
  return { r: ((int >> 16) & 255) / 255, g: ((int >> 8) & 255) / 255, b: (int & 255) / 255 };
}

export function createCircuitScene(options = {}) {
  const {
    canvas,
    makeRenderer = opts => new THREE.WebGLRenderer(opts),
    palette = null,
    reducedMotion = false,
    onSelect = () => {},
  } = options;

  let renderer;
  try {
    renderer = makeRenderer({ canvas, antialias: true, alpha: true, powerPreference: 'low-power' });
  } catch {
    return { ok: false, reason: 'webgl-unavailable' };
  }

  const scene = new THREE.Scene();
  const camera = new THREE.PerspectiveCamera(46, 1, 0.1, 100);
  const orbit = { ...CAMERA_DEFAULT };
  const interactive = [];
  const themedMaterials = new Set();
  const fallbackColors = {
    accent: { r: 0.55, g: 0.8, b: 0.85 }, line: { r: 0.35, g: 0.45, b: 0.55 },
    muted: { r: 0.6, g: 0.65, b: 0.7 }, mint: { r: 0.55, g: 0.85, b: 0.7 },
    warn: { r: 0.85, g: 0.7, b: 0.4 }, subtle: { r: 0.5, g: 0.55, b: 0.6 },
    sha: { r: 0.55, g: 0.85, b: 0.7 }, scrypt: { r: 0.55, g: 0.8, b: 0.85 }, kawpow: { r: 0.85, g: 0.7, b: 0.4 },
  };
  let currentPalette = palette;
  const colorOf = (key, fallback) => {
    const parsed = parseCssColor(currentPalette?.[key]);
    const value = parsed || fallback || fallbackColors.accent;
    return new THREE.Color().setRGB(value.r, value.g, value.b, THREE.SRGBColorSpace);
  };
  const registerMaterial = (material, colorKey, fallback) => {
    material.userData.colorKey = colorKey;
    material.userData.fallback = fallback;
    themedMaterials.add(material);
    return material;
  };
  const basic = (colorKey, fallback, extra = {}) => registerMaterial(new THREE.MeshBasicMaterial({
    color: colorOf(colorKey, fallback), transparent: true, ...extra,
  }), colorKey, fallback);
  const lines = (colorKey, fallback, opacity) => registerMaterial(new THREE.LineBasicMaterial({
    color: colorOf(colorKey, fallback), transparent: true, opacity,
  }), colorKey, fallback);
  const addTarget = (object, kind, index = 0) => {
    object.userData.target = { kind, index };
    interactive.push(object);
    scene.add(object);
    return object;
  };

  // Shared world mapping: central frontier, fleet left, signals rear,
  // publication right, ledger front, refusals rear-left, peers on outer field.
  const primeMaterial = lines('--accent', fallbackColors.accent, 0.75);
  const primeShell = addTarget(new THREE.LineSegments(new THREE.EdgesGeometry(new THREE.IcosahedronGeometry(2.4, 1)), primeMaterial), 'frontier', 0);
  const regionMaterial = lines('--line-strong', fallbackColors.line, 0.65);
  const regionShell = addTarget(new THREE.LineSegments(new THREE.EdgesGeometry(new THREE.OctahedronGeometry(1.6, 0)), regionMaterial), 'frontier', 1);
  const zoneMaterial = basic('--mint', fallbackColors.mint, { opacity: 0.45 });
  const zoneCore = addTarget(new THREE.Mesh(new THREE.IcosahedronGeometry(0.7, 0), zoneMaterial), 'frontier', 2);

  const laneKeys = ['--series-sha', '--series-scrypt', '--series-kawpow'];
  const laneFallback = [fallbackColors.sha, fallbackColors.scrypt, fallbackColors.kawpow];
  const satellites = LANES.map((lane, index) => {
    const material = basic(laneKeys[index], laneFallback[index], { opacity: 0.25 });
    const mesh = addTarget(new THREE.Mesh(new THREE.IcosahedronGeometry(0.24, 1), material), 'lane', index);
    const angle = index / LANES.length * Math.PI * 2;
    mesh.position.set(2.9 * Math.cos(angle), 0.35 * Math.sin(angle * 2), 2.9 * Math.sin(angle));
    return { mesh, material, angle };
  });

  const peerPositions = new Float32Array(PEER_DOT_LIMIT * 3);
  const golden = Math.PI * (3 - Math.sqrt(5));
  for (let index = 0; index < PEER_DOT_LIMIT; index++) {
    const y = 1 - (2 * index + 1) / PEER_DOT_LIMIT;
    const ring = Math.sqrt(Math.max(0, 1 - y * y));
    const theta = golden * index;
    peerPositions.set([5.1 * ring * Math.cos(theta), 5.1 * y * 0.55, 5.1 * ring * Math.sin(theta)], index * 3);
  }
  const peerGeometry = new THREE.BufferGeometry();
  peerGeometry.setAttribute('position', new THREE.Float32BufferAttribute(peerPositions, 3));
  peerGeometry.setDrawRange(0, 0);
  const peerMaterial = registerMaterial(new THREE.PointsMaterial({
    color: colorOf('--subtle', fallbackColors.subtle), size: 0.12, transparent: true, opacity: 0.75,
  }), '--subtle', fallbackColors.subtle);
  const peerDots = addTarget(new THREE.Points(peerGeometry, peerMaterial), 'peers');

  const grid = new THREE.GridHelper(20, 20, colorOf('--line-strong', fallbackColors.line), colorOf('--line-strong', fallbackColors.line));
  grid.position.y = -2.55;
  grid.material.transparent = true;
  grid.material.opacity = 0.2;
  scene.add(grid);

  // Bounded object pools. Snapshot updates never allocate replacement meshes.
  const workerNodes = Array.from({ length: WORKER_NODE_LIMIT }, (_, index) => {
    const material = basic('--subtle', fallbackColors.subtle, { opacity: 0.85 });
    const mesh = addTarget(new THREE.Mesh(new THREE.OctahedronGeometry(0.23, 0), material), 'worker', index);
    const column = index % 3;
    const row = Math.floor(index / 3);
    mesh.position.set(-4.6 + column * 0.62, -1.85 + row * 0.7, 0.4 + (row % 2) * 0.35);
    mesh.visible = false;
    return { mesh, material };
  });
  const ledgerBlocks = Array.from({ length: LEDGER_BLOCK_LIMIT }, (_, index) => {
    const material = basic('--subtle', fallbackColors.subtle, { opacity: 0.8 });
    const mesh = addTarget(new THREE.Mesh(new THREE.BoxGeometry(0.65, 0.28, 0.65), material), 'ledger', index);
    const column = index % 4;
    const row = Math.floor(index / 4);
    mesh.position.set(-1.35 + column * 0.9, -2.25 + row * 0.38, 3.8 + row * 0.72);
    mesh.rotation.y = Math.PI / 4;
    mesh.visible = false;
    return { mesh, material };
  });
  const refusalBars = Array.from({ length: REFUSAL_BAR_LIMIT }, (_, index) => {
    const material = basic('--warn', fallbackColors.warn, { opacity: 0.72 });
    const mesh = addTarget(new THREE.Mesh(new THREE.BoxGeometry(0.34, 1, 0.34), material), 'refusal', index);
    mesh.position.set(-5.2 + index * 0.55, -2.05, -3.4);
    mesh.scale.y = 0.15;
    mesh.visible = false;
    return { mesh, material };
  });
  const signalBars = Array.from({ length: 5 }, (_, index) => {
    const key = index < 3 ? laneKeys[index] : index === 3 ? '--mint' : '--accent';
    const fallback = index < 3 ? laneFallback[index] : index === 3 ? fallbackColors.mint : fallbackColors.accent;
    const material = basic(key, fallback, { opacity: 0.68 });
    const mesh = addTarget(new THREE.Mesh(new THREE.BoxGeometry(0.48, 1, 0.48), material), 'signal', index);
    mesh.position.set(-2.2 + index * 1.1, -2.05, -4.1);
    mesh.scale.y = 0.15;
    return { mesh, material };
  });
  const publicationGates = LANES.map((lane, index) => {
    const material = basic(laneKeys[index], laneFallback[index], { opacity: 0.6, side: THREE.DoubleSide });
    const mesh = addTarget(new THREE.Mesh(new THREE.BoxGeometry(0.18, 1.65, 1.05), material), 'publication', index);
    mesh.position.set(4.4, -1.65, -1.55 + index * 1.55);
    mesh.rotation.z = Math.PI / 10;
    return { mesh, material };
  });

  const rings = ['accepted', 'rejected'].map(kind => {
    const key = kind === 'accepted' ? '--mint' : '--warn';
    const fallback = kind === 'accepted' ? fallbackColors.mint : fallbackColors.warn;
    const material = basic(key, fallback, { opacity: 0, side: THREE.DoubleSide });
    const mesh = new THREE.Mesh(new THREE.RingGeometry(0.94, 1, 48), material);
    mesh.rotation.x = -Math.PI / 2;
    mesh.position.y = -0.8;
    mesh.visible = false;
    scene.add(mesh);
    return { kind, mesh, material, progress: 1, intensity: 0 };
  });

  const selectionBox = new THREE.Box3();
  const selectionHelper = new THREE.Box3Helper(selectionBox, colorOf('--accent', fallbackColors.accent));
  selectionHelper.visible = false;
  scene.add(selectionHelper);
  let selectedObject = null;
  let hoveredObject = null;
  const targetOf = object => object?.userData?.target || null;
  const updateSelection = () => {
    const object = hoveredObject || selectedObject;
    selectionHelper.visible = Boolean(object?.visible);
    if (selectionHelper.visible) {
      selectionBox.setFromObject(object);
      selectionHelper.updateMatrixWorld(true);
    }
    canvas.style.cursor = hoveredObject ? 'pointer' : '';
  };
  const selectObject = (object, notify = true) => {
    selectedObject = object || null;
    updateSelection();
    if (notify) onSelect(targetOf(selectedObject));
    dirty = true;
    kick();
  };
  const select = target => {
    const object = interactive.find(candidate => {
      const value = targetOf(candidate);
      return value?.kind === target?.kind && value.index === target.index;
    });
    selectObject(object || null, false);
    if (target) onSelect(target);
  };

  let motionEnabled = defaultMotionEnabled(reducedMotion);
  let hasData = false;
  let stale = false;
  let dirty = true;
  let destroyed = false;
  let active = true;
  let scheduled = false;
  let frameInterval = 1000 / 60;
  let currentDpr = 1;
  let viewportScale = 1;
  let renderCount = 0;
  let previous = 0;
  let frameHandle = 0;

  const applyPalette = next => {
    if (next) currentPalette = next;
    for (const material of themedMaterials) {
      material.color = colorOf(material.userData.colorKey, material.userData.fallback);
    }
    grid.material.color = colorOf('--line-strong', fallbackColors.line);
    selectionHelper.material.color = colorOf('--accent', fallbackColors.accent);
    dirty = true;
    kick();
  };

  const setPoolTarget = (entry, kind, index, visible, colorKey, fallback) => {
    entry.mesh.visible = visible;
    entry.mesh.userData.target = { kind, index };
    entry.material.userData.colorKey = colorKey;
    entry.material.userData.fallback = fallback;
    entry.material.color = colorOf(colorKey, fallback);
  };

  const renderState = (data, { stale: isStale = false } = {}) => {
    stale = isStale;
    hasData = Boolean(data) && !isStale;
    const verified = Boolean(data?.frontier);
    primeMaterial.opacity = isStale ? 0.35 : verified ? 0.78 : 0.3;
    regionMaterial.opacity = isStale ? 0.28 : verified ? 0.68 : 0.26;
    zoneMaterial.opacity = isStale ? 0.22 : data?.local_ready ? 0.68 : 0.3;
    zoneCore.scale.setScalar(data?.local_ready && verified && !isStale ? 1 : 0.8);
    const ready = Array.isArray(data?.template_ready) ? data.template_ready : [false, false, false];
    satellites.forEach((satellite, index) => { satellite.material.opacity = ready[index] ? 0.95 : 0.22; });
    peerGeometry.setDrawRange(0, Math.min(Math.max(data?.peer_count || 0, 0), PEER_DOT_LIMIT));
    peerDots.visible = Boolean(data);

    workerNodes.forEach((entry, index) => {
      const worker = data?.workers?.[index];
      const laneIndex = LANES.findIndex(lane => lane.stats === worker?.algorithm);
      setPoolTarget(entry, 'worker', index, Boolean(worker), laneKeys[laneIndex] || '--subtle', laneFallback[laneIndex] || fallbackColors.subtle);
      entry.material.opacity = worker?.connection_status === 'connected' ? 0.9 : 0.45;
    });
    ledgerBlocks.forEach((entry, index) => {
      const row = data?.activity?.[index];
      const published = row?.outcome === 'published';
      setPoolTarget(entry, 'ledger', index, Boolean(row), published ? '--mint' : '--subtle', published ? fallbackColors.mint : fallbackColors.subtle);
    });
    const reasons = refusalRows(data?.totals);
    const largestReason = reasons[0]?.count || 1;
    refusalBars.forEach((entry, index) => {
      const row = reasons[index];
      setPoolTarget(entry, 'refusal', index, Boolean(row), '--warn', fallbackColors.warn);
      const height = row ? 0.2 + 1.9 * row.count / largestReason : 0.15;
      entry.mesh.scale.y = height;
      entry.mesh.position.y = -2.5 + height / 2;
    });
    const signals = signalRows(data);
    signals.forEach((row, index) => {
      const historyPeak = Math.max(row.value, 0.0001);
      // Each tower is normalized independently. Heights never compare or add
      // rates across algorithms; exact values live in the inspector and charts.
      const history = data?.history || [];
      let peak = historyPeak;
      if (index < 3) peak = Math.max(historyPeak, ...history.map(point => Number(point.hashrate?.[index]) || 0));
      else if (index === 4) peak = Math.max(historyPeak, ...history.map(point => Number(point.rss_bytes) || 0));
      else peak = Math.max(historyPeak, 1);
      const height = 0.2 + 1.9 * Math.max(0, row.value) / peak;
      signalBars[index].mesh.scale.y = height;
      signalBars[index].mesh.position.y = -2.5 + height / 2;
      signalBars[index].material.opacity = isStale ? 0.25 : 0.68;
    });
    publicationGates.forEach((entry, index) => {
      entry.material.opacity = data?.publication_mode === 'off' ? 0.18 : ready[index] ? 0.68 : 0.32;
    });
    updateSelection();
    dirty = true;
    kick();
  };

  const pulse = delta => {
    // Reduced motion and Pause motion suppress pulse animation entirely.
    if (!delta || !motionEnabled) return;
    for (const ring of rings) {
      if (delta[ring.kind] > 0) {
        ring.progress = 0;
        ring.intensity = Math.min(0.35 + delta[ring.kind] / PULSE_LIMIT, 1);
        ring.mesh.visible = true;
      }
    }
    dirty = true;
    kick();
  };

  const raycaster = new THREE.Raycaster();
  raycaster.params.Line.threshold = 0.2;
  raycaster.params.Points.threshold = 0.25;
  const pointer = new THREE.Vector2();
  const pick = event => {
    const rect = canvas.getBoundingClientRect();
    if (!rect.width || !rect.height) return null;
    pointer.set((event.clientX - rect.left) / rect.width * 2 - 1, -(event.clientY - rect.top) / rect.height * 2 + 1);
    raycaster.setFromCamera(pointer, camera);
    return raycaster.intersectObjects(interactive, false).find(hit => hit.object.visible)?.object || null;
  };

  const pointers = new Map();
  let downPoint = null;
  let dragged = false;
  let pinchDistance = 0;
  const distance = () => {
    const values = Array.from(pointers.values());
    return values.length === 2 ? Math.hypot(values[0].x - values[1].x, values[0].y - values[1].y) : 0;
  };
  const onPointerDown = event => {
    pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });
    canvas.setPointerCapture?.(event.pointerId);
    if (pointers.size === 1) {
      downPoint = { x: event.clientX, y: event.clientY };
      dragged = false;
    } else if (pointers.size === 2) {
      pinchDistance = distance();
      dragged = true;
    }
  };
  const onPointerMove = event => {
    if (!pointers.has(event.pointerId)) {
      hoveredObject = pick(event);
      updateSelection();
      dirty = true;
      kick();
      return;
    }
    const previousPoint = pointers.get(event.pointerId);
    pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });
    if (pointers.size === 2) {
      const nextDistance = distance();
      if (pinchDistance && nextDistance) orbit.radius = THREE.MathUtils.clamp(orbit.radius * pinchDistance / nextDistance, CAMERA_MIN, CAMERA_MAX);
      pinchDistance = nextDistance;
      dragged = true;
    } else if (pointers.size === 1 && downPoint) {
      const dx = event.clientX - previousPoint.x;
      const dy = event.clientY - previousPoint.y;
      if (Math.hypot(event.clientX - downPoint.x, event.clientY - downPoint.y) > 5) dragged = true;
      orbit.theta -= dx * 0.005;
      orbit.phi = THREE.MathUtils.clamp(orbit.phi - dy * 0.005, 0.15, Math.PI - 0.15);
    }
    dirty = true;
    kick();
  };
  const onPointerUp = event => {
    const wasTap = pointers.size === 1 && !dragged && downPoint;
    pointers.delete(event.pointerId);
    if (wasTap) selectObject(pick(event));
    if (!pointers.size) { downPoint = null; pinchDistance = 0; }
  };
  const onPointerLeave = () => {
    if (pointers.size) return;
    hoveredObject = null;
    updateSelection();
    dirty = true;
    kick();
  };
  const onWheel = event => {
    event.preventDefault();
    orbit.radius = THREE.MathUtils.clamp(orbit.radius * (1 + event.deltaY * 0.001), CAMERA_MIN, CAMERA_MAX);
    dirty = true;
    kick();
  };
  const onKeyDown = event => {
    const step = event.shiftKey ? 0.05 : 0.12;
    let handled = true;
    switch (event.key) {
      case 'ArrowLeft': orbit.theta += step; break;
      case 'ArrowRight': orbit.theta -= step; break;
      case 'ArrowUp': orbit.phi = Math.max(orbit.phi - step, 0.15); break;
      case 'ArrowDown': orbit.phi = Math.min(orbit.phi + step, Math.PI - 0.15); break;
      case '+': case '=': orbit.radius = Math.max(orbit.radius - 0.8, CAMERA_MIN); break;
      case '-': case '_': orbit.radius = Math.min(orbit.radius + 0.8, CAMERA_MAX); break;
      case 'Home': Object.assign(orbit, CAMERA_DEFAULT); break;
      case 'Enter': selectObject(hoveredObject || selectedObject || primeShell); break;
      case 'Escape': selectObject(null); break;
      default: handled = false;
    }
    if (handled) { event.preventDefault(); dirty = true; kick(); }
  };
  canvas.addEventListener('pointerdown', onPointerDown);
  canvas.addEventListener('pointermove', onPointerMove);
  canvas.addEventListener('pointerup', onPointerUp);
  canvas.addEventListener('pointercancel', onPointerUp);
  canvas.addEventListener('pointerleave', onPointerLeave);
  canvas.addEventListener('wheel', onWheel, { passive: false });
  canvas.addEventListener('keydown', onKeyDown);

  const applyCamera = () => {
    const sinPhi = Math.sin(orbit.phi);
    const radius = orbit.radius * viewportScale;
    camera.position.set(
      radius * sinPhi * Math.sin(orbit.theta),
      radius * Math.cos(orbit.phi),
      radius * sinPhi * Math.cos(orbit.theta),
    );
    camera.lookAt(0, -0.25, 0);
    camera.updateMatrixWorld();
  };
  const resetCamera = () => { Object.assign(orbit, CAMERA_DEFAULT); dirty = true; kick(); };
  const resize = (width, height, devicePixelRatio, isMobile) => {
    if (!width || !height) return;
    frameInterval = isMobile ? 1000 / 30 : 1000 / 60;
    currentDpr = clampDpr(devicePixelRatio, isMobile);
    renderer.setPixelRatio(currentDpr);
    renderer.setSize(width, height, false);
    camera.aspect = width / height;
    // Portrait viewports need additional distance to preserve the outer
    // fleet/handoff/ledger zones instead of cropping the world horizontally.
    viewportScale = camera.aspect < 1 ? Math.min(1.8, 1.05 / camera.aspect) : 1;
    camera.updateProjectionMatrix();
    dirty = true;
    kick();
  };

  const schedule = typeof requestAnimationFrame === 'function' ? next => requestAnimationFrame(next) : () => 0;
  const kick = () => {
    if (!scheduled && !destroyed) {
      scheduled = true;
      frameHandle = schedule(frame);
    }
  };
  const frame = now => {
    scheduled = false;
    if (destroyed) return;
    const ringActive = active && motionEnabled && rings.some(ring => ring.mesh.visible);
    const needsLoop = active && motionEnabled && hasData && !stale;
    if (previous && now - previous < frameInterval) {
      if (dirty || needsLoop || ringActive) kick();
      return;
    }
    const dt = previous ? Math.min((now - previous) / 1000, 0.1) : 0;
    previous = now;
    let animating = false;
    if (needsLoop) {
      animating = true;
      primeShell.rotation.y += dt * 0.1;
      regionShell.rotation.y -= dt * 0.16;
      zoneCore.rotation.y += dt * 0.2;
      satellites.forEach(satellite => {
        satellite.angle += dt * 0.22;
        satellite.mesh.position.set(2.9 * Math.cos(satellite.angle), 0.35 * Math.sin(satellite.angle * 2), 2.9 * Math.sin(satellite.angle));
      });
    }
    if (ringActive) {
      for (const ring of rings) {
        if (!ring.mesh.visible) continue;
        ring.progress += dt * 1000 / PULSE_MS;
        if (ring.progress >= 1) { ring.mesh.visible = false; continue; }
        animating = true;
        ring.mesh.scale.setScalar(2.5 + ring.progress * 1.4);
        ring.material.opacity = (1 - ring.progress) * 0.85 * ring.intensity;
      }
    }
    if (dirty || animating) {
      applyCamera();
      updateSelection();
      renderer.render(scene, camera);
      renderCount += 1;
      dirty = false;
    }
    if (needsLoop || ringActive) kick();
  };
  applyCamera();
  kick();

  return {
    ok: true,
    renderState,
    pulse,
    applyPalette,
    resetCamera,
    resize,
    select,
    setVisible(visible) {
      active = Boolean(visible);
      if (active) kick();
    },
    rendererInfo() {
      const info = renderer.info?.render;
      return {
        calls: info?.calls ?? 0,
        triangles: info?.triangles ?? 0,
        geometries: renderer.info?.memory?.geometries ?? 0,
        textures: renderer.info?.memory?.textures ?? 0,
      };
    },
    metrics() {
      return {
        ...this.rendererInfo(), pixelRatio: currentDpr, frames: renderCount,
        frameCap: Math.round(1000 / frameInterval), active, scheduled,
        interactiveCount: interactive.filter(object => object.visible).length,
        pulses: rings.filter(ring => ring.mesh.visible).length,
      };
    },
    setMotion(enabled) {
      motionEnabled = Boolean(enabled);
      if (!motionEnabled) rings.forEach(ring => { ring.mesh.visible = false; ring.material.opacity = 0; });
      dirty = true;
      kick();
    },
    get motionEnabled() { return motionEnabled; },
    destroy() {
      destroyed = true;
      scheduled = false;
      if (frameHandle && typeof cancelAnimationFrame === 'function') cancelAnimationFrame(frameHandle);
      canvas.removeEventListener('pointerdown', onPointerDown);
      canvas.removeEventListener('pointermove', onPointerMove);
      canvas.removeEventListener('pointerup', onPointerUp);
      canvas.removeEventListener('pointercancel', onPointerUp);
      canvas.removeEventListener('pointerleave', onPointerLeave);
      canvas.removeEventListener('wheel', onWheel);
      canvas.removeEventListener('keydown', onKeyDown);
      const geometries = new Set();
      const materials = new Set();
      scene.traverse(object => {
        if (object.geometry) geometries.add(object.geometry);
        if (Array.isArray(object.material)) object.material.forEach(material => materials.add(material));
        else if (object.material) materials.add(object.material);
      });
      geometries.forEach(geometry => geometry.dispose());
      materials.forEach(material => material.dispose());
      renderer.dispose?.();
    },
  };
}
