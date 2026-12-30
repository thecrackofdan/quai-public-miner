// SPDX-License-Identifier: GPL-3.0-only
import * as THREE from 'three';
import { mergeGeometries } from 'three/addons/utils/BufferGeometryUtils.js';

export const art = {
  core: 0x67e1da,
  corona: 0x3ae2ca,
  cloudNear: [16, 85, 93],
  cloudFar: [105, 62, 48],
  gold: 0xffb66f,
  silver: 0x7eb8ae,
  ion: 0xc6fcda,
  tilt: -.60,
};

export const coreVertex = `
  varying vec3 vSurface, vNormal, vView;
  void main() {
    vSurface = normalize(position);
    vec4 view = modelViewMatrix * vec4(position, 1.);
    vNormal = normalize(normalMatrix * normal);
    vView = -view.xyz;
    gl_Position = projectionMatrix * view;
  }
`;

export const plasmaFragment = `
  varying vec3 vSurface, vNormal, vView;
  uniform vec3 tint;
  uniform float time, energy, detail;

  float wave(vec3 p) {
    return sin(p.x + .60*cos(p.z)) * cos(p.y + .47*sin(p.z))
         + .45*sin(p.z*1.71 + .44*cos(p.x));
  }
  vec3 turn(vec3 p, float angle) {
    float c = cos(angle), s = sin(angle);
    return vec3(p.x*c - p.y*s, p.x*s + p.y*c, p.z);
  }
  float filament(float value, float scale) {
    return exp(-abs(value)*scale);
  }
  void main() {
    vec3 p = normalize(vSurface);
    float facing = max(dot(normalize(vNormal),normalize(vView)),0.);
    float rim = pow(1.-facing,2.4);
    float key = smoothstep(-.86,.75,dot(p,normalize(vec3(-.6,.7,.45))));
    vec3 q = turn(p, time*.17)*5.3;
    vec3 r = turn(p.yzx, -time*.113)*8.1;
    float convection = wave(q*.53 + vec3(0.,time*.22,.45));
    q += vec3(wave(r*.58),wave(q.zyx+time*.29),wave(q.yxz-time*.24))*.90;
    float base = wave(q + vec3(time*.24,0.,-time*.17));
    float cloud = smoothstep(-.75,1.14,convection + .41*base);
    float current = filament(base+.18,4.6);
    float arcs = filament(base-.28,13.) * (.3+.7*cloud);
    float braid = 0., sparks = 0.;
    if (detail > 1.5) {
      r += .58*vec3(wave(q.yzx*.83),wave(q.zyx),wave(p*5.1-time*.34));
      float flux = wave(r + vec3(time*.19,-time*.26,0.));
      braid = filament(flux+base*.32,7.7)*smoothstep(-.75,.8,convection);
      float shear = wave(turn(p.zxy,time*.08)*23.4 + r*.47 + time*.44);
      sparks = filament(shear*.72+flux*.5,27.) * smoothstep(.40,.93,braid+arcs*.24);
    }
    vec3 cold = tint * vec3(.31,.52,.81);
    vec3 hot = mix(tint,vec3(.57,.92,1.),.52);
    vec3 lit = mix(cold,tint,.28+.65*cloud) * (.38+.32*key+.26*current);
    lit += hot*(arcs*.55 + braid*.50 + sparks*.62 + rim*.57);
    lit += vec3(.75,.94,1.)*pow(arcs,4.)*(.23+.3*key);
    vec3 final = mix(vec3(.018,.030,.077),lit,energy);
    gl_FragColor = vec4(final,1.);
  }
`;

const quadVertex = `
  varying vec2 point;
  void main() {
    point = uv*2.-1.;
    gl_Position = projectionMatrix * modelViewMatrix * vec4(position,1.);
  }
`;

const coronaFragment = `
  varying vec2 point;
  uniform vec3 tint;
  uniform float time, strength, shell, textureStrength;
  void main(){
    float r = length(point);
    float a = atan(point.y,point.x);
    float drift = sin(9.*a + time*.63) + .43*sin(23.*a-time*.49);
    float ripples = .70+.30*sin(17.*a + 2.7*drift + 9.*r-time*.73);
    float tongue = exp(-max(0.,r-shell)*10.8) * smoothstep(shell*.74,shell*1.10,r);
    float veil = exp(-r*r*4.2) * (1.-smoothstep(.58,1.,r));
    float outline = exp(-abs(r-shell)*26.);
    float fade = 1.-smoothstep(.64,.99,r);
    float density = (veil*.28 + outline*.17 + tongue*(.18+ripples*.27*textureStrength))*fade;
    gl_FragColor = vec4(mix(tint,vec3(.62,.90,1.),outline*.44),density*strength);
  }
`;

export function makeCorona(geometry, size, worldRadius, layers) {
  const material = new THREE.ShaderMaterial({
    vertexShader: quadVertex, fragmentShader: coronaFragment, transparent: true,
    depthWrite: false, blending: THREE.AdditiveBlending,
    uniforms: {
      tint: { value: new THREE.Color(art.corona) }, time: { value: 0 },
      strength: { value: .76 }, shell: { value: worldRadius*2/size },
      textureStrength: { value: layers },
    },
  });
  const mesh = new THREE.Mesh(geometry,material);
  mesh.scale.setScalar(size);
  return mesh;
}

// Draw each segmented deck and its illuminated detail with one mesh per finish.
export function createOrbitDeck(radius, zone, material, emitter) {
  const hull = [], lights = [];
  const count = zone ? 18 : 12;
  const sector = Math.PI*2/count;
  for (let i = 0; i < count; i++) {
    const start = i*sector;
    const length = sector*(i%3 === 0 ? .65 : .86);
    const width = zone ? .133 : .085;
    hull.push(new THREE.RingGeometry(radius-width,radius+width,9,1,start,length)
      .rotateX(-Math.PI/2).translate(0,.029,0));
    for (const wall of [radius-width,radius+width]) {
      hull.push(new THREE.CylinderGeometry(wall,wall,.064,9,1,true,start+Math.PI/2,length));
    }
    for (const offset of [-1,1]) {
      const rim = radius+offset*width;
      lights.push(new THREE.RingGeometry(rim-.008,rim+.008,8,1,start,length)
        .rotateX(-Math.PI/2).translate(0,.037,0));
    }
    const detail = start + length*.56;
    const bracket = new THREE.BoxGeometry(zone ? .15 : .09,.046,width*.94);
    bracket.rotateY(detail).translate(Math.cos(detail)*radius,.047,-Math.sin(detail)*radius);
    hull.push(bracket);
    const beacon = new THREE.BoxGeometry(.055,.027,.038);
    beacon.rotateY(detail).translate(Math.cos(detail)*radius,.081,-Math.sin(detail)*radius);
    lights.push(beacon);
  }
  const group = new THREE.Group();
  for (const [pieces, finish] of [[hull,material],[lights,emitter]]) {
    group.add(new THREE.Mesh(mergeGeometries(pieces),finish));
    pieces.forEach(geometry => geometry.dispose());
  }
  return group;
}

function skyTexture() {
  // Analytic gaseous layers baked once into a small local texture. Rendering
  // the sky adds one cheap texture sample per pixel, even at desktop DPR.
  const width=256, height=128, data=new Uint8Array(width*height*4);
  const wave = (x,y) => Math.sin(x+.8*Math.cos(y))*.52+Math.cos(y*1.7+.49*Math.sin(x))* .48;
  for (let y=0; y<height; y++) {
    for (let x=0; x<width; x++) {
      const a=x/width*Math.PI*2, u=Math.cos(a), v=Math.sin(a), t=y/height;
      const bend=.49+.20*Math.sin(a+.4)+.07*Math.cos(a*2.0);
      const edge=Math.exp(-(((t-bend)*5)**2));
      const folds=wave(u*5+t*14,v*4-t*12)+.35*wave(u*11-t*14,v*12+t*19)
        +.11*wave(u*28+t*28,v*22-t*31);
      const haze=edge * (.17+.83*Math.max(0,folds+.27+.07*wave(v*54,u*56+t*45))**1.45);
      const flare=Math.exp(-(((t-bend+.091)*10)**2))*(.4+.6*Math.max(0,wave(v*6,u*7)));
      const index=(y*width+x)*4;
      for (let channel=0;channel<3;channel++) {
        data[index+channel]=Math.min(255, art.cloudNear[channel]*haze*.46 + art.cloudFar[channel]*flare*.21 + [2,5,11][channel]);
      }
      data[index+3]=255;
    }
  }
  const texture=new THREE.DataTexture(data,width,height);
  texture.colorSpace=THREE.SRGBColorSpace;
  texture.magFilter=THREE.LinearFilter;
  texture.minFilter=THREE.LinearFilter;
  texture.wrapS=THREE.RepeatWrapping;
  texture.needsUpdate=true;
  return texture;
}

export function createSky() {
  const texture=skyTexture();
  const mesh=new THREE.Mesh(new THREE.SphereGeometry(42,32,20),new THREE.MeshBasicMaterial({
    map:texture, side:THREE.BackSide, depthWrite:false, transparent:true, opacity:.80,
    toneMapped:false,
  }));
  mesh.rotation.y=.69;
  mesh.renderOrder=-5;
  return {mesh,texture};
}

export const channelVertex = `
  varying vec2 flow;
  varying vec3 normalView, eye;
  void main() {
    flow = uv;
    vec4 view=modelViewMatrix*vec4(position,1.);
    normalView=normalize(normalMatrix*normal);
    eye=-view.xyz;
    gl_Position=projectionMatrix*view;
  }
`;
const channelFragment = `
  varying vec2 flow;
  varying vec3 normalView, eye;
  uniform vec3 tint;
  uniform float strength, radiant, time;
  void main() {
    float face = abs(dot(normalize(normalView),normalize(eye)));
    float shimmer = .88+.12*sin(flow.x*36.-time*.53);
    float fade = smoothstep(0.,.11,flow.x)*(1.-smoothstep(.90,1.,flow.x));
    vec3 color = mix(tint,vec3(.89,.95,1.),face*(.26-radiant*.2));
    gl_FragColor=vec4(color,shimmer * fade * strength * (.33+.67*face));
  }
`;

export function createChannel(curve,color,wide) {
  return new THREE.Mesh(new THREE.TubeGeometry(curve,48,wide ? .125 : .035,wide ? 6 : 5,false),new THREE.ShaderMaterial({
    vertexShader:channelVertex, fragmentShader:channelFragment,
    transparent:true, depthWrite:false, blending:THREE.AdditiveBlending, side:THREE.FrontSide,
    uniforms:{
      tint:{value:new THREE.Color(color)}, strength:{value:wide ? .20 : .74},
      radiant:{value:Number(wide)}, time:{value:0},
    },
  }));
}
