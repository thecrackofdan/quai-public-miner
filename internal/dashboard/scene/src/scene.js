// SPDX-License-Identifier: GPL-3.0-only
import * as THREE from 'three';
import {
  LANES, PULSE_LIMIT, PEER_DOT_LIMIT, WORKER_NODE_LIMIT, connectedWorkers,
} from './model.js';
import { composition, createNetworkVisuals } from './visuals.js';

const PULSE_MS = 900;
const CAMERA_DEFAULT = composition.camera;
const CAMERA_MIN = 4.8;
const QUALITY = {
  low: { desktop: 24, mobile: 20, desktopDpr: 1, mobileDpr: 1, idle: 0 },
  balanced: { desktop: 45, mobile: 30, desktopDpr: 1.5, mobileDpr: 1.25, idle: 12 },
  high: { desktop: 60, mobile: 45, desktopDpr: 2, mobileDpr: 1.5, idle: 18 },
};
const WORLD_CENTER = new THREE.Vector3(...composition.center);
const CAMERA_MAX = 22;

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
    onProject = () => {},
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
  let focusRadius = orbit.radius;
  let focusTheta = orbit.theta;
  let focusPhi = orbit.phi;
  let focusing = false;
  let entry = null;
  let showcase = false;
  let showcaseSpeed = 1;
  let workerLabels = false;
  const projected = new THREE.Vector3();
  const interactive = [];
  let currentPalette = palette;
  const pulseColors = { accepted: '#85dffa', rejected: '#f79875' };
  const glowColor = kind => {
    const rgb = parseCssColor(currentPalette?.[kind === 'accepted' ? '--accent' : '--warn'] || pulseColors[kind]);
    return new THREE.Color(rgb.r, rgb.g, rgb.b);
  };
  const addTarget = (object, kind, index = 0) => {
    object.userData.target = { kind, index };
    interactive.push(object);
    scene.add(object);
    return object;
  };

  const network = createNetworkVisuals(scene, addTarget, WORKER_NODE_LIMIT, PEER_DOT_LIMIT);
  const primeShell = network.core;
  const publicationGates = network.lanes;
  const rings = ['accepted', 'rejected'].map(kind => {
    const material = new THREE.MeshBasicMaterial({
      color:glowColor(kind), transparent:true, opacity:0, side:THREE.DoubleSide, depthWrite:false,
      blending:THREE.AdditiveBlending,
    });
    const mesh = new THREE.Mesh(new THREE.RingGeometry(.982,1,72),material);
    mesh.rotation.x=-Math.PI/2;
    mesh.position.y=-.58;
    mesh.visible=false;
    scene.add(mesh);
    return {kind,mesh,material,progress:1,intensity:0};
  });
  let selectedObject = null;
  let hoveredObject = null;
  const targetOf = object => object?.userData?.target || null;
  const updateSelection = () => {
    network.highlightStation(selectedObject);
    canvas.style.cursor = hoveredObject ? 'pointer' : '';
  };
  const focus = (object, resetOrbit = false) => {
    entry = null;
    const heading = resetOrbit ? CAMERA_DEFAULT.theta : orbit.theta;
    focusTheta = orbit.theta + Math.atan2(Math.sin(heading - orbit.theta), Math.cos(heading - orbit.theta));
    focusPhi = resetOrbit ? CAMERA_DEFAULT.phi : orbit.phi;
    const { kind, index } = targetOf(object) || {};
    if (kind === 'frontier') {
      destination.copy(WORLD_CENTER);
      focusRadius = [5.5, 8.9, 10.7][index];
    } else if (object && kind !== 'peers') {
      destination.copy(object.position);
      focusRadius = kind === 'worker' ? 5.1 : 6.8;
      // A selected relay stays clear of the desktop inspector.
      if (!mobile) destination.addScaledVector(new THREE.Vector3(Math.cos(orbit.theta),0,-Math.sin(orbit.theta)),.85);
    } else {
      destination.copy(WORLD_CENTER);
      focusRadius = CAMERA_DEFAULT.radius;
    }
    focusing = true;
    due = 0;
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

  let previousFrontier = null;
  let sceneTime = 0;
  const applyPalette = next => {
    if (next) currentPalette = next;
    rings.forEach(({kind,material})=>{material.color=glowColor(kind);});
    dirty = true;
    kick();
  };

  const renderState = (data, { stale: isStale = false } = {}) => {
    stale = isStale;
    hasData = Boolean(data) && !isStale;
    if (stale) clearPulses();
    const current = hasData && data.frontier ? { ...data.frontier, pid: data.process_id, uptime: data.uptime_seconds } : null;
    if (motionEnabled && active && current && previousFrontier && current.pid === previousFrontier.pid
      && current.uptime >= previousFrontier.uptime
      && ['prime','region','zone'].every(key => current[key] >= previousFrontier[key])
      && ['prime','region','zone'].some(key => current[key] > previousFrontier[key])) network.markFrontier();
    previousFrontier = current;
    network.update(data,stale);
    const connected = connectedWorkers(data);
    const laneSlots = [0,0,0];
    for (let slot=0; slot<WORKER_NODE_LIMIT; slot++) {
      const item=connected[slot];
      const lane=LANES.findIndex(entry=>entry.stats===item?.worker.algorithm);
      network.setWorker(slot,lane,item?.index,lane<0 ? 0 : laneSlots[lane]++,stale,item?.worker,
        !stale && Boolean(data?.issuance_ready && data?.template_ready?.[lane]));
    }
    network.finishWorkers();
    updateSelection();
    dirty = true;
    kick();
  };

  const pulse = (delta, acceptedByLane = []) => {
    // Reduced motion and Pause motion suppress pulse animation entirely.
    if (!delta || !motionEnabled || !active || stale) return;
    for (const ring of rings) {
      if (delta[ring.kind] > 0) {
        ring.progress = 0;
        ring.intensity = Math.min(0.35 + delta[ring.kind] / PULSE_LIMIT, 1);
        ring.mesh.visible = true;
      }
    }
    for (const {index,increase} of acceptedByLane) {
      const lane=publicationGates[index];
      if (!lane) continue;
      lane.shareAge=0;
      lane.shareStrength=.55+Math.min(increase/PULSE_LIMIT,.44);
      lane.sharePacket.position.copy(lane.link.v3);
      lane.sharePacket.visible=true;
    }
    dirty = true;
    kick();
  };

  const handoff = (lanes = []) => {
    if (!active || !motionEnabled || stale) return;
    for (const index of lanes) {
      const gate = publicationGates[index];
      if (!gate) continue;
      gate.marker.position.copy(gate.link.v0);
      gate.elapsed = 0;
      gate.marker.visible = true;
      gate.tail.visible = quality === 'high';
    }
    kick();
  };
  const clearPulses = () => {
    rings.forEach(ring => { ring.mesh.visible = false; ring.material.opacity = 0; });
    publicationGates.forEach(gate => { gate.marker.visible = false; });
    network.clearTransient();
  };

  const raycaster = new THREE.Raycaster();
  raycaster.params.Line.threshold = .095;
  raycaster.params.Points.threshold = 0.25;
  const pointer = new THREE.Vector2();
  const normal = new THREE.Vector3();
  const pick = event => {
    const rect = canvas.getBoundingClientRect();
    if (!rect.width || !rect.height) return null;
    pointer.set((event.clientX-rect.left)/rect.width*2-1,-(event.clientY-rect.top)/rect.height*2+1);
    raycaster.setFromCamera(pointer,camera);
    const candidates=interactive.filter(object=>object.visible);
    for (const hit of raycaster.intersectObjects(candidates,true)) {
      let object=hit.object;
      while (object && !targetOf(object)) object=object.parent;
      if (!object || (hit.object.isLine && hit.object.material.visible === false)) continue;
      if (object.userData.shellRadius) {
        normal.copy(hit.point).sub(object.position).normalize();
        // Optically clear areas let a click reach the core or relays behind.
        if (Math.abs(normal.dot(raycaster.ray.direction)) > .45) continue;
      }
      return object;
    }
    return null;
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
    entry = null;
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
      const next = pick(event);
      if (hoveredObject !== next) { hoveredObject=next; updateSelection(); }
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
    entry = null;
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
      if (event.key.startsWith('Arrow') || ['+','=','-','_'].includes(event.key)) { focusing = false; entry = null; }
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
    viewportScale = camera.aspect < 1 ? Math.min(1.84, 1.02 / camera.aspect) : 1;
    network.setPixelScale(currentDpr);
    network.setFraming(mobile);
    camera.updateProjectionMatrix();
    dirty = true;
    kick();
  };
  const setQuality = value => {
    if (!Object.hasOwn(QUALITY, value) || destroyed) return;
    quality = value;
    network.setProfile(quality);
    network.setFraming(mobile);
    due = 0;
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
    const auto = (rotating || showcase) && motionEnabled && hasData && !stale;
    const sharesActive = motionEnabled && publicationGates.some(lane=>lane.sharePacket.visible);
    const detailAnimation = motionEnabled && !stale && QUALITY[quality].idle > 0;
    const transient = auto || entry || focusing || ringActive || gatesActive || sharesActive || network.frontierPulse;
    if (!dirty && !transient && !detailAnimation) return;
    const interval = !dirty && !transient && detailAnimation ? 1000 / QUALITY[quality].idle : frameInterval;
    if (!dirty && due && now + .6 < due) { kick(); return; }
    if (!due || now - due > interval) due = now;
    due += interval;
    const dt = previous ? Math.min((now - previous) / 1000, .10) : frameInterval / 1000;
    previous = now;
    if (entry) {
      entry.elapsed+=dt;
      const progress=Math.min(1,entry.elapsed/2.8);
      const eased=progress*progress*(3-2*progress);
      orbit.theta=CAMERA_DEFAULT.theta-.79*(1-eased);
      orbit.phi=CAMERA_DEFAULT.phi-.29*(1-eased);
      orbit.radius=CAMERA_DEFAULT.radius-(mobile ? 3.2 : 4.4)*(1-eased);
      if (progress>=1) entry=null;
    } else if (auto && !focusing) {
      orbit.theta+=dt*(showcase ? .085*showcaseSpeed : .13);
    }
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
        ring.mesh.scale.setScalar(1.8 + ring.progress * 2.12);
        ring.material.opacity = (1 - ring.progress) * .64 * ring.intensity;
      }
    }
    if (gatesActive) {
      publicationGates.forEach((gate, index) => {
        if (!gate.marker.visible) return;
        gate.elapsed += dt / 1.11;
        if (gate.elapsed >= 1) { gate.marker.visible = false; gate.tail.visible = false; return; }
        if (gate.elapsed < .7) gate.link.getPoint(gate.elapsed/.7,gate.marker.position);
        else gate.outward.getPoint((gate.elapsed-.7)/.3,gate.marker.position);
        gate.marker.material.uniforms.strength.value=Math.min(1.7,(1-gate.elapsed)*5);
        if (gate.tail.visible) {
          const trailing=Math.max(0,gate.elapsed-.11);
          if (trailing<.7) gate.link.getPoint(trailing/.7,gate.tail.position);
          else gate.outward.getPoint((trailing-.7)/.3,gate.tail.position);
          gate.tail.material.uniforms.strength.value=(1-gate.elapsed)*.86;
        }
      });
    }
    if (sharesActive) {
      for (const lane of publicationGates) {
        if (!lane.sharePacket.visible) continue;
        lane.shareAge+=dt/1.04;
        if (lane.shareAge>=1) { lane.sharePacket.visible=false; continue; }
        lane.link.getPoint(1-lane.shareAge,lane.sharePacket.position);
        lane.sharePacket.material.uniforms.strength.value=lane.shareStrength*Math.sin(Math.PI*lane.shareAge);
      }
    }
    applyCamera();
    if (workerLabels) {
      const anchors=[];
      for (const anchor of network.workerAnchors()) {
        projected.copy(anchor.position);
        projected.y+=.27;
        projected.project(camera);
        if (projected.z<1 && projected.z>-1 && Math.abs(projected.x)<.92 && Math.abs(projected.y)<.83) {
          anchors.push({ ...anchor, x:(projected.x+1)*width/2, y:(1-projected.y)*height/2, depth:projected.z });
        }
      }
      onProject(anchors);
    }
    if (motionEnabled && !stale) sceneTime+=dt;
    network.tick(sceneTime,dt,camera);
    renderer.render(scene, camera);
    renderCount += 1;
    dirty = false;
    if (transient || detailAnimation) kick();
  };
  applyCamera();
  kick();

  return {
    ok: true,
    renderState,
    pulse,
    handoff,
    setQuality,
    setWorkerLabels(value) {
      workerLabels=Boolean(value);
      if (!workerLabels) onProject([]);
      dirty=true;
      kick();
    },
    setShowcase(value) { showcase=Boolean(value); kick(); },
    setShowcaseSpeed(value) { if (Number.isFinite(value)) showcaseSpeed=THREE.MathUtils.clamp(value,.5,2); },
    playIntro() {
      if (!motionEnabled || !active || destroyed) return;
      focusing=false;
      look.copy(WORLD_CENTER);
      entry={elapsed:0};
      dirty=true;
      kick();
    },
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
        phase: network.phase, atmosphere: network.atmosphere, frontierPulse: network.frontierPulse,
        showcase, showcaseSpeed, stationHighlighted:network.stationHighlighted, intro: Boolean(entry), workerLabels,
        sharePackets: publicationGates.filter(lane=>lane.sharePacket.visible).length,
      };
    },
    setMotion(enabled) {
      motionEnabled = Boolean(enabled);
      if (!motionEnabled) {
        clearPulses();
        if (focusing) finishFocus();
        if (entry) { entry=null; Object.assign(orbit,CAMERA_DEFAULT); look.copy(WORLD_CENTER); }
      }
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
      network.disposeUnused(geometries,materials);
      geometries.forEach(geometry => geometry.dispose());
      materials.forEach(material => material.dispose());
      renderer.dispose?.();
      renderer.forceContextLoss?.();
    },
  };
}
