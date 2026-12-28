// SPDX-License-Identifier: GPL-3.0-only
'use strict';

const byID = id => document.getElementById(id);
const number = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 });
const difficultyNumber = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 9 });
const lanes = [
  { name: 'SHA-BCH', stats: 'sha256', wire: 'SHA_BCH', color: '--series-sha' },
  { name: 'Scrypt', stats: 'scrypt', wire: 'Scrypt', color: '--series-scrypt' },
  { name: 'KawPoW', stats: 'kawpow', wire: 'Kawpow', color: '--series-kawpow' },
];
const cssColor = name => getComputedStyle(document.documentElement).getPropertyValue(name).trim();

function show(id, value) {
  const node = byID(id);
  if (node.textContent !== String(value)) node.textContent = value;
}

function element(tag, value, parent) {
  const node = document.createElement(tag);
  if (value !== null) node.textContent = value;
  if (parent) parent.append(node);
  return node;
}

function rate(value) {
  if (!value) return '—';
  for (const [size, unit] of [[1e12, 'TH/s'], [1e9, 'GH/s'], [1e6, 'MH/s'], [1e3, 'kH/s']]) {
    if (value >= size) return number.format(value / size) + ' ' + unit;
  }
  return number.format(value) + ' H/s';
}

function percent(part, total) {
  return total ? number.format(100 * part / total) + '%' : '—';
}

// Explorer destinations are fixed-origin. QUAI account links are a verified
// address route. No Qi/workshare-detail route has been established here.
const explorerHome = 'https://explorer.qu.ai/';
const isAddress = value => typeof value === 'string' && /^0x[0-9a-fA-F]{40}$/.test(value);
const isHash = value => typeof value === 'string' && /^0x[0-9a-fA-F]{64}$/.test(value);
const shortID = value => value.slice(0, 10) + '…' + value.slice(-6);

function explorerLink(parent, text, href) {
  const link = element('a', text, parent);
  link.href = href;
  link.target = '_blank';
  link.rel = 'noopener noreferrer';
  link.referrerPolicy = 'no-referrer';
  return link;
}

function copyControl(parent, value, label) {
  const button = element('button', 'Copy', parent);
  button.className = 'copy';
  button.type = 'button';
  button.setAttribute('aria-label', 'Copy full ' + label);
  button.addEventListener('click', async () => {
    try {
      if (!navigator.clipboard) throw new Error('clipboard unavailable');
      await navigator.clipboard.writeText(value);
      button.textContent = 'Copied';
    } catch {
      // The full value is selectable in a browser prompt even when the
      // clipboard API is unavailable or permission was denied.
      window.prompt('Copy full ' + label, value);
    }
  });
}

function tableCell(row, label, value) {
  const cell = element('td', value, row);
  cell.dataset.label = label;
  return cell;
}

function payoutGroup(parent, record) {
  const group = element('span', null, parent);
  group.className = 'value-group';
  const ledger = record.payout_ledger === 'Qi' ? 'Qi' : record.payout_ledger === 'QUAI' ? 'QUAI' : 'Unknown';
  const badge = element('span', ledger, group);
  badge.className = 'ledger ' + (ledger === 'QUAI' ? 'quai' : ledger === 'Qi' ? 'qi' : '');
  const address = record.payout_address;
  if (!isAddress(address)) return group;
  if (ledger === 'QUAI') {
    explorerLink(group, shortID(address), explorerHome + 'address/' + address).title = address;
  } else {
    element('code', shortID(address), group).title = address;
    explorerLink(group, 'Explorer ↗', explorerHome);
  }
  copyControl(group, address, 'payout address');
  return group;
}

function payoutCell(row, record) {
  const cell = tableCell(row, 'Payout', null);
  cell.className = 'payout-cell';
  payoutGroup(cell, record);
}

function workerIdentity(lane, worker, label) {
  return JSON.stringify([lane.stats, worker.payout_address, label]);
}

function workerReasons(work) {
  return Object.entries(work.rejected_by_reason || {}).filter(([, count]) => count > 0);
}

function mobileDetail(parent, label, value) {
  const row = element('div', null, parent);
  row.className = 'mobile-detail';
  element('span', label, row);
  if (value !== null) element('span', value, row);
  return row;
}

function mobileWorker(parent, lane, worker, label, historical, expanded) {
  const work = worker.shares;
  const identity = workerIdentity(lane, worker, label);
  const details = element('details', null, parent);
  details.className = 'worker-card';
  details.dataset.label = 'worker:' + identity;
  details.open = expanded.has(details.dataset.label);
  const summary = element('summary', null, details);
  const head = element('div', null, summary);
  head.className = 'worker-card-head';
  element('span', label + (worker.sessions > 1 ? ' (' + worker.sessions + ' sessions)' : ''), head).className = 'worker-card-title';
  const meta = element('span', null, head);
  meta.className = 'worker-card-meta';
  element('span', worker.connection_status, meta).className = 'worker-card-status';
  element('span', null, meta).className = 'worker-card-action';
  const vitals = element('div', null, summary);
  vitals.className = 'worker-card-vitals';
  const values = [
    ['Estimated rate', historical ? '—' : rate(worker.estimated_hashes_per_second)],
    ['Accepted', number.format(work.accepted)],
    ['Rejected', number.format(work.rejected) + ' · ' + percent(work.rejected, work.submitted)],
  ];
  for (const [name, value] of values) {
    const item = element('div', null, vitals);
    element('span', name, item).className = 'metric-label';
    element('strong', value, item);
  }
  const body = element('div', null, details);
  body.className = 'worker-card-body';
  const payout = mobileDetail(body, 'Payout', null);
  payout.classList.add('payout-detail');
  payoutGroup(payout, worker);
  const mode = worker.mode === 'vardiff' ? 'VarDiff' : worker.mode;
  mobileDetail(body, 'Difficulty / mode', historical ? '—' : (worker.difficulty ? difficultyNumber.format(worker.difficulty) : '—') + ' · ' + (mode || '—'));
  mobileDetail(body, 'Submitted', number.format(work.submitted));
  mobileDetail(body, 'Last accepted', worker.last_accepted ? new Date(worker.last_accepted).toLocaleTimeString() : '—');
  mobileDetail(body, 'Qualified', number.format(worker.ordinary_qualified || 0));
  mobileDetail(body, 'Published', number.format(worker.published || 0));
  const reasons = workerReasons(work);
  if (reasons.length) {
    const list = element('div', null, body);
    list.className = 'mobile-refusals';
    element('strong', 'Refusal reasons', list);
    for (const [key, count] of reasons) element('div', key.replaceAll('_', ' ') + ' · ' + number.format(count), list);
  }
}

function workerTable(workers, rootID, historical = false) {
  const root = byID(rootID);
  const expanded = new Set(Array.from(root.querySelectorAll('details[open]'), node => node.dataset.label));
  root.replaceChildren();
  if (!workers.length) {
    const empty = element('p', historical ? 'No retained disconnected identities.' : 'No authorized workers connected.', root);
    empty.className = 'empty-state';
  }
  for (const lane of lanes) {
    const group = workers.filter(worker => worker.algorithm === lane.stats);
    if (!group.length) continue;
    element('h3', lane.name, root);
    const desktop = element('div', null, root);
    desktop.className = 'scroll worker-desktop';
    const table = element('table', null, desktop);
    table.className = 'responsive-table worker-table';
    const head = element('tr', null, element('thead', null, table));
    const columns = ['Worker', 'Status', 'Payout', 'Estimated rate', 'Difficulty / mode', 'Submitted', 'Accepted', 'Rejected', 'Last accepted', 'Qualified', 'Published', 'Refusals'];
    for (const name of columns) {
      const cell = element('th', name, head);
      cell.scope = 'col';
      if (name === 'Payout') cell.className = 'payout-cell';
    }
    const body = element('tbody', null, table);
    const mobile = element('div', null, root);
    mobile.className = 'worker-mobile';
    for (const worker of group) {
      const row = element('tr', null, body);
      const label = worker.name || 'Default worker';
      const work = worker.shares;
      const mode = worker.mode === 'vardiff' ? 'VarDiff' : worker.mode;
      tableCell(row, columns[0], label + (worker.sessions > 1 ? ' (' + worker.sessions + ' sessions)' : ''));
      tableCell(row, columns[1], worker.connection_status).className = 'status-cell';
      payoutCell(row, worker);
      const values = [historical ? '—' : rate(worker.estimated_hashes_per_second),
        historical ? '—' : (worker.difficulty ? difficultyNumber.format(worker.difficulty) : '—') + ' · ' + (mode || '—'),
        number.format(work.submitted), number.format(work.accepted),
        number.format(work.rejected) + ' · ' + percent(work.rejected, work.submitted),
        worker.last_accepted ? new Date(worker.last_accepted).toLocaleTimeString() : '—',
        number.format(worker.ordinary_qualified || 0), number.format(worker.published || 0)];
      values.forEach((value, i) => tableCell(row, columns[i + 3], value));
      const cell = tableCell(row, columns.at(-1), null);
      const reasons = workerReasons(work);
      if (!reasons.length) cell.textContent = '—';
      else {
        const details = element('details', null, cell);
        details.className = 'details-reasons';
        details.dataset.label = 'reasons:' + workerIdentity(lane, worker, label);
        details.open = expanded.has(details.dataset.label);
        element('summary', 'Reasons', details);
        for (const [key, count] of reasons) element('div', key.replaceAll('_', ' ') + ' · ' + number.format(count), details);
      }
      mobileWorker(mobile, lane, worker, label, historical, expanded);
    }
  }
}

function chart(id, series, units = '', stamps = []) {
  const canvas = byID(id);
  const ratio = window.devicePixelRatio || 1;
  const width = Math.max(canvas.clientWidth, 1), height = canvas.clientHeight;
  canvas.width = width * ratio;
  canvas.height = height * ratio;
  const context = canvas.getContext('2d');
  context.scale(ratio, ratio);
  const left = 48, right = width - 5, top = 9, bottom = height - 20;
  if (right <= left || bottom <= top) return;
  const ceiling = Math.max(...series.flatMap(item => item.values), 0.01);
  context.font = '10px "Cascadia Mono", "Liberation Mono", monospace';
  context.fillStyle = cssColor('--muted');
  context.strokeStyle = cssColor('--line');
  context.lineWidth = 1;
  context.textAlign = 'right';
  for (const fraction of [0, 0.5, 1]) {
    const y = bottom - (bottom - top) * fraction;
    context.fillText(number.format(ceiling * fraction), left - 5, y + 3);
    context.beginPath(); context.moveTo(left, y); context.lineTo(right, y); context.stroke();
  }
  context.textAlign = 'left';
  if (stamps.length) {
    const fmt = point => new Date(point * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    context.fillText(fmt(stamps[0]), left, height - 4);
    context.textAlign = 'right';
    context.fillText(fmt(stamps.at(-1)), right, height - 4);
  }
  for (const item of series) {
    if (item.values.length < 2) continue;
    const seriesColor = item.color.startsWith('--') ? cssColor(item.color) : item.color;
    context.beginPath(); context.lineWidth = 1.8; context.strokeStyle = seriesColor;
    item.values.forEach((value, i) => {
      const x = left + i * (right - left) / (item.values.length - 1);
      const y = bottom - (bottom - top) * value / ceiling;
      if (i) context.lineTo(x, y); else context.moveTo(x, y);
    });
    context.stroke();
    if (series.length === 1) {
      context.lineTo(right, bottom); context.lineTo(left, bottom); context.closePath();
      const fill = context.createLinearGradient(0, top, 0, bottom);
      fill.addColorStop(0, seriesColor); fill.addColorStop(1, 'transparent');
      context.save(); context.globalAlpha = .12;
      context.fillStyle = fill; context.fill(); context.restore();
    }
  }
}

function charts(history) {
  const stamps = history.map(point => point.unix);
  [['sha-chart', 1e12, 'TH/s'], ['scrypt-chart', 1e9, 'GH/s'], ['kawpow-chart', 1e6, 'MH/s']].forEach(([id, scale, unit], i) => {
    const values = history.map(point => point.hashrate[i] / scale);
    chart(id, [{ color: lanes[i].color, values }], '', stamps);
    show(id + '-value', values.length ? number.format(values.at(-1)) + ' ' + unit : unit);
  });
  const differences = field => history.slice(1).map((point, i) => Math.max(0, point[field] - history[i][field]));
  chart('shares-chart', [{ color: lanes[0].color, values: differences('accepted') },
    { color: lanes[2].color, values: differences('rejected') }], 'shares', stamps.slice(1));
  const memory = history.map(point => point.rss_bytes / 1048576);
  chart('memory-chart', [{ color: lanes[1].color, values: memory }], 'MiB', stamps);
  if (memory.length) {
    show('memory-chart-value', number.format(memory.at(-1)) + ' MiB');
    show('memory-trend', number.format(Math.max(...memory)) + ' MiB sampled peak');
  }
}

let activityExpanded = false;
let activityQuery = '';
let activityLane = 'all';
let activityOutcome = 'all';
const activityPreviewLimit = 6;

function activityTable(data) {
  const root = byID('activity');
  root.replaceChildren();
  const retained = data.activity || [];
  const query = activityQuery.trim().toLowerCase();
  const activity = retained.filter(item => {
    if (activityLane !== 'all' && item.algorithm !== activityLane) return false;
    if (activityOutcome === 'published' && item.outcome !== 'published') return false;
    if (activityOutcome === 'unpublished' && item.outcome === 'published') return false;
    if (!query) return true;
    return [item.worker, item.algorithm, item.payout_address, item.payout_ledger, item.workshare, item.proof, item.outcome]
      .filter(Boolean).some(value => String(value).toLowerCase().includes(query));
  });
  activity.forEach((item, index) => {
    const row = element('tr', null, root);
    if (index >= activityPreviewLimit) row.className = 'activity-older';
    const lane = lanes.find(candidate => candidate.wire === item.algorithm);
    tableCell(row, 'Found', new Date(item.time).toLocaleString());
    tableCell(row, 'Worker', item.worker);
    tableCell(row, 'Algorithm', lane?.name || item.algorithm);
    payoutCell(row, item);
    tableCell(row, 'Proof difficulty', item.proof_difficulty ? difficultyNumber.format(item.proof_difficulty) : '—');
    const id = tableCell(row, 'Workshare', null);
    id.className = 'identifier-cell';
    const group = element('span', null, id);
    group.className = 'value-group';
    if (isHash(item.workshare) && !/^0x0{64}$/.test(item.workshare)) {
      element('code', shortID(item.workshare), group).title = item.workshare;
      copyControl(group, item.workshare, 'workshare identifier');
      explorerLink(group, 'Explorer ↗', explorerHome);
    } else if (isHash(item.proof)) {
      // Never label a proof identity as a verified workshare/block hash.
      element('code', 'Proof: ' + shortID(item.proof), group).title = item.proof;
      copyControl(group, item.proof, 'proof identifier');
      explorerLink(group, 'Explorer ↗', explorerHome);
    } else element('span', '—', group);
    const status = tableCell(row, 'Publication', item.outcome === 'published' ? 'Published' : item.outcome);
    status.className = 'outcome ' + (item.outcome === 'published' ? 'published' : '');
    if (item.outcome === 'published') status.title = 'Successful local P2P handoff; inclusion and payment are unverified.';
  });
  if (!activity.length) {
    const message = retained.length ? 'No retained workshares match these filters.' : 'No ordinary workshares found yet.';
    const empty = element('td', message, element('tr', null, root));
    empty.colSpan = 7; empty.className = 'activity-empty';
  }
  const visibleCount = activityExpanded ? activity.length : Math.min(activity.length, activityPreviewLimit);
  show('activity-filter-count', activity.length + ' of ' + retained.length + ' matched · ' + visibleCount + ' visible');
  const toggle = byID('activity-toggle');
  toggle.hidden = activity.length <= activityPreviewLimit;
  toggle.textContent = activityExpanded ? 'Show only the latest ' + activityPreviewLimit + ' workshares' : 'Show ' + Math.max(0, activity.length - activityPreviewLimit) + ' older workshares';
  toggle.setAttribute('aria-expanded', String(activityExpanded));
  byID('activity-panel').classList.toggle('show-all', activityExpanded);
  show('activity-note', data.worker_history_evictions ? 'Some older worker attribution totals have aged out of the bounded history.' : '');
}

function circuitStage(id, value, ready) {
  show(id, value);
  const node = byID(id.replace('circuit-', 'circuit-node-'));
  if (typeof ready !== 'boolean') node.removeAttribute('data-ready');
  else node.dataset.ready = String(ready);
}

function renderCircuit(data, workers) {
  const readyTemplates = (data.template_ready || []).filter(Boolean).length;
  circuitStage('circuit-peers', number.format(data.peer_count) + ' connected', data.peer_count > 0);
  circuitStage('circuit-frontier', data.frontier ? 'Independently verified' : 'Awaiting evidence', Boolean(data.frontier));
  circuitStage('circuit-templates', readyTemplates + ' / 3 ready', readyTemplates > 0);
  const issuanceOpen = data.issuance_ready && data.local_ready;
  circuitStage('circuit-issuance', issuanceOpen ? 'Credit open' : data.issuance_ready ? 'Local credit fenced' : 'Issuance fenced', issuanceOpen);
  circuitStage('circuit-workers', workers.length + ' authorized', workers.length > 0);
  circuitStage('circuit-publication', data.publication_mode === 'off' ? 'Read-only' : data.publication_mode, data.publication_mode === 'off' ? undefined : true);
}

function renderRejectionReasons(totals) {
  const reasons = new Map();
  let rejected = 0;
  for (const work of totals) {
    rejected += work.rejected || 0;
    for (const [reason, count] of Object.entries(work.rejected_by_reason || {})) {
      reasons.set(reason, (reasons.get(reason) || 0) + count);
    }
  }
  show('rejection-total', number.format(rejected) + ' total refusals');
  const root = byID('rejection-reasons');
  root.replaceChildren();
  const ranked = Array.from(reasons.entries()).filter(([, count]) => count > 0).sort((a, b) => b[1] - a[1]);
  if (!ranked.length) {
    const empty = element('p', rejected ? 'Refusal reason detail is not present in this snapshot.' : 'No rejected shares in this process window.', root);
    empty.className = 'empty-state';
    return;
  }
  const largest = ranked[0][1];
  for (const [reason, count] of ranked) {
    const row = element('div', null, root);
    row.className = 'reason-row';
    const head = element('div', null, row);
    head.className = 'reason-head';
    element('strong', reason.replaceAll('_', ' '), head);
    element('span', number.format(count) + ' · ' + percent(count, rejected), head);
    const track = element('div', null, row);
    track.className = 'reason-track';
    const bar = element('i', null, track);
    bar.style.setProperty('--share', (100 * count / largest).toFixed(2) + '%');
  }
}

function render(data) {
  const totals = Object.values(data.totals || {});
  const count = key => totals.reduce((sum, row) => sum + row[key], 0);
  const interval = data.uptime_seconds;
  show('version', data.version + ' · uptime ' + Math.floor(interval / 3600) + 'h ' + Math.floor((interval % 3600) / 60) + 'm');
  const laneReady = data.template_ready || [];
  const miningReady = data.issuance_ready && laneReady.some(Boolean);
  show('status', miningReady ? 'Mining ready' : data.issuance_ready ? 'Frontier ready · waiting for templates' : data.status.replaceAll('_', ' '));
  byID('status').className = 'status ' + (miningReady ? 'ready' : 'waiting');
  show('submitted', number.format(count('submitted')));
  show('accepted', number.format(count('accepted')));
  show('rejected', number.format(count('rejected')));
  show('rejection-rate', percent(count('rejected'), count('submitted')));
  renderRejectionReasons(totals);
  show('peer-count', number.format(data.peer_count));
  show('rss', data.rss_bytes ? number.format(data.rss_bytes / 1048576) + ' MiB' : '—');
  show('cpu', number.format(data.cpu_percent_one_core) + '%');
  for (const axis of ['prime', 'region', 'zone']) show(axis, data.frontier?.[axis] ? number.format(data.frontier[axis]) : '—');
  show('frontier-status', (data.local_ready ? 'Local credit open' : 'Local credit fenced') +
    ' · ' + data.unresolved + ' pending observations');
  const workers = data.workers || [];
  show('worker-count', workers.length + (workers.length === 1 ? ' worker' : ' workers'));
  renderCircuit(data, workers);
  workerTable(workers, 'workers');
  const history = data.historical_workers || [];
  byID('historical-panel').hidden = !history.length;
  show('historical-count', '(' + history.length + ')');
  workerTable(history, 'historical-workers', true);
  ['sha-rate', 'scrypt-rate', 'kawpow-rate'].forEach((id, i) => {
    const total = workers.filter(worker => worker.algorithm === lanes[i].stats)
      .reduce((sum, worker) => sum + (worker.estimated_hashes_per_second || 0), 0);
    show(id, rate(total));
  });
  const modeLabel = data.publication_mode === 'off' ? 'Read-only · publication disabled' :
    data.publication_mode === 'sustained' ? 'Sustained publication enabled' : 'Pilot publication enabled';
  show('mode-badge', modeLabel);
  byID('mode-badge').className = 'mode-badge ' + (data.publication_mode === 'sustained' ? 'sustained' : '');
  show('publication-mode', modeLabel);
  const endpoints = byID('endpoints');
  endpoints.replaceChildren();
  lanes.forEach((lane, i) => {
    const endpoint = data.stratum_endpoints?.[i];
    const status = !endpoint ? 'disabled' : laneReady[i] ? 'template ready' : 'waiting for template';
    const item = element('span', null, endpoints);
    element('strong', lane.name, item);
    element('span', (endpoint || 'disabled') + (endpoint ? ' · ' + status : ''), item);
  });
  activityTable(data);
  const publication = byID('publication');
  publication.replaceChildren();
  const other = [];
  const columns = ['ordinary_qualified', 'publication_attempts', 'local_gossip_accepted', 'publication_withheld', 'full_block_class_local'];
  for (const lane of lanes) {
    const row = element('tr', null, publication);
    const stats = data.publication?.[lane.wire] || {};
    tableCell(row, 'Algorithm', lane.name);
    const labels = ['Qualified', 'Attempts', 'Published', 'Withheld', 'Full-block class'];
    columns.forEach((key, i) => tableCell(row, labels[i], number.format(stats[key] || 0)));
    for (const [key, value] of Object.entries(stats)) {
      if (!columns.includes(key) && value) other.push(lane.name + ' ' + key.replaceAll('_', ' ') + ' ' + number.format(value));
    }
  }
  show('other-publication', other.join(' · '));
  charts(data.history || []);
  const last = data.history?.at(-1);
  show('updated', 'Last successful refresh ' + new Date().toLocaleTimeString() + (last ? ' · sample ' + new Date(last.unix * 1000).toLocaleTimeString() : ''));
}

let refreshTimer;
let refreshInFlight = false;
let latestData = null;
let lastRefreshAt = null;

// Read-only telemetry bus for the circuit scene and future consumers. A
// listener receives the latest snapshot immediately on register, then once
// per refresh cycle after latestData has been updated. Subscriber faults are
// contained so one bad consumer can never break the dashboard.
const subscribers = new Set();
function telemetryPayload() {
  return { state: document.body.dataset.telemetry, data: latestData, receivedAt: lastRefreshAt };
}
function notifyTelemetry(listener, payload) {
  try {
    listener(payload);
  } catch (error) {
    console.error('Dashboard subscriber failed', error);
  }
}
function publishTelemetry() {
  const payload = telemetryPayload();
  for (const listener of Array.from(subscribers)) notifyTelemetry(listener, payload);
}
window.QuaiDashboard = Object.freeze({
  subscribe(listener) {
    subscribers.add(listener);
    // Replay only to the new subscriber; existing consumers keep their own
    // baseline and must not receive a duplicate snapshot on registration.
    notifyTelemetry(listener, telemetryPayload());
    return () => subscribers.delete(listener);
  },
});

async function refresh() {
  if (refreshInFlight) return;
  refreshInFlight = true;
  const button = byID('refresh-button');
  button.disabled = true;
  button.textContent = 'Refreshing…';
  try {
    let data;
    try {
      const response = await fetch('/api/v1/telemetry', { cache: 'no-store', signal: AbortSignal.timeout(4000) });
      if (!response.ok) throw new Error('telemetry response');
      data = await response.json();
    } catch {
      document.body.dataset.telemetry = 'offline';
      show('connection-label', 'Telemetry unavailable');
      show('status', 'Telemetry unavailable');
      byID('status').className = 'status waiting';
      show('updated', 'Refresh failed · automatic retry in 5 seconds');
      return;
    }
    try {
      render(data);
      latestData = data;
      lastRefreshAt = Date.now();
      document.body.dataset.telemetry = 'online';
      show('connection-label', 'Live · 5s refresh');
    } catch (error) {
      // A display defect must not be misreported as a miner connectivity failure.
      console.error('Dashboard rendering failed', error);
      document.body.dataset.telemetry = 'error';
      show('connection-label', 'Display error');
      show('status', 'Display error');
      byID('status').className = 'status waiting';
      show('updated', 'Telemetry received, but the dashboard could not render it');
    }
  } finally {
    refreshInFlight = false;
    button.disabled = false;
    button.textContent = 'Refresh now';
    publishTelemetry();
    refreshTimer = setTimeout(refresh, 5000);
  }
}

byID('refresh-button').addEventListener('click', () => {
  clearTimeout(refreshTimer);
  refresh();
});

byID('activity-toggle').setAttribute('aria-controls', 'activity');
byID('activity-toggle').addEventListener('click', () => {
  activityExpanded = !activityExpanded;
  byID('activity-panel').classList.toggle('show-all', activityExpanded);
  byID('activity-toggle').setAttribute('aria-expanded', String(activityExpanded));
  byID('activity-toggle').textContent = activityExpanded ? 'Show only the latest ' + activityPreviewLimit + ' workshares' : 'Show older workshares';
});

for (const id of ['activity-search', 'activity-lane', 'activity-outcome']) {
  byID(id).addEventListener(id === 'activity-search' ? 'input' : 'change', event => {
    activityQuery = byID('activity-search').value;
    activityLane = byID('activity-lane').value;
    activityOutcome = byID('activity-outcome').value;
    activityExpanded = false;
    if (latestData) activityTable(latestData);
  });
}

const themeColors = { intelligence: '#050810', tactical: '#0a130e', daylight: '#fffcf7' };
function setTheme(theme, persist = true) {
  const selected = Object.hasOwn(themeColors, theme) ? theme : 'intelligence';
  document.documentElement.dataset.theme = selected;
  document.querySelector('meta[name="theme-color"]').content = themeColors[selected];
  for (const button of document.querySelectorAll('[data-theme-choice]')) {
    button.setAttribute('aria-pressed', String(button.dataset.themeChoice === selected));
  }
  if (persist) {
    try { localStorage.setItem('quai-dashboard-theme', selected); } catch { /* Storage is optional. */ }
  }
  if (latestData) charts(latestData.history || []);
}
let initialTheme = 'intelligence';
try { initialTheme = localStorage.getItem('quai-dashboard-theme') || initialTheme; } catch { /* Storage is optional. */ }
setTheme(initialTheme, false);
for (const button of document.querySelectorAll('[data-theme-choice]')) {
  button.addEventListener('click', () => setTheme(button.dataset.themeChoice));
}

function updateClock() {
  show('clock', new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false }));
}
updateClock();
setInterval(updateClock, 1000);

const navLinks = Array.from(document.querySelectorAll('.section-nav a'));
function activateNav(active) {
  for (const link of navLinks) {
    const selected = link === active;
    link.classList.toggle('active', selected);
    if (selected) link.setAttribute('aria-current', 'location');
    else link.removeAttribute('aria-current');
  }
}
for (const link of navLinks) {
  link.addEventListener('click', () => activateNav(link));
}
if ('IntersectionObserver' in window) {
  const observer = new IntersectionObserver(entries => {
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      const active = navLinks.find(link => link.hash === '#' + entry.target.id);
      if (active) activateNav(active);
    }
  }, { rootMargin: '-18% 0px -68% 0px', threshold: 0 });
  navLinks.forEach(link => observer.observe(document.querySelector(link.hash)));
}

let resizeTimer;
window.addEventListener('resize', () => {
  clearTimeout(resizeTimer);
  resizeTimer = setTimeout(() => { if (latestData) charts(latestData.history || []); }, 120);
});

refresh();
