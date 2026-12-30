// SPDX-License-Identifier: GPL-3.0-only
import * as THREE from 'three';
import {
  LANES, PULSE_LIMIT, PEER_DOT_LIMIT, WORKER_NODE_LIMIT,
  LEDGER_BLOCK_LIMIT, REFUSAL_BAR_LIMIT, refusalRows, signalRows, connectedWorkers,
} from './model.js';

const PULSE_MS = 900;
const CAMERA_DEFAULT = Object.freeze({ theta: 0.45, phi: 1.10, radius: 13.4 });
const CAMERA_MIN = 4.8;
const QUALITY = {
  low: { desktop: 24, mobile: 20, desktopDpr: 1, mobileDpr: 1, detail: false },
  balanced: { desktop: 45, mobile: 30, desktopDpr: 1.5, mobileDpr: 1.25, detail: true },
  high: { desktop: 60, mobile: 45, desktopDpr: 2, mobileDpr: 1.5, detail: true },
};
const WORLD_CENTER = new THREE.Vector3(0, -0.2, 0);
const LANE_ANGLES = [-0.88, 1.06, 2.87];
const LANE_RADIUS = 4.05;
const CAMERA_MAX = 22;
const THEME_VARS = ['--accent', '--line-strong', '--muted', '--mint', '--warn', '--subtle', '--series-sha', '--series-scrypt', '--series-kawpow'];

export function clampDpr(devicePixelRatio, isMobile, quality = 'high') {
  const profile = QUALITY[quality] || QUALITY.balanced;
  return Math.min(Math.max(devicePixelRatio || 1, 1), isMobile ? profile.mobileDpr : profile.desktopDpr);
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
    initialQuality = 'balanced',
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
  const look = WORLD_CENTER.clone();
  const destination = WORLD_CENTER.clone();
  const focusPosition = new THREE.Vector3();
  let focusRadius = orbit.radius;
  let focusTheta = orbit.theta;
  let focusPhi = orbit.phi;
  let focusing = false;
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

  const keyLight = new THREE.DirectionalLight(0xb4edff, 2.7);
  keyLight.position.set(4, 8, 6);
  scene.add(keyLight, new THREE.HemisphereLight(0x96cafa, 0x37415d, 2.0));

  const orbitLines = (radius, planes, ticks = false) => {
    const segments = [];
    const normal = new THREE.Vector3(0, 1, 0);
    for (const axis of planes) {
      const rotation = new THREE.Quaternion().setFromUnitVectors(normal, new THREE.Vector3(...axis).normalize());
      const vertex = (angle, distance) => {
        const point = new THREE.Vector3(distance * Math.cos(angle), 0, distance * Math.sin(angle)).applyQuaternion(rotation);
        segments.push(point.x, point.y, point.z);
      };
      for (let index = 0; index < 72; index++) {
        const angle = index * Math.PI / 36;
        vertex(angle, radius);
        vertex(angle + Math.PI / 36, radius);
        if (ticks && index % 2 === 0) {
          vertex(angle, radius);
          vertex(angle, radius + (index % 6 === 0 ? .22 : .11));
        }
      }
    }
    const geometry = new THREE.BufferGeometry();
    geometry.setAttribute('position', new THREE.Float32BufferAttribute(segments, 3));
    return geometry;
  };
  const zoneMaterial = lines('--line-strong', fallbackColors.line, 0.58);
  const zoneGeometry = new THREE.IcosahedronGeometry(2.83, 1);
  const zoneCore = addTarget(new THREE.LineSegments(new THREE.EdgesGeometry(zoneGeometry, 12), zoneMaterial), 'frontier', 2);
  zoneGeometry.dispose();
  const regionMaterial = lines('--accent', fallbackColors.accent, 0.73);
  const regionShell = addTarget(new THREE.LineSegments(orbitLines(1.67, [[0,1,0], [.6,.25,1], [-.48,.7,-.2]], true), regionMaterial), 'frontier', 1);
  const primeMaterial = new THREE.MeshStandardMaterial({
    color: 0x83d9ff, emissive: 0x3ab6f2, emissiveIntensity: 0.66,
    metalness: 0.38, roughness: 0.26, flatShading: true,
  });
  const primeShell = addTarget(new THREE.Mesh(new THREE.IcosahedronGeometry(.62, 2), primeMaterial), 'frontier', 0);

  // One additive billboard gives the core a soft halo without post-processing.
  const glow = new THREE.Mesh(new THREE.PlaneGeometry(5.6, 5.6), new THREE.ShaderMaterial({
    transparent: true, depthWrite: false, blending: THREE.AdditiveBlending,
    uniforms: { strength: { value: .72 } },
    vertexShader: 'varying vec2 vUv; void main(){vUv=uv;gl_Position=projectionMatrix*modelViewMatrix*vec4(position,1.0);}',
    fragmentShader: `varying vec2 vUv; uniform float strength;
      void main(){float r=length(vUv-.5)*2.;float light=pow(max(0.,1.-r),3.3);
      gl_FragColor=vec4(.19,.56,.92,light*strength);}`,
  }));
  scene.add(glow);
  const floor = new THREE.LineSegments(orbitLines(5.15, [[0,1,0]], true), lines('--line-strong', fallbackColors.line, .40));
  floor.position.y = -1.55;
  scene.add(floor);
  const innerFloor = new THREE.LineSegments(orbitLines(3.53, [[0,1,0]]), lines('--line-strong', fallbackColors.line, .27));
  innerFloor.position.y = -1.55;
  scene.add(innerFloor);

  const laneKeys = ['--series-sha', '--series-scrypt', '--series-kawpow'];
  const laneFallback = [{ r: .98,g: .80,b: .44 }, { r: .45,g: .87,b: .95 }, { r: .73,g: .60,b: 1 }];
  const lanePosition = (index, radius, height, offset = 0) => {
    const angle = LANE_ANGLES[index] + offset;
    return new THREE.Vector3(radius * Math.sin(angle), height, radius * Math.cos(angle));
  };
  const satellites = LANES.map((lane, index) => {
    const material = basic(laneKeys[index], laneFallback[index], { opacity: .75 });
    const mesh = addTarget(new THREE.Mesh(new THREE.IcosahedronGeometry(.33, 1), material), 'lane', index);
    mesh.position.copy(lanePosition(index, LANE_RADIUS, -.56));
    const rail = new THREE.LineSegments(orbitLines(.57, [[0,1,0]], true), lines(laneKeys[index], laneFallback[index], .57));
    rail.position.copy(mesh.position).y = -1.06;
    scene.add(rail);
    return { mesh, material };
  });

  const peerPositions = new Float32Array(PEER_DOT_LIMIT * 3);
  const golden = Math.PI * (3 - Math.sqrt(5));
  for (let index = 0; index < PEER_DOT_LIMIT; index++) {
    const y = 1 - (2 * index + 1) / PEER_DOT_LIMIT;
    const ring = Math.sqrt(Math.max(0, 1 - y * y));
    const theta = golden * index;
    peerPositions.set([5.8 * ring * Math.cos(theta), 4.9 * y * .57, 5.8 * ring * Math.sin(theta)], index * 3);
  }
  const peerGeometry = new THREE.BufferGeometry();
  peerGeometry.setAttribute('position', new THREE.Float32BufferAttribute(peerPositions, 3));
  peerGeometry.setDrawRange(0, 0);
  const peerMaterial = registerMaterial(new THREE.PointsMaterial({
    color: colorOf('--subtle', fallbackColors.subtle), size: 0.079, transparent: true, opacity: 0.72,
  }), '--subtle', fallbackColors.subtle);
  const peerDots = addTarget(new THREE.Points(peerGeometry, peerMaterial), 'peers');

  // Reuse one geometry per pool. Snapshot updates only reposition or recolor.
  const workerGeometry = new THREE.OctahedronGeometry(.175);
  const workerNodes = Array.from({ length: WORKER_NODE_LIMIT }, (_, index) => {
    const material = basic('--subtle', fallbackColors.subtle, { opacity: .86 });
    const mesh = addTarget(new THREE.Mesh(workerGeometry, material), 'worker', index);
    mesh.visible = false;
    return { mesh, material };
  });
  const ledgerGeometry = new THREE.BoxGeometry(.4, .20, .40);
  const ledgerBlocks = Array.from({ length: LEDGER_BLOCK_LIMIT }, (_, index) => {
    const material = basic('--subtle', fallbackColors.subtle, { opacity: 0.8 });
    const mesh = addTarget(new THREE.Mesh(ledgerGeometry, material), 'ledger', index);
    const column = index % 4;
    const row = Math.floor(index / 4);
    mesh.position.set(-.95 + column * .59, -1.48 + row * .28, 3.72 + row * .48);
    mesh.rotation.y = Math.PI / 4;
    mesh.visible = false;
    return { mesh, material };
  });
  const barGeometry = new THREE.BoxGeometry(.23, 1, .23);
  const refusalBars = Array.from({ length: REFUSAL_BAR_LIMIT }, (_, index) => {
    const material = basic('--warn', fallbackColors.warn, { opacity: 0.72 });
    const mesh = addTarget(new THREE.Mesh(barGeometry, material), 'refusal', index);
    mesh.position.set(-4.45 + index * .38, -1.45, -2.05);
    mesh.scale.y = 0.15;
    mesh.visible = false;
    return { mesh, material };
  });
  const signalBars = Array.from({ length: 5 }, (_, index) => {
    const key = index < 3 ? laneKeys[index] : index === 3 ? '--mint' : '--accent';
    const fallback = index < 3 ? laneFallback[index] : index === 3 ? fallbackColors.mint : fallbackColors.accent;
    const material = basic(key, fallback, { opacity: 0.68 });
    const mesh = addTarget(new THREE.Mesh(barGeometry, material), 'signal', index);
    mesh.position.set(-1.05 + index * .53, -1.45, -3.65);
    mesh.scale.y = 0.15;
    return { mesh, material };
  });
  const gateGeometry = new THREE.TorusGeometry(.46, .029, 4, 26);
  const pulseGeometry = new THREE.IcosahedronGeometry(.13, 1);
  const publicationGates = LANES.map((lane, index) => {
    const material = basic(laneKeys[index], laneFallback[index], { opacity: .65 });
    const mesh = addTarget(new THREE.Mesh(gateGeometry, material), 'publication', index);
    mesh.position.copy(lanePosition(index, 5.18, -.78, .19));
    mesh.rotation.y = LANE_ANGLES[index];
    const lightMaterial = basic(laneKeys[index], laneFallback[index], { opacity: .9, blending: THREE.AdditiveBlending });
    const marker = new THREE.Mesh(pulseGeometry, lightMaterial);
    marker.visible = false;
    scene.add(marker);
    return { mesh, material, marker, lightMaterial, elapsed: 0 };
  });

  const rings = ['accepted', 'rejected'].map(kind => {
    const key = kind === 'accepted' ? '--mint' : '--warn';
    const fallback = kind === 'accepted' ? fallbackColors.mint : fallbackColors.warn;
    const material = basic(key, fallback, { opacity: 0, side: THREE.DoubleSide });
    const mesh = new THREE.Mesh(new THREE.RingGeometry(0.94, 1, 48), material);
    mesh.rotation.x = -Math.PI / 2;
    mesh.position.y = -1.12;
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
  const focus = (object, resetOrbit = false) => {
    const heading = resetOrbit ? CAMERA_DEFAULT.theta : orbit.theta;
    focusTheta = orbit.theta + Math.atan2(Math.sin(heading - orbit.theta), Math.cos(heading - orbit.theta));
    focusPhi = resetOrbit ? CAMERA_DEFAULT.phi : orbit.phi;
    const { kind, index } = targetOf(object) || {};
    if (kind === 'frontier') {
      destination.copy(WORLD_CENTER);
      focusRadius = [6.2, 9, 11.4][index];
    } else if (object && kind !== 'peers') {
      destination.copy(object.position);
      focusRadius = 7.6;
    } else {
      destination.copy(WORLD_CENTER);
      focusRadius = CAMERA_DEFAULT.radius;
    }
    focusing = true;
    if (!motionEnabled) finishFocus();
  };
  const finishFocus = () => {
    look.copy(destination);
    orbit.radius = focusRadius;
    orbit.theta = focusTheta;
    orbit.phi = focusPhi;
    focusing = false;
  };
  const selectObject = (object, notify = true) => {
    selectedObject = object || null;
    updateSelection();
    if (selectedObject && selectedObject.visible) focus(selectedObject);
    if (notify) onSelect(targetOf(selectedObject));
    dirty = true;
    kick();
  };
  const select = target => {
    const object = interactive.find(candidate => {
      const value = targetOf(candidate);
      return candidate.visible && value?.kind === target?.kind && value.index === target.index;
    });
    selectObject(object || null, false);
    onSelect(target || null);
  };

  let motionEnabled = defaultMotionEnabled(reducedMotion);
  let rotating = false;
  let hasData = false;
  let stale = false;
  let dirty = true;
  let destroyed = false;
  let active = true;
  let scheduled = false;
  let quality = Object.hasOwn(QUALITY, initialQuality) ? initialQuality : 'balanced';
  let frameInterval = 1000 / QUALITY[quality].desktop;
  let mobile = false;
  let width = 0;
  let height = 0;
  let deviceDpr = 1;
  let currentDpr = 1;
  let viewportScale = 1;
  let renderCount = 0;
  let previous = 0;
  let due = 0;
  let frameHandle = 0;

  const applyPalette = next => {
    if (next) currentPalette = next;
    for (const material of themedMaterials) {
      material.color = colorOf(material.userData.colorKey, material.userData.fallback);
    }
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
    primeMaterial.emissiveIntensity = isStale ? .18 : verified ? .88 : .26;
    glow.material.uniforms.strength.value = isStale ? .30 : verified ? 1.0 : .4;
    regionMaterial.opacity = isStale ? .32 : verified ? .78 : .36;
    zoneMaterial.opacity = isStale ? .27 : verified ? .78 : .34;
    if (stale) clearPulses();
    const ready = Array.isArray(data?.template_ready) ? data.template_ready : [false, false, false];
    satellites.forEach((satellite, index) => { satellite.material.opacity = ready[index] ? 0.95 : 0.22; });
    peerGeometry.setDrawRange(0, Math.min(Math.max(data?.peer_count || 0, 0), PEER_DOT_LIMIT));
    peerDots.visible = Boolean(data);

    const connected = connectedWorkers(data);
    const laneSlots = [0, 0, 0];
    workerNodes.forEach((entry, slot) => {
      const item = connected[slot];
      const laneIndex = LANES.findIndex(lane => lane.stats === item?.worker.algorithm);
      setPoolTarget(entry, 'worker', item?.index ?? slot, laneIndex >= 0, laneKeys[laneIndex] || '--subtle', laneFallback[laneIndex] || fallbackColors.subtle);
      if (laneIndex < 0) return;
      const position = laneSlots[laneIndex]++;
      const offset = ((position % 5) - 1) * .163;
      entry.mesh.position.copy(lanePosition(laneIndex, LANE_RADIUS + .37 + Math.floor(position / 5) * .55, -.94 + (position % 2) * .24, offset));
      entry.material.opacity = stale ? .45 : .92;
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
      const height = row ? 0.2 + .88 * row.count / largestReason : 0.15;
      entry.mesh.scale.y = height;
      entry.mesh.position.y = -1.52 + height / 2;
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
      const height = 0.2 + .69 * Math.max(0, row.value) / peak;
      signalBars[index].mesh.scale.y = height;
      signalBars[index].mesh.position.y = -1.52 + height / 2;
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
    if (!delta || !motionEnabled || !active || stale) return;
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

  const handoff = (lanes = []) => {
    if (!active || !motionEnabled || stale) return;
    for (const index of lanes) {
      const gate = publicationGates[index];
      if (!gate) continue;
      gate.marker.position.copy(satellites[index].mesh.position);
      gate.elapsed = 0;
      gate.marker.visible = true;
    }
    kick();
  };
  const clearPulses = () => {
    rings.forEach(ring => { ring.mesh.visible = false; ring.material.opacity = 0; });
    publicationGates.forEach(gate => { gate.marker.visible = false; });
  };

  const raycaster = new THREE.Raycaster();
  raycaster.params.Line.threshold = .095;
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
    focusing = false;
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
    focusing = false;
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
      case '1': select({ kind: 'frontier', index: 0 }); break;
      case '2': select({ kind: 'frontier', index: 1 }); break;
      case '3': select({ kind: 'frontier', index: 2 }); break;
      case 'Home': resetCamera(); break;
      case 'Enter': selectObject(hoveredObject || selectedObject || primeShell); break;
      case 'Escape': selectObject(null); break;
      default: handled = false;
    }
    if (handled) {
      if (event.key.startsWith('Arrow') || ['+','=','-','_'].includes(event.key)) focusing = false;
      event.preventDefault(); dirty = true; kick();
    }
  };
  canvas.addEventListener('pointerdown', onPointerDown);
  canvas.addEventListener('pointermove', onPointerMove);
  canvas.addEventListener('pointerup', onPointerUp);
  const onPointerCancel = event => { dragged = true; onPointerUp(event); };
  canvas.addEventListener('pointercancel', onPointerCancel);
  canvas.addEventListener('pointerleave', onPointerLeave);
  canvas.addEventListener('wheel', onWheel, { passive: false });
  canvas.addEventListener('keydown', onKeyDown);

  const applyCamera = () => {
    const sinPhi = Math.sin(orbit.phi);
    const radius = orbit.radius * viewportScale;
    camera.position.set(
      look.x + radius * sinPhi * Math.sin(orbit.theta),
      look.y + radius * Math.cos(orbit.phi),
      look.z + radius * sinPhi * Math.cos(orbit.theta),
    );
    camera.lookAt(look);
    glow.quaternion.copy(camera.quaternion);
    camera.updateMatrixWorld();
  };
  const resetCamera = () => {
    focus(null, true);
    dirty = true;
    kick();
  };
  const resize = (nextWidth, nextHeight, dpr, isMobile) => {
    if (!nextWidth || !nextHeight || destroyed) return;
    width = nextWidth;
    height = nextHeight;
    mobile = isMobile;
    deviceDpr = dpr;
    frameInterval = 1000 / (mobile ? QUALITY[quality].mobile : QUALITY[quality].desktop);
    currentDpr = clampDpr(deviceDpr, mobile, quality);
    renderer.setPixelRatio(currentDpr);
    renderer.setSize(width, height, false);
    camera.aspect = width / height;
    viewportScale = camera.aspect < 1 ? Math.min(1.86, 1.06 / camera.aspect) : 1;
    camera.updateProjectionMatrix();
    dirty = true;
    kick();
  };
  const setQuality = value => {
    if (!Object.hasOwn(QUALITY, value) || destroyed) return;
    quality = value;
    glow.visible = QUALITY[quality].detail;
    innerFloor.visible = quality === 'high';
    resize(width, height, deviceDpr, mobile);
  };
  setQuality(quality);

  const schedule = typeof requestAnimationFrame === 'function' ? next => requestAnimationFrame(next) : () => 0;
  const kick = () => {
    if (!scheduled && !destroyed && active) {
      scheduled = true;
      frameHandle = schedule(frame);
    }
  };
  const frame = now => {
    scheduled = false;
    frameHandle = 0;
    if (destroyed || !active) return;
    const ringActive = motionEnabled && rings.some(ring => ring.mesh.visible);
    const gatesActive = motionEnabled && publicationGates.some(gate => gate.marker.visible);
    const auto = rotating && motionEnabled && hasData && !stale;
    const needsFrame = dirty || auto || focusing || ringActive || gatesActive;
    if (!needsFrame) return;
    if (due && now + .6 < due) { kick(); return; }
    if (!due || now - due > frameInterval) due = now;
    due += frameInterval;
    const dt = previous ? Math.min((now - previous) / 1000, .10) : frameInterval / 1000;
    previous = now;
    if (auto && !focusing) orbit.theta += dt * .13;
    if (focusing) {
      const step = 1 - Math.exp(-dt * 10);
      look.lerp(destination, step);
      orbit.radius += (focusRadius - orbit.radius) * step;
      orbit.theta += (focusTheta - orbit.theta) * step;
      orbit.phi += (focusPhi - orbit.phi) * step;
      if (look.distanceToSquared(destination) < .0001 && Math.abs(orbit.radius - focusRadius) < .025
        && Math.abs(orbit.theta - focusTheta) < .006 && Math.abs(orbit.phi - focusPhi) < .006) finishFocus();
    }
    if (ringActive) {
      for (const ring of rings) {
        if (!ring.mesh.visible) continue;
        ring.progress += dt * 1000 / PULSE_MS;
        if (ring.progress >= 1) { ring.mesh.visible = false; continue; }
        ring.mesh.scale.setScalar(1.3 + ring.progress * 3.55);
        ring.material.opacity = (1 - ring.progress) * .83 * ring.intensity;
      }
    }
    if (gatesActive) {
      publicationGates.forEach((gate, index) => {
        if (!gate.marker.visible) return;
        gate.elapsed += dt / .9;
        if (gate.elapsed >= 1) { gate.marker.visible = false; return; }
        gate.marker.position.lerpVectors(satellites[index].mesh.position, gate.mesh.position, gate.elapsed);
        gate.marker.position.y += Math.sin(gate.elapsed * Math.PI) * .68;
        gate.lightMaterial.opacity = Math.min(1, (1 - gate.elapsed) * 2.5);
      });
    }
    applyCamera();
    updateSelection();
    renderer.render(scene, camera);
    renderCount += 1;
    dirty = false;
    if (auto || focusing || ringActive || gatesActive) kick();
  };
  applyCamera();
  kick();

  return {
    ok: true,
    renderState,
    pulse,
    handoff,
    setQuality,
    setRotation(value) { rotating = Boolean(value); kick(); },
    applyPalette,
    resetCamera,
    resize,
    select,
    setVisible(visible) {
      active = Boolean(visible) && !destroyed;
      if (active) { dirty = true; kick(); }
      else {
        if (frameHandle && typeof cancelAnimationFrame === 'function') cancelAnimationFrame(frameHandle);
        frameHandle = 0;
        scheduled = false;
        previous = due = 0;
        clearPulses();
      }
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
        handoffs: publicationGates.filter(gate => gate.marker.visible).length,
        quality, rotating, disposed: destroyed, cameraRadius: orbit.radius, cameraTheta: orbit.theta,
      };
    },
    setMotion(enabled) {
      motionEnabled = Boolean(enabled);
      if (!motionEnabled) { clearPulses(); if (focusing) finishFocus(); }
      dirty = true;
      kick();
    },
    get motionEnabled() { return motionEnabled; },
    destroy() {
      if (destroyed) return;
      destroyed = true;
      active = false;
      scheduled = false;
      if (frameHandle && typeof cancelAnimationFrame === 'function') cancelAnimationFrame(frameHandle);
      canvas.removeEventListener('pointerdown', onPointerDown);
      canvas.removeEventListener('pointermove', onPointerMove);
      canvas.removeEventListener('pointerup', onPointerUp);
      canvas.removeEventListener('pointercancel', onPointerCancel);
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
      renderer.forceContextLoss?.();
    },
  };
}
