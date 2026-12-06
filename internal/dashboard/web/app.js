// SPDX-License-Identifier: GPL-3.0-only
'use strict';

const byID = id => document.getElementById(id);
const number = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 });
const lanes = [
  { name: 'SHA-BCH', stats: 'sha256', wire: 'SHA_BCH', color: '#a7e4b6' },
  { name: 'Scrypt', stats: 'scrypt', wire: 'Scrypt', color: '#94c8ed' },
  { name: 'KawPoW', stats: 'kawpow', wire: 'Kawpow', color: '#f0c183' },
];

function show(id, value) {
  byID(id).textContent = value;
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

function workerTable(workers) {
  const root = byID('workers');
  const expanded = new Set(Array.from(root.querySelectorAll('details[open]'), node => node.dataset.label));
  root.replaceChildren();
  if (!workers.length) element('p', 'No authorized workers connected.', root);
  for (const lane of lanes) {
    const group = workers.filter(w => w.algorithm === lane.stats);
    if (!group.length) continue;
    element('h3', lane.name, root);
    const scroll = element('div', null, root);
    scroll.className = 'scroll';
    const table = element('table', null, scroll);
    const head = element('tr', null, element('thead', null, table));
    for (const name of ['Worker', 'Status', 'Est. hashrate', 'Difficulty / mode', 'Submitted', 'Accepted', 'Rejected', 'Last accepted', 'Qualified', 'Published', 'Wallet rewards', 'Refusals']) {
      const cell = element('th', name, head);
      cell.scope = 'col';
    }
    const body = element('tbody', null, table);
    for (const w of group) {
      const row = element('tr', null, body);
      const label = w.name || 'Default worker';
      const work = w.shares;
      const mode = w.mode === 'vardiff' ? 'VarDiff' : w.mode;
      for (const value of [label + (w.sessions > 1 ? ' (' + w.sessions + ' sessions)' : ''), w.connection_status, rate(w.estimated_hashes_per_second),
        (w.difficulty ? number.format(w.difficulty) : '—') + ' · ' + mode,
        number.format(work.submitted), number.format(work.accepted),
        number.format(work.rejected) + ' · ' + percent(work.rejected, work.submitted),
        w.last_accepted ? new Date(w.last_accepted).toLocaleTimeString() : '—',
        number.format(w.ordinary_qualified || 0), number.format(w.published || 0), 'Unverified']) {
        element('td', value, row);
      }
      const cell = element('td', null, row);
      const reasons = Object.entries(work.rejected_by_reason || {}).filter(([, count]) => count > 0);
      if (!reasons.length) cell.textContent = '—';
      else {
        const details = element('details', null, cell);
        details.dataset.label = lane.stats + '/' + label;
        details.open = expanded.has(details.dataset.label);
        element('summary', 'Reasons', details);
        for (const [key, count] of reasons) element('div', key.replaceAll('_', ' ') + ' · ' + number.format(count), details);
      }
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
  context.font = '10px system-ui';
  context.fillStyle = '#b7bec5';
  context.strokeStyle = '#3c444c';
  context.textAlign = 'right';
  for (const fraction of [0, 0.5, 1]) {
    const y = bottom - (bottom - top) * fraction;
    context.fillText(number.format(ceiling * fraction), left - 5, y + 3);
    context.beginPath(); context.moveTo(left, y); context.lineTo(right, y); context.stroke();
  }
  context.textAlign = 'left';
  if (stamps.length) {
    const fmt = p => new Date(p * 1000).toLocaleTimeString([], {hour:'2-digit',minute:'2-digit'});
    context.fillText(fmt(stamps[0]), left, height - 4);
    context.textAlign = 'right';
    context.fillText(fmt(stamps.at(-1)), right, height - 4);
  }
  for (const item of series) {
    if (item.values.length < 2) continue;
    context.beginPath(); context.lineWidth = 1.7; context.strokeStyle = item.color;
    item.values.forEach((v, i) => {
      const x = left + i * (right - left) / (item.values.length - 1);
      const y = bottom - (bottom - top) * v / ceiling;
      if (i) context.lineTo(x, y); else context.moveTo(x, y);
    });
    context.stroke();
  }
}

function charts(history) {
  const stamps = history.map(p => p.unix);
  [['sha-chart',1e12],['scrypt-chart',1e9],['kawpow-chart',1e6]].forEach(([id,scale],i) =>
    chart(id,[{color:lanes[i].color,values:history.map(p=>p.hashrate[i]/scale)}],'',stamps));
  const differences = field => history.slice(1).map((p, i) => Math.max(0, p[field] - history[i][field]));
  chart('shares-chart', [{ color: lanes[0].color, values: differences('accepted') },
    { color: lanes[2].color, values:differences('rejected') }], 'shares', stamps.slice(1));
  const memory = history.map(p => p.rss_bytes / 1048576);
  chart('memory-chart', [{ color: lanes[1].color, values: memory }], 'MiB', stamps);
  if (memory.length) show('memory-trend', number.format(Math.max(...memory)) + ' MiB sampled peak');
}

function activityTable(data) {
  const root = byID('activity');
  root.replaceChildren();
  for (const item of data.activity || []) {
    const row = element('tr', null, root);
    const lane = lanes.find(l => l.wire === item.algorithm);
    for (const value of [new Date(item.time).toLocaleTimeString(), item.worker, lane?.name || item.algorithm,
      item.proof_difficulty ? number.format(item.proof_difficulty) : '—']) element('td',value,row);
    const id = element('td', '', row);
    const short = item.workshare || item.proof;
    const code = element('code',short ? short.slice(0,12)+'…'+short.slice(-8):'—',id);
    code.className='activity-id'; code.title=short || '';
    element('td',item.outcome==='published'?'Published — awaiting confirmation':item.outcome,row);
    element('td','Unverified',row);
    element('td','Unverified',row);
  }
  if (!(data.activity || []).length) {
    const empty=element('td','No ordinary workshares found yet.',element('tr',null,root));
    empty.colSpan=8; empty.className='activity-empty';
  }
  show('activity-note',data.worker_history_evictions ? 'Some older worker attribution totals have aged out of the bounded history.' : '');
}

function render(data) {
  const totals = Object.values(data.totals || {});
  const count = key => totals.reduce((sum, row) => sum + row[key], 0);
  const interval = data.uptime_seconds;
  show('version', data.version + ' · uptime ' + Math.floor(interval / 3600) + 'h ' + Math.floor((interval % 3600) / 60) + 'm');
  show('status', data.issuance_ready ? 'Issuing work' : data.status.replaceAll('_', ' '));
  byID('status').className = 'status ' + (data.issuance_ready ? 'ready' : 'waiting');
  show('accepted', number.format(count('accepted')));
  show('rejected', number.format(count('rejected')));
  show('rejection-rate', percent(count('rejected'), count('submitted')));
  show('peer-count', number.format(data.peer_count));
  show('rss', data.rss_bytes ? number.format(data.rss_bytes / 1048576) + ' MiB' : '—');
  show('cpu', number.format(data.cpu_percent_one_core) + '%');
  for (const axis of ['prime', 'region', 'zone']) show(axis, data.frontier?.[axis] ? number.format(data.frontier[axis]) : '—');
  show('frontier-status', (data.local_ready ? 'Local credit open' : 'Local credit fenced') +
    ' · ' + data.unresolved + ' pending observations');
  const workers = data.workers || [];
  show('worker-count', workers.length + (workers.length === 1 ? ' worker' : ' workers'));
  workerTable(workers);
  const modeLabel = data.publication_mode === 'off' ? 'Read-only • publication disabled' :
    data.publication_mode === 'sustained' ? 'Sustained publication enabled' : 'Pilot publication enabled';
  show('mode-badge', modeLabel);
  byID('mode-badge').className = 'mode-badge ' + (data.publication_mode === 'sustained' ? 'sustained' : '');
  show('publication-mode', modeLabel);
  const endpoints = byID('endpoints');
  endpoints.replaceChildren();
  lanes.forEach((lane,i)=>element('span',lane.name+' · '+(data.stratum_endpoints?.[i] || 'disabled'),endpoints));
  activityTable(data);
  const pub = byID('publication');
  pub.replaceChildren();
  const other = [];
  const columns = ['ordinary_qualified', 'publication_attempts', 'local_gossip_accepted', 'publication_withheld', 'full_block_class_local'];
  for (const lane of lanes) {
    const row = element('tr', null, pub);
    const stats = data.publication?.[lane.wire] || {};
    element('td', lane.name, row);
    for (const key of columns) element('td', number.format(stats[key] || 0), row);
    for (const [key, value] of Object.entries(stats)) {
      if (!columns.includes(key) && value) other.push(lane.name + ' ' + key.replaceAll('_', ' ') + ' ' + number.format(value));
    }
  }
  show('other-publication', other.join(' · '));
  charts(data.history || []);
  const last = data.history?.at(-1);
  show('updated', 'Last successful refresh ' + new Date().toLocaleTimeString() + (last ? ' · sample ' + new Date(last.unix * 1000).toLocaleTimeString() : ''));
}

async function refresh() {
  try {
    const response = await fetch('/api/v1/telemetry', { cache: 'no-store', signal: AbortSignal.timeout(4000) });
    if (!response.ok) throw new Error('telemetry response');
    render(await response.json());
  } catch {
    show('status', 'Telemetry unavailable');
    byID('status').className = 'status waiting';
  } finally {
    setTimeout(refresh, 5000);
  }
}

refresh();
