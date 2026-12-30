// SPDX-License-Identifier: GPL-3.0-only
import * as THREE from 'three';
import { mergeGeometries } from 'three/addons/utils/BufferGeometryUtils.js';
import { art, plasmaFragment, coreVertex, makeCorona, createOrbitDeck, createSky, createChannel } from './spectacle.js';

export const composition = {
  camera: { theta: .66, phi: 1.065, radius: 13.25 },
  center: [0, -.23, 0],
  // Azimuth, elevation and radius of each lane's relay, in lane order.
  relays: [[-.67, .4, 4.12], [1.61, -1.84, 4.12], [2.76, 2.56, 3.64]],
  orbit: [.60, -.09, -.34],
  zoneRadius: 3.03,
};

const sphereVertex = `
  varying vec3 surface, normalView, eye;
  void main() {
    surface = normalize(position);
    vec4 view = modelViewMatrix * vec4(position, 1.);
    normalView = normalize(normalMatrix * normal);
    eye = -view.xyz;
    gl_Position = projectionMatrix * view;
  }`;

const coreFragment = `
  varying vec3 surface, normalView, eye;
  uniform vec3 tint;
  uniform float time, energy, detail;
  float wave(vec3 p) {
    return sin(p.x + .58*cos(p.z)) * cos(p.y + .44*sin(p.z))
       + .38*sin(p.z*1.7 + .43*cos(p.x));
  }
  void main() {
    vec3 p = normalize(surface);
    vec3 q = p * (4.1 + detail * 1.12);
    float turn = time * .17;
    q.xy = mat2(cos(turn), -sin(turn), sin(turn), cos(turn)) * q.xy;
    q += .43 * vec3(wave(q.zyx*.85 + time*.16), wave(q.xzy-time*.21), wave(q.yxz*.67));
    float envelope = wave(p.zxy*2.2 + vec3(.2, time*.15, .4));
    vec3 drift = vec3(wave(q.zyx*1.28),wave(q.yxz*1.06),wave(q.xzy*.89));
    float folds = wave(q*1.64 + drift*.92 + vec3(time*.28, 0., -time*.2));
    if (detail > .5) folds += .24 * wave(q.yzx*2.6 - time*.11);
    if (detail > 1.5) folds += .105 * wave(q.zxy*5.2 + time*.16);
    float seam = exp(-abs(folds + .19)*5.3);
    float filament = exp(-abs(folds - .28)*13.) * smoothstep(-.75,.20,envelope);
    float cloud = smoothstep(-.9,1.1, envelope + drift.x*.32);
    float facing = max(dot(normalize(normalView),normalize(eye)),0.);
    float rim = pow(1.-facing, 2.25);
    float daylight = .33 + .67 * smoothstep(-.8, .7, dot(p, normalize(vec3(-.63,.83,.27))));
    vec3 dark = vec3(.019,.033,.079);
    vec3 icy = vec3(.30,.86,1.);
    vec3 luminous = mix(tint, tint*icy*1.36, cloud*.73) * (.24 + .38*cloud + .50*seam + .23*filament);
    vec3 white = vec3(.69,.97,1.) * pow(seam,2.5) * (.20 + detail*.045) * cloud;
    vec3 result = mix(dark,luminous+white,energy*(.58+.42*daylight));
    result += tint * (.39*rim*energy);
    gl_FragColor = vec4(result,1.);
  }`;

const shellFragment = `
  varying vec3 surface, normalView, eye;
  uniform vec3 tint;
  uniform float energy, detail, outer;
  void main(){
    vec3 p=normalize(surface);
    float f=1.-max(dot(normalize(normalView),normalize(eye)),0.);
    float rim=pow(f,outer > .5 ? 3.6 : 2.65);
    vec3 pole=normalize(vec3(-.55,.65,.36));
    float light=.40+.60*smoothstep(-.8,.7,dot(p,pole));
    float band=exp(-abs(dot(p,normalize(vec3(.38,1.,-.3))))*11.);
    float facet=detail > .5 ? .35 + .65*pow(.5+.5*cos(atan(p.z,p.x)*23.),9.) : .4;
    float alpha=(rim*.59*light + band*facet*.10 + .012) * energy;
    vec3 color=mix(tint*.6, vec3(.70,.92,1.), rim*.43);
    gl_FragColor=vec4(color,alpha);
  }`;

const spriteVertex = `
  varying vec2 coord;
  void main(){coord=uv*2.-1.;gl_Position=projectionMatrix*modelViewMatrix*vec4(position,1.);}
`;
const glowFragment = `
  varying vec2 coord;
  uniform vec3 tint;
  uniform float strength, band;
  void main(){
    float r=length(coord);
    float falloff = exp(-r*r*8.) * (1.-smoothstep(.57,1.,r));
    float center=exp(-r*r*38.);
    gl_FragColor=vec4(tint*(.82+.18*center),(falloff*.58+center*band*.42)*strength);
  }
`;

const dotsVertex = `
  attribute float weight;
  varying float intensity;
  uniform float scale, time, dust;
  void main() {
    vec3 point=position;
    point.y += dust*.08*sin(time*.18+position.x+position.z);
    vec4 view=modelViewMatrix*vec4(point,1.);
    intensity=weight;
    gl_PointSize=clamp(scale*weight/max(2.,-view.z),1.,24.);
    gl_Position=projectionMatrix*view;
  }
`;
const dotsFragment = `
  uniform vec3 tint;
  uniform float opacity, dust;
  varying float intensity;
  void main(){
    float r=length(gl_PointCoord-.5)*2.;
    float falloff=exp(-r*r*5.)*(1.-smoothstep(.62,1.,r));
    gl_FragColor = vec4(mix(tint,vec3(.84,.95,1.),(1.-dust)*exp(-r*r*15.)),falloff*opacity*intensity);
  }
`;

const spherical = (azimuth, height, radius) => new THREE.Vector3(
  Math.sin(azimuth) * radius, height, Math.cos(azimuth) * radius,
);
const palette = [0xffc476, 0x5bdaff, 0xba91ff];
const states = {
  startup: { tint: 0x809bbf, energy: .44, shell: .55 },
  mining: { tint: art.core, energy: .96, shell: 1 },
  verification: { tint: 0xe2a666, energy: .76, shell: .77 },
  recovery: { tint: 0xb497ef, energy: .81, shell: .86 },
  offline: { tint: 0x6584a4, energy: .42, shell: .43 },
};

export function visualState(data, stale) {
  if (stale) return 'offline';
  if (data?.status === 'fresh_bootstrap') return 'recovery';
  if (!data || data.status === 'startup') return 'startup';
  return data.issuance_ready ? 'mining' : 'verification';
}

function layeredGeometry(parts) {
  const pieces = parts.map(([geometry, x, y, z]) => geometry.translate(x, y, z));
  const geometry = mergeGeometries(pieces);
  pieces.forEach(piece => piece.dispose());
  return geometry;
}

function stationGeometry(detailed, worker) {
  const box = (x,y,z) => new THREE.BoxGeometry(x,y,z);
  const drum = (top, base, height, sides) => new THREE.CylinderGeometry(top,base,height,detailed ? sides : Math.min(sides,8));
  const rim = (radius,thickness) => new THREE.TorusGeometry(radius,thickness,4,detailed ? 24 : 12).rotateX(-Math.PI/2);
  const body = worker
    ? [[box(.31,.13,.36),0,0,0], [drum(.072,.09,.12,8),0,.103,0],
      [box(.20,.029,.22),-.245,0,0], [box(.20,.029,.22),.245,0,0]]
    : [[drum(.33,.45,.17,16),0,0,0], [drum(.24,.32,.16,16),0,.11,0], [drum(.18,.18,.034,16),0,.197,0],
      [drum(.18,.33,.15,16),0,-.16,0], [box(.94,.075,.22),0,-.061,0]];
  const light = worker
    ? [[box(.22,.031,.025),0,.027,.183], [box(.14,.021,.148),-.25,.023,0],
      [box(.14,.021,.148),.25,.023,0], [drum(.038,.038,.022,8),0,.173,0]]
    : [[rim(.219,.012),0,.201,0], [drum(.108,.137,.026,16),0,.224,0], [rim(.412,.013),0,.024,0],
      [box(.14,.035,.174),-.421,-.02,0], [box(.14,.035,.174),.421,-.02,0]];
  if (detailed && worker) {
    body.push([box(.35,.026,.045),0,-.084,.1],[box(.35,.026,.045),0,-.084,-.1],
      [box(.12,.075,.084),0,.042,.204],[drum(.018,.028,.13,6),0,.184,-.084]);
    light.push([box(.069,.012,.020),0,.084,.21],[box(.037,.027,.027),0,.254,-.084]);
    for (const side of [-1,1]) {
      for (const z of [-.067,0,.067]) body.push([box(.19,.012,.011),side*.25,.04,z]);
    }
  }
  if (detailed && !worker) {
    for (const side of [-1,1]) {
      body.push([box(.18,.17,.13),side*.35,.015,0],[box(.039,.23,.045),side*.28,.19,0],
        [box(.087,.057,.29),side*.40,-.078,0]);
      light.push([box(.027,.024,.16),side*.441,-.058,0]);
      light.push([box(.038,.026,.044),side*.28,.314,0]);
    }
  }
  return { body: layeredGeometry(body), light: layeredGeometry(light) };
}

function tracks(push, angle, length, radius, y, segments) {
  for (let i = 0; i < segments; i++) {
    for (const part of [i, i+1]) {
      const a = angle + part * length / segments;
      push(Math.sin(a)*radius,y,Math.cos(a)*radius);
    }
  }
}

function orbitDetail(radius, zone, segments) {
  const positions = [];
  const push = (...values) => positions.push(...values);
  const sectors = zone ? 5 : 3;
  for (let step = 0; step < sectors; step++) {
    const angle = step * Math.PI * 2 / sectors;
    const length = Math.PI * (zone ? .33 : .44);
    tracks(push, angle, length, radius, 0, segments);
    tracks(push, angle+.05, length-.09, radius+(zone ? .11 : .065), 0, segments);
    for (let j = 1; j < segments; j += 2) {
      const a = angle + j*length/segments;
      const end = radius + (j%5 === 1 ? .22 : .11);
      push(Math.sin(a)*radius,0,Math.cos(a)*radius, Math.sin(a)*end,0,Math.cos(a)*end);
    }
  }
  const geometry = new THREE.BufferGeometry();
  geometry.setAttribute('position',new THREE.Float32BufferAttribute(positions,3));
  return geometry;
}

function buildDots(count, dust) {
  const positions = [];
  const weights = [];
  const golden = Math.PI * (3-Math.sqrt(5));
  for (let i=0; i<count; i++) {
    const factor = (i+.5)/count;
    const phi = golden*i;
    const radius = dust ? 2.6 + 10*((i*71%count)/count) : 4.6 + .94 * Math.sin(i*4.1)**2;
    const y = dust ? (factor-.5)*10 : (factor-.5)*4.55;
    positions.push(Math.sin(phi)*radius,y,Math.cos(phi)*radius);
    weights.push(dust ? .29 + .49 * Math.sin(i*1.83)**2 : .75 + .27 * Math.sin(i*1.83)**2);
  }
  const geometry = new THREE.BufferGeometry();
  geometry.setAttribute('position',new THREE.Float32BufferAttribute(positions,3));
  geometry.setAttribute('weight',new THREE.Float32BufferAttribute(weights,1));
  geometry.setDrawRange(0,0);
  const material = new THREE.ShaderMaterial({
    transparent: true, blending: THREE.AdditiveBlending, depthWrite: false,
    vertexShader: dotsVertex, fragmentShader: dotsFragment,
    uniforms: {
      tint: {value: new THREE.Color(dust ? 0x6d9ed4 : 0xafdfff)},
      opacity: {value: dust ? .29 : .76}, scale: {value: dust ? 64 : 110},
      dust: {value: Number(dust)}, time: {value: 0},
    },
  });
  return new THREE.Points(geometry,material);
}

export function createNetworkVisuals(scene, target, workerLimit, peerLimit) {
  const spare = new Set();
  const share = geometry => { spare.add(geometry); return geometry; };
  const lowSphere = share(new THREE.SphereGeometry(1,20,12));
  const smoothSphere = share(new THREE.SphereGeometry(1,36,24));
  const highSphere = share(new THREE.SphereGeometry(1,48,32));
  const unitPlane = new THREE.PlaneGeometry(1,1);
  const core = target(new THREE.Mesh(smoothSphere, new THREE.ShaderMaterial({
    vertexShader: sphereVertex, fragmentShader: coreFragment,
    uniforms: { tint: {value: new THREE.Color()}, time: {value:0}, energy: {value:.5}, detail: {value:1} },
  })),'frontier',0);
  const coreClassic = core.material;
  const coreRadiant = new THREE.ShaderMaterial({
    vertexShader: coreVertex, fragmentShader: plasmaFragment, uniforms: coreClassic.uniforms,
  });
  core.scale.setScalar(1.03);
  const shells = [1.63,2.55].map((radius,index) => {
    const mesh = target(new THREE.Mesh(smoothSphere,new THREE.ShaderMaterial({
      vertexShader: sphereVertex, fragmentShader: shellFragment, transparent: true, depthWrite: false,
      blending: THREE.AdditiveBlending,
      uniforms: { tint: {value: new THREE.Color(index ? 0x78aad8 : 0x83ddff)}, energy: {value:.6},
        detail: {value:1}, outer: {value:index} },
    })), 'frontier', index+1);
    mesh.scale.setScalar(radius);
    mesh.userData.shellRadius=radius;
    return mesh;
  });
  const regionTrack = target(new THREE.LineSegments(orbitDetail(1.75,false,32),
    new THREE.LineBasicMaterial({ color:0x81cfff, transparent:true, opacity:.65 })), 'frontier',1);
  regionTrack.rotation.set(.35, .14, -.41);
  const zoneTrack = target(new THREE.LineSegments(orbitDetail(composition.zoneRadius,true,34),
    new THREE.LineBasicMaterial({ color:0x789bcc, transparent:true, opacity:.65 })), 'frontier',2);
  zoneTrack.rotation.set(...composition.orbit);
  const orbitMetal = new THREE.MeshStandardMaterial({
    color: art.silver, metalness: .69, roughness: .33, side: THREE.DoubleSide,
  });
  const orbitGold = new THREE.MeshStandardMaterial({
    color: art.gold, metalness: .71, roughness: .29, side: THREE.DoubleSide,
  });
  const orbitLight = new THREE.MeshBasicMaterial({ color: art.ion, side: THREE.DoubleSide });
  const orbitWarm = new THREE.MeshBasicMaterial({ color: art.gold, side: THREE.DoubleSide });
  const decks = [
    createOrbitDeck(1.79,false,orbitMetal,orbitLight),
    createOrbitDeck(2.02,false,orbitMetal,orbitLight),
    createOrbitDeck(composition.zoneRadius,true,orbitGold,orbitWarm),
    createOrbitDeck(composition.zoneRadius+.17,true,orbitMetal,orbitLight),
  ];
  const mounting = [
    new THREE.Euler(.53,.12,art.tilt),
    new THREE.Euler(.37,-.39,-.91),
    new THREE.Euler(...composition.orbit),
    new THREE.Euler(-.12,.19,-.33),
  ].map(euler=>new THREE.Quaternion().setFromEuler(euler));
  const spin = new THREE.Quaternion();
  const orbitAxis = new THREE.Vector3(0,1,0);
  decks.forEach((deck,index)=>{
    if (index%2===0) target(deck,'frontier',index===0 ? 1 : 2);
    else scene.add(deck);
  });
  const checkpoints = [];
  const r = composition.zoneRadius+.06;
  for (let i=0; i<5; i++) {
    const a = i * Math.PI * 2/5+.58;
    checkpoints.push(Math.sin(a)*r,0,Math.cos(a)*r);
  }
  const badgeGeometry = new THREE.BufferGeometry();
  badgeGeometry.setAttribute('position',new THREE.Float32BufferAttribute(checkpoints,3));
  const badges = new THREE.Points(badgeGeometry,new THREE.PointsMaterial({
    color:0x9ee8fe, size:.083, transparent:true, opacity:.8, depthWrite:false,
  }));
  zoneTrack.add(badges);
  const dust = buildDots(150, true);
  const stars = buildDots(240, true);
  stars.scale.setScalar(2.28);
  stars.material.uniforms.opacity.value=.53;
  stars.geometry.setDrawRange(0,240);
  const sky = createSky();
  scene.add(sky.mesh,stars,dust);
  const peers = target(buildDots(peerLimit,false),'peers');
  const glows = [];
  const makeGlow = (color,size,band) => {
    const glow = new THREE.Mesh(unitPlane,new THREE.ShaderMaterial({
      transparent:true, depthWrite:false, blending: THREE.AdditiveBlending,
      vertexShader:spriteVertex, fragmentShader:glowFragment,
      uniforms:{ tint:{value:new THREE.Color(color)},strength:{value:1},band:{value:band} },
    }));
    glow.scale.setScalar(size);
    scene.add(glow);
    glows.push(glow);
    return glow;
  };
  const coreHalo = makeCorona(unitPlane,8.3,1.14,.34);
  const coreBloom = makeCorona(unitPlane,6.1,1.2,1);
  glows.push(coreHalo,coreBloom);
  scene.add(coreHalo,coreBloom);
  // The secondary bloom layer follows only emissive sources, avoiding a
  // screen-wide pass and keeping labels and dim shell detail legible.
  const kit = [false,true].map(worker => {
    const low = stationGeometry(false,worker);
    const high = stationGeometry(true,worker);
    [low.body,low.light,high.body,high.light].forEach(share);
    return {low,high};
  });
  const hullMaterial = new THREE.MeshStandardMaterial({
    color:0x637994, metalness:.63, roughness:.32,
  });
  const station = (kind, index, worker) => {
    const geometries = kit[Number(worker)];
    const root = target(new THREE.Group(),kind,index);
    const body = new THREE.Mesh(geometries.high.body,hullMaterial);
    const panel = new THREE.Mesh(geometries.high.light,new THREE.MeshBasicMaterial());
    root.add(body,panel);
    return { root,body,panel,geometries };
  };

  const lanes = composition.relays.map(([azimuth,height,radius],index) => {
    const color = palette[index];
    const relay = station('lane',index,false);
    const origin = spherical(azimuth-.36, (height<0 ? -.61 : .78), 1.69);
    const hinge = spherical(azimuth+.24, height*.84 - .36, 2.74);
    const endpoint = spherical(azimuth,height,radius);
    relay.root.position.copy(endpoint);
    relay.root.scale.setScalar(1.14);
    relay.root.rotation.set(.13,index === 0 ? -.3 : azimuth+.55,.075*(index-1));
    relay.panel.material.color.setHex(color);
    const gate = station('publication',index,false);
    const gateway = spherical(azimuth+.19,height+.1,radius+.57);
    gate.root.position.copy(gateway);
    gate.root.scale.setScalar(.57);
    gate.root.rotation.y=azimuth;
    gate.panel.material.color.setHex(color);

    const link = new THREE.CubicBezierCurve3(origin, origin.clone().multiplyScalar(1.14).add(new THREE.Vector3(0,.34,0)),hinge,endpoint);
    const outward = new THREE.QuadraticBezierCurve3(endpoint, endpoint.clone().lerp(gateway,.48).add(new THREE.Vector3(0,.11,0)),gateway);
    const makePath = points => new THREE.BufferGeometry().setFromPoints(points);
    const pathMaterial=new THREE.LineBasicMaterial({color,transparent:true,opacity:.65});
    const path = new THREE.Line(makePath(link.getPoints(62)),pathMaterial);
    const conduit = createChannel(link,color,false);
    const overspill = createChannel(link,color,true);
    const branch = new THREE.Line(makePath(outward.getPoints(24)),new THREE.LineBasicMaterial({color,transparent:true,opacity:.49}));
    const halo = makeGlow(color,1.98,.34);
    halo.position.copy(endpoint);
    const marker = makeGlow(color,.69,.94);
    const tail = makeGlow(color,.4,.63);
    const sharePacket = makeGlow(color,.41,.70);
    tail.visible=false;
    sharePacket.visible=false;
    marker.visible=false;
    marker.material.uniforms.strength.value=1.22;
    scene.add(path,branch,conduit,overspill);
    return {relay,gate,halo,marker,tail,sharePacket,path,branch,conduit,overspill,link,outward,
      azimuth,height,radius,elapsed:0,shareAge:0,shareStrength:0};
  });

  const workers = Array.from({length:workerLimit},(_,index) => {
    const entry = station('worker',index,true);
    entry.root.visible=false;
    return entry;
  });

  const workerSegments = 8;
  const linksGeometry = new THREE.BufferGeometry();
  const positions = new THREE.BufferAttribute(new Float32Array(workerLimit * workerSegments * 6),3);
  const colors = new THREE.BufferAttribute(new Float32Array(workerLimit * workerSegments * 6),3);
  linksGeometry.setAttribute('position',positions.setUsage(THREE.DynamicDrawUsage));
  linksGeometry.setAttribute('color',colors.setUsage(THREE.DynamicDrawUsage));
  linksGeometry.setDrawRange(0,0);
  const links = new THREE.LineSegments(linksGeometry,new THREE.LineBasicMaterial({
    vertexColors:true,transparent:true,opacity:.46,depthWrite:false,
  }));
  links.frustumCulled=false;
  scene.add(links);
  const workerPath = new THREE.QuadraticBezierCurve3();
  const workerPoint = new THREE.Vector3();
  const wireTint = new THREE.Color();
  let linkVertices = 0;

  const lighting = new THREE.DirectionalLight(0xccedff,2.45);
  lighting.position.set(-5,7,3.6);
  const rim = new THREE.DirectionalLight(0x8c90ff,1.15);
  rim.position.set(1,4,-5);
  scene.add(lighting,rim,new THREE.HemisphereLight(0x97adc6,0x182339,1.35));

  const frontierPulse = new THREE.LineLoop(new THREE.BufferGeometry().setFromPoints(
    Array.from({length:96},(_,i)=>spherical(i/96*Math.PI*2,0,1))),
    new THREE.LineBasicMaterial({color:0xb1ebff,transparent:true,opacity:0}));
  frontierPulse.rotation.copy(zoneTrack.rotation);
  frontierPulse.visible=false;
  scene.add(frontierPulse);
  const selector = new THREE.Mesh(new THREE.RingGeometry(.60,.625,48),new THREE.MeshBasicMaterial({
    color:0xe4faff,transparent:true,opacity:.94,depthWrite:false,side:THREE.DoubleSide,
    blending:THREE.AdditiveBlending,
  }));
  selector.rotation.x=-Math.PI/2;
  selector.visible=false;
  scene.add(selector);
  let verificationAge = 1;
  let phase = 'startup';
  let qualityName = 'balanced';
  let frameScale = 1;

  return {
    core, lanes,
    highlightStation(object) {
      const kind=object?.userData.target?.kind;
      selector.visible=Boolean(object?.visible && (kind==='worker' || kind==='lane' || kind==='publication'));
      if (!selector.visible) return;
      selector.position.copy(object.position).y-=.19;
      selector.scale.setScalar(kind==='lane' ? 1.08 : .67);
    },
    get stationHighlighted() { return selector.visible; },
    setProfile(name) {
      qualityName=name;
      const low = name === 'low';
      const high = name === 'high';
      core.material = high ? coreRadiant : coreClassic;
      sky.mesh.visible=high;
      stars.visible=high;
      decks.forEach((deck,index)=>{deck.visible=high || (!low && index%2===0);});
      regionTrack.visible=low;
      regionTrack.material.visible=low;
      zoneTrack.material.visible=!high;
      [core,...shells].forEach(mesh=>{mesh.geometry=low ? lowSphere : name==='high' ? highSphere : smoothSphere; mesh.material.uniforms.detail.value=low ? 0 : name==='high' ? 2 : 1;});
      coreHalo.visible=!low;
      coreBloom.visible=name==='high';
      dust.visible=!low;
      dust.geometry.setDrawRange(0,name==='high'?150:62);
      lanes.forEach(lane=>{
        lane.halo.visible=high;
        lane.branch.visible=!low;
        lane.conduit.visible=!low;
        lane.overspill.visible=high;
      });
      links.visible=!low;
      [...workers,...lanes.flatMap(({relay,gate})=>[relay,gate])].forEach(entry=>{
        const set=low ? entry.geometries.low : entry.geometries.high;
        entry.body.geometry=set.body;
        entry.panel.geometry=set.light;
      });
    },
    update(data, stale) {
      phase=visualState(data,stale);
      linkVertices=0;
      links.material.opacity=stale ? .19 : .42;
      const mood=states[phase];
      core.material.uniforms.tint.value.setHex(mood.tint);
      core.material.uniforms.energy.value=mood.energy;
      shells.forEach(({material})=>{material.uniforms.energy.value=mood.shell;});
      coreHalo.material.uniforms.strength.value=mood.energy*.88;
      coreBloom.material.uniforms.strength.value=mood.energy*.91;
      coreBloom.material.uniforms.tint.value.setHex(mood.tint);
      orbitLight.color.setHex(art.ion).multiplyScalar(mood.shell);
      orbitWarm.color.setHex(art.gold).multiplyScalar(mood.shell);
      peers.geometry.setDrawRange(0,Math.max(0,Math.min(peerLimit,data?.peer_count || 0)));
      peers.visible=Boolean(data);
      peers.material.uniforms.opacity.value=stale?.44:.9;
      regionTrack.material.opacity=mood.shell*.7;
      zoneTrack.material.opacity=(data?.frontier ? .8 : .47)*mood.shell;
      badges.visible=Boolean(data?.frontier);
      badges.material.opacity=stale?.31:.88;
      for (let index=0; index<lanes.length; index++) {
        const lane=lanes[index];
        const strength=stale ? .42 : data?.template_ready?.[index] ? 1 : .45;
        lane.path.material.opacity=.69*strength;
        lane.branch.material.opacity=.55*strength;
        lane.conduit.material.uniforms.strength.value=.84*strength;
        lane.overspill.material.uniforms.strength.value=.29*strength;
        lane.relay.panel.material.color.setHex(palette[index]).multiplyScalar(strength);
        lane.gate.panel.material.color.setHex(palette[index]).multiplyScalar(data?.publication_mode==='off' ? .27 : strength*.8);
        lane.halo.material.uniforms.strength.value=strength*.48;
      }
    },
    setWorker(slot,lane,index,ordinal,stale,worker,ready) {
      const entry=workers[slot];
      entry.root.visible=lane>=0;
      if (!entry.root.visible) return;
      entry.root.userData.target.index=index;
      entry.label = { worker, ready, lane, index, stale };
      const assembly=lanes[lane];
      const row=Math.floor(ordinal/4);
      const spread=[-.27,.28,-.41,.42][ordinal%4];
      entry.root.position.copy(spherical(assembly.azimuth+spread,assembly.height+.27+(ordinal%2)*.36 + row*.31,assembly.radius+.34+(ordinal%2)*.19 + row*.28));
      entry.root.rotation.set(.18,assembly.azimuth+.35,-.11);
      entry.root.scale.setScalar(1.13);
      entry.panel.material.color.setHex(palette[lane]).multiplyScalar(stale ? .45 : .9);
      workerPath.v0.copy(assembly.relay.root.position).y+=.05;
      workerPath.v2.copy(entry.root.position);
      workerPath.v1.lerpVectors(workerPath.v0,workerPath.v2,.53).y-=.21;
      wireTint.setHex(palette[lane]);
      for (let segment=0;segment<workerSegments;segment++) {
        for (let end=0;end<2;end++) {
          workerPath.getPoint((segment+end)/workerSegments,workerPoint);
          positions.setXYZ(linkVertices,workerPoint.x,workerPoint.y,workerPoint.z);
          colors.setXYZ(linkVertices++,wireTint.r,wireTint.g,wireTint.b);
        }
      }
    },
    finishWorkers() {
      linksGeometry.setDrawRange(0,linkVertices);
      positions.needsUpdate=true;
      colors.needsUpdate=true;
    },
    setFraming(mobile) {
      frameScale=qualityName==='high' ? (mobile ? 1.16 : 1.225) : qualityName==='balanced' ? (mobile ? 1.08 : 1.14) : 1.04;
      core.scale.setScalar(1.03*frameScale);
      shells.forEach(mesh=>mesh.scale.setScalar(mesh.userData.shellRadius*frameScale));
      [regionTrack,zoneTrack,...decks].forEach(mesh=>mesh.scale.setScalar(frameScale));
    },
    workerAnchors() {
      return workers.filter(entry=>entry.root.visible).map(entry=>({ ...entry.label, position:entry.root.position }));
    },
    markFrontier() {
      verificationAge=0;
      frontierPulse.visible=true;
    },
    clearTransient() {
      frontierPulse.visible=false;
      verificationAge=1;
      for (const lane of lanes) {
        lane.sharePacket.visible=false;
        lane.tail.visible=false;
      }
    },
    tick(time, delta, camera) {
      // Local atmospheric motion is independent of miner events.
      core.material.uniforms.time.value=time;
      dust.material.uniforms.time.value=time;
      coreHalo.material.uniforms.time.value=time*.67;
      coreBloom.material.uniforms.time.value=time;
      decks.forEach((deck,index)=>{
        spin.setFromAxisAngle(orbitAxis,time*[.045,-.061,-.032,.027][index]);
        deck.quaternion.copy(mounting[index]).multiply(spin);
      });
      for (const lane of lanes) {
        lane.conduit.material.uniforms.time.value=time;
        lane.overspill.material.uniforms.time.value=time;
      }
      glows.forEach(glow=>{if(glow.visible) glow.quaternion.copy(camera.quaternion);});
      if (frontierPulse.visible) {
        verificationAge+=delta/1.05;
        frontierPulse.visible=verificationAge<1;
        frontierPulse.scale.setScalar(composition.zoneRadius*frameScale + verificationAge*.58);
        frontierPulse.material.opacity=Math.max(0,(1-verificationAge)*.82);
      }
    },
    setPixelScale(dpr) {
      peers.material.uniforms.scale.value=142*dpr;
      dust.material.uniforms.scale.value=73*dpr;
      stars.material.uniforms.scale.value=107*dpr;
    },
    get phase() {return phase;},
    get atmosphere() {return qualityName==='low' ? 0 : dust.geometry.drawRange.count;},
    get frontierPulse() {return frontierPulse.visible;},
    disposeUnused(geometries,materials) {
      for (const geometry of spare) geometries.add(geometry);
      materials.add(coreClassic);
      materials.add(coreRadiant);
      sky.texture.dispose();
    },
  };
}
