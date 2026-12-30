// SPDX-License-Identifier: GPL-3.0-only
// Pure telemetry-to-scene mapping. No network, DOM, or WebGL dependencies.

export const PULSE_LIMIT = 24;
export const PEER_DOT_LIMIT = 24;
export const WORKER_NODE_LIMIT = 12;
export const LEDGER_BLOCK_LIMIT = 8;
export const REFUSAL_BAR_LIMIT = 5;

export const LANES = Object.freeze([
  { name: 'SHA-BCH', stats: 'sha256', wire: 'SHA_BCH', color: 'sha' },
  { name: 'Scrypt', stats: 'scrypt', wire: 'Scrypt', color: 'scrypt' },
  { name: 'KawPoW', stats: 'kawpow', wire: 'Kawpow', color: 'kawpow' },
]);

const integer = new Intl.NumberFormat('en-US', { maximumFractionDigits: 0 });
const decimal = new Intl.NumberFormat('en-US', { maximumFractionDigits: 2 });
const precise = new Intl.NumberFormat('en-US', { maximumSignificantDigits: 9 });
const safeNumber = value => Number.isFinite(Number(value)) ? Number(value) : 0;
export const count = value => integer.format(safeNumber(value));
export const shortHash = value => typeof value === 'string' && value.length > 20 ? `${value.slice(0, 10)}…${value.slice(-6)}` : value || '—';

export function formatRate(value) {
  const rate = safeNumber(value);
  if (!rate) return '—';
  for (const [size, unit] of [[1e12, 'TH/s'], [1e9, 'GH/s'], [1e6, 'MH/s'], [1e3, 'kH/s']]) {
    if (rate >= size) return `${decimal.format(rate / size)} ${unit}`;
  }
  return `${decimal.format(rate)} H/s`;
}

export function formatPercent(part, total) {
  return total ? `${decimal.format(100 * safeNumber(part) / safeNumber(total))}%` : '—';
}

export function aggregateTotals(totals) {
  let accepted = 0;
  let rejected = 0;
  for (const row of Object.values(totals || {})) {
    accepted += safeNumber(row.accepted);
    rejected += safeNumber(row.rejected);
  }
  return { accepted, rejected };
}

// First observation establishes a baseline. Counter decreases re-baseline as a
// process reset; visual pulses are always aggregate and capped.
export function createPulseEngine(limit = PULSE_LIMIT) {
  let baseline = null;
  return {
    get baseline() { return baseline && { ...baseline }; },
    update(totals) {
      const next = aggregateTotals(totals);
      if (!baseline || next.accepted < baseline.accepted || next.rejected < baseline.rejected) {
        baseline = next;
        return null;
      }
      const delta = {
        accepted: Math.min(next.accepted - baseline.accepted, limit),
        rejected: Math.min(next.rejected - baseline.rejected, limit),
      };
      baseline = next;
      return delta.accepted || delta.rejected ? delta : null;
    },
  };
}

// Re-baseline after a transport gap, process restart or a counter reset.
// A handoff is an observed published record with a serialized identity.
export function createSceneTelemetry() {
  let previous = null;
  const shares = createPulseEngine();
  return payload => {
    const data = payload?.data;
    if (payload?.state !== 'online' || !data || ['shutdown', 'shutting_down'].includes(data.status)) {
      previous = null;
      return {};
    }
    const totals = aggregateTotals(data.totals);
    const published = new Map();
    for (const record of data.activity || []) {
      if (record.outcome !== 'published' || !record.workshare) continue;
      const lane = LANES.findIndex(entry => entry.wire === record.algorithm);
      if (lane < 0) continue;
      published.set(record.workshare, lane);
    }
    const sameProcess = previous && data.process_id === previous.pid
      && data.uptime_seconds >= previous.uptime
      && totals.accepted >= previous.totals.accepted && totals.rejected >= previous.totals.rejected;
    const delta = shares.update(data.totals);
    const handoffs = sameProcess
      ? [...new Set([...published].filter(([identity]) => !previous.published.has(identity)).map(([, lane]) => lane))]
      : [];
    const laneCounts = LANES.map(lane => safeNumber(data.totals?.[lane.stats]?.accepted));
    const acceptedByLane = sameProcess && delta?.accepted
      ? laneCounts.flatMap((count,index) => {
        const increase = Math.min(count-previous.laneCounts[index],PULSE_LIMIT);
        return increase > 0 ? [{ index, increase }] : [];
      }) : [];
    previous = { pid: data.process_id, uptime: data.uptime_seconds, totals, published, laneCounts };
    return { delta: sameProcess ? delta : null, handoffs, ...(acceptedByLane.length && { acceptedByLane }) };
  };
}

export function connectedWorkers(data) {
  return (data?.workers || []).map((worker, index) => ({ worker, index }))
    .filter(({ worker }) => worker.connection_status === 'connected');
}

const frontierValue = value => Number.isFinite(value) ? integer.format(value) : '—';

export function formatSceneReadout(data, state) {
  if (!data) return state === 'offline' ? 'Telemetry offline — no snapshot yet' : 'Connecting to telemetry…';
  const prefix = state === 'offline'
    ? 'Telemetry offline — last snapshot: '
    : state === 'error' ? 'Display error — telemetry received: ' : '';
  const parts = [];
  if (data.frontier) {
    parts.push(`Prime ${frontierValue(data.frontier.prime)} · Region ${frontierValue(data.frontier.region)} · Zone ${frontierValue(data.frontier.zone)}`);
  } else parts.push('Frontier awaiting verified evidence');
  const ready = Array.isArray(data.template_ready) ? data.template_ready.filter(Boolean).length : 0;
  parts.push(`${ready}/3 lane templates ready`);
  if (typeof data.peer_count === 'number') parts.push(`${count(data.peer_count)} peers`);
  if (data.status) parts.push(`status ${data.status}`);
  if (data.issuance_ready === false) parts.push('issuance fenced');
  if (data.local_ready === false) parts.push('local credit fenced');
  if (data.publication_mode === 'off') parts.push('publication disabled');
  return prefix + parts.join(' · ');
}

export function refusalRows(totals) {
  const reasons = new Map();
  let rejected = 0;
  for (const row of Object.values(totals || {})) {
    rejected += safeNumber(row.rejected);
    for (const [reason, value] of Object.entries(row.rejected_by_reason || {})) {
      reasons.set(reason, (reasons.get(reason) || 0) + safeNumber(value));
    }
  }
  return Array.from(reasons, ([reason, value]) => ({ reason, count: value, rejected }))
    .filter(row => row.count > 0)
    .sort((a, b) => b.count - a.count);
}

export function signalRows(data) {
  const history = Array.isArray(data?.history) ? data.history : [];
  const last = history.at(-1);
  const latestRate = index => safeNumber(last?.hashrate?.[index]);
  const peakRate = index => history.reduce((peak, point) => Math.max(peak, safeNumber(point.hashrate?.[index])), 0);
  const names = ['SHA-BCH estimated rate', 'Scrypt estimated rate', 'KawPoW estimated rate'];
  const rows = names.map((name, index) => ({
    name, value: latestRate(index), valueLabel: formatRate(latestRate(index)),
    peakLabel: formatRate(peakRate(index)), section: ['sha-chart', 'scrypt-chart', 'kawpow-chart'][index],
  }));
  const accepted = last ? safeNumber(last.accepted) : 0;
  const rejected = last ? safeNumber(last.rejected) : 0;
  const previous = history.at(-2);
  const sampleAccepted = previous ? Math.max(0, accepted - safeNumber(previous.accepted)) : 0;
  const sampleRejected = previous ? Math.max(0, rejected - safeNumber(previous.rejected)) : 0;
  rows.push({
    name: 'Local share decisions', value: sampleAccepted + sampleRejected,
    valueLabel: `${count(sampleAccepted)} accepted · ${count(sampleRejected)} rejected in latest delta`,
    peakLabel: `${count(accepted)} accepted · ${count(rejected)} rejected process totals`, section: 'shares-chart',
  });
  const memory = safeNumber(last?.rss_bytes || data?.rss_bytes);
  const peakMemory = history.reduce((peak, point) => Math.max(peak, safeNumber(point.rss_bytes)), memory);
  rows.push({
    name: 'Resident memory', value: memory,
    valueLabel: memory ? `${decimal.format(memory / 1048576)} MiB` : '—',
    peakLabel: peakMemory ? `${decimal.format(peakMemory / 1048576)} MiB sampled peak` : '—', section: 'memory-chart',
  });
  return rows;
}

const laneWorkers = (data, lane) => (data?.workers || []).filter(worker => worker.algorithm === lane.stats);
const laneRate = (data, lane) => laneWorkers(data, lane).reduce((sum, worker) => sum + safeNumber(worker.estimated_hashes_per_second), 0);
const publicationStats = (data, lane) => data?.publication?.[lane.wire] || {};
const detail = (label, value, copy = false) => ({ label, value: String(value ?? '—'), ...(copy && value && {copy: true}) });

// Redact before rendering any visible or hidden DOM. The same-origin
// telemetry endpoint and the renderer's event matching keep the raw data.
export function presentationSnapshot(data, privateView) {
  if (!data || !privateView) return data;
  return {
    ...data,
    stratum_endpoints: LANES.map(() => 'Hidden in privacy mode'),
    workers: (data.workers || []).map((worker, index) => ({
      ...worker, name: `Worker ${index+1}`, payout_address: null, payout_ledger: null,
      estimated_hashes_per_second: null, last_accepted: null, difficulty: null,
    })),
    historical_workers: [],
    activity: (data.activity || []).map((item,index) => ({
      ...item, worker: `Activity ${index+1}`, workshare: null, proof: null, time: null, proof_difficulty: null,
    })),
  };
}

export function describeTarget(data, target, state = 'online') {
  const stale = state !== 'online' ? 'Last received snapshot; telemetry is not currently live.' : 'Current process snapshot.';
  if (!target) return { title: 'Interactive operations deck', section: '', details: [detail('Selection', 'Choose any data object or use the object browser.')] };
  if (!data) return { title: 'Telemetry warming up', section: 'circuit', details: [detail('State', 'No process snapshot is available yet.')] };

  if (target.kind === 'frontier') {
    const names = ['Prime', 'Region', 'Zone 0,0'];
    const keys = ['prime', 'region', 'zone'];
    const index = Math.min(Math.max(target.index || 0, 0), 2);
    return {
      title: `${names[index]} frontier`, section: 'overview',
      details: [
        detail('Verified height', data.frontier ? frontierValue(data.frontier[keys[index]]) : 'Awaiting verified evidence'),
        detail('Hierarchy', ['Prime', 'Prime → Region', 'Prime → Region → Zone'][index]),
        detail('Local credit', data.local_ready ? 'Open' : 'Fenced'),
        detail('Snapshot', stale),
      ],
    };
  }
  if (target.kind === 'peers') {
    return {
      title: 'Public peer presence', section: 'circuit',
      details: [detail('Connected peers', count(data.peer_count)), detail('Representation', `Anonymous capped dots; at most ${PEER_DOT_LIMIT} are visible`), detail('Topology', 'Not measured or implied'), detail('Snapshot', stale)],
    };
  }
  if (target.kind === 'lane') {
    const lane = LANES[target.index];
    if (!lane) return { title: 'Unknown lane', section: 'workers-panel', details: [] };
    const totals = data.totals?.[lane.stats] || {};
    const workers = laneWorkers(data, lane);
    return {
      title: `${lane.name} lane`, section: 'workers-panel',
      details: [
        detail('Template', data.template_ready?.[target.index] ? 'Ready' : 'Waiting'),
        detail('Endpoint', data.stratum_endpoints?.[target.index] || 'Disabled'),
        detail('Authorized workers', count(workers.length)),
        detail('Estimated fleet rate', formatRate(laneRate(data, lane))),
        detail('Submitted / accepted / rejected', `${count(totals.submitted)} / ${count(totals.accepted)} / ${count(totals.rejected)}`),
        detail('Snapshot', stale),
      ],
    };
  }
  if (target.kind === 'worker') {
    const worker = data.workers?.[target.index];
    if (!worker) return { title: 'Fleet empty', section: 'workers-panel', details: [detail('Connected workers', 'No authorized workers connected.')] };
    const shares = worker.shares || {};
    return {
      title: worker.name || 'Default worker', section: 'workers-panel',
      details: [
        detail('Algorithm / status', `${worker.algorithm || '—'} · ${worker.connection_status || '—'}`),
        detail('Sessions', count(worker.sessions || 1)),
        detail('Estimated rate', formatRate(worker.estimated_hashes_per_second)),
        detail('Difficulty / mode', `${worker.difficulty ? precise.format(worker.difficulty) : '—'} · ${worker.mode || '—'}`),
        detail('Submitted / accepted / rejected', `${count(shares.submitted)} / ${count(shares.accepted)} / ${count(shares.rejected)}`),
        detail('Qualified / published', `${count(worker.ordinary_qualified)} / ${count(worker.published)}`),
        detail('Last accepted', worker.last_accepted ? new Date(worker.last_accepted).toLocaleString() : '—'),
        detail('Payout', worker.payout_address ? `${worker.payout_address} · ${worker.payout_ledger || 'Unknown ledger'}` : 'Not reported'),
      ],
    };
  }
  if (target.kind === 'signal') {
    const row = signalRows(data)[target.index];
    if (!row) return { title: 'Signal unavailable', section: 'trends', details: [] };
    return { title: row.name, section: row.section, details: [detail('Current', row.valueLabel), detail('History / total', row.peakLabel), detail('Scope', 'Process-local samples; algorithm rates remain separate.'), detail('Snapshot', stale)] };
  }
  if (target.kind === 'publication') {
    const lane = LANES[target.index];
    if (!lane) return { title: 'Handoff unavailable', section: 'publication-panel', details: [] };
    const stats = publicationStats(data, lane);
    return {
      title: `${lane.name} workshare handoff`, section: 'publication-panel',
      details: [
        detail('Publication mode', data.publication_mode || '—'),
        detail('Qualified', count(stats.ordinary_qualified)),
        detail('Attempts', count(stats.publication_attempts)),
        detail('Published locally', count(stats.local_gossip_accepted)),
        detail('Withheld', count(stats.publication_withheld)),
        detail('Full-block class local', count(stats.full_block_class_local)),
        detail('Evidence limit', 'Local P2P acceptance does not prove chain inclusion or payment.'),
      ],
    };
  }
  if (target.kind === 'ledger') {
    const row = data.activity?.[target.index];
    if (!row) return { title: 'Ledger empty', section: 'activity-panel', details: [detail('Recent workshares', 'No ordinary workshare candidates retained.')] };
    return {
      title: row.worker || 'Unknown worker', section: 'activity-panel', query: row.workshare || row.proof || row.worker || '',
      details: [
        detail('Found', row.time ? new Date(row.time).toLocaleString() : '—'),
        detail('Algorithm', row.algorithm || '—'),
        detail('Proof difficulty', row.proof_difficulty ? precise.format(row.proof_difficulty) : '—'),
        detail('Publication', row.outcome || '—'),
        detail('Workshare', row.workshare, true),
        detail('Proof identity', row.proof, true),
        detail('Evidence limit', 'Publication and local acceptance are not chain inclusion or payment.'),
      ],
    };
  }
  if (target.kind === 'refusal') {
    const rows = refusalRows(data.totals);
    if (target.index === -1) {
      const totals = Object.values(data.totals || {});
      const sum = key => totals.reduce((total, entry) => total + safeNumber(entry[key]), 0);
      const rejected = sum('rejected');
      const submitted = sum('submitted');
      return {
        title: 'Gross rejection', section: 'rejections',
        details: [detail('Rejected / submitted', `${count(rejected)} / ${count(submitted)}`),
          detail('Gross rejection', formatPercent(rejected, submitted)),
          ...rows.map(row => detail(row.reason.replaceAll('_', ' '), `${count(row.count)} · ${formatPercent(row.count, rejected)} of refusals`)),
          detail('Snapshot', stale)],
      };
    }
    const row = rows[target.index];
    if (!row) return { title: 'No retained refusals', section: 'rejections', details: [detail('Reason detail', 'No positive refusal-reason count is present.')] };
    return {
      title: row.reason.replaceAll('_', ' '), section: 'rejections',
      details: [detail('Count', count(row.count)), detail('Share of refusals', formatPercent(row.count, row.rejected)), detail('Scope', 'Terminal local share decisions; authorization predicates remain enforced.'), detail('Snapshot', stale)],
    };
  }
  return { title: 'Unknown scene object', section: 'circuit', details: [] };
}

export function targetCatalog(data) {
  const targets = [
    { kind: 'frontier', index: 0, label: 'Prime frontier' },
    { kind: 'frontier', index: 1, label: 'Region frontier' },
    { kind: 'frontier', index: 2, label: 'Zone 0,0 frontier' },
    { kind: 'peers', index: 0, label: `Public peers (${count(data?.peer_count)})` },
  ];
  LANES.forEach((lane, index) => targets.push({ kind: 'lane', index, label: `${lane.name} lane` }));
  connectedWorkers(data).slice(0, WORKER_NODE_LIMIT).forEach(({ worker, index }) => targets.push({ kind: 'worker', index, label: `Worker: ${worker.name || 'Default worker'}` }));
  signalRows(data).forEach((row, index) => targets.push({ kind: 'signal', index, label: row.name }));
  LANES.forEach((lane, index) => targets.push({ kind: 'publication', index, label: `${lane.name} handoff` }));
  (data?.activity || []).slice(0, LEDGER_BLOCK_LIMIT).forEach((row, index) => targets.push({ kind: 'ledger', index, label: `Ledger: ${row.worker || 'Unknown worker'} · ${row.algorithm || '—'}` }));
  targets.push({ kind: 'refusal', index: -1, label: 'Gross rejection and reasons' });
  refusalRows(data?.totals).slice(0, REFUSAL_BAR_LIMIT).forEach((row, index) => targets.push({ kind: 'refusal', index, label: `Refusal: ${row.reason.replaceAll('_', ' ')}` }));
  return targets;
}

export function zoneTarget(data, zone) {
  const mapping = {
    frontier: { kind: 'frontier', index: 0 }, peers: { kind: 'peers', index: 0 },
    lanes: { kind: 'lane', index: 0 }, fleet: { kind: 'worker', index: 0 },
    signals: { kind: 'signal', index: 0 }, handoff: { kind: 'publication', index: 0 },
    ledger: { kind: 'ledger', index: 0 }, refusals: { kind: 'refusal', index: 0 },
  };
  return mapping[zone] || null;
}
