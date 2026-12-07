// SPDX-License-Identifier: GPL-3.0-only
'use strict';

const byID = id => document.getElementById(id);
const number = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 });
const difficultyNumber = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 9 });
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

function payoutCell(row, record) {
  const cell = tableCell(row, 'Payout', null);
  cell.className = 'payout-cell';
  const group = element('span', null, cell);
  group.className = 'value-group';
  const ledger = record.payout_ledger === 'Qi' ? 'Qi' : record.payout_ledger === 'QUAI' ? 'QUAI' : 'Unknown';
  const badge = element('span', ledger, group);
  badge.className = 'ledger ' + (ledger === 'QUAI' ? 'quai' : ledger === 'Qi' ? 'qi' : '');
  const address = record.payout_address;
  if (!isAddress(address)) return;
  if (ledger === 'QUAI') {
    explorerLink(group, shortID(address), explorerHome + 'address/' + address).title = address;
  } else {
    element('code', shortID(address), group).title = address;
    explorerLink(group, 'Explorer ↗', explorerHome);
  }
  copyControl(group, address, 'payout address');
}

function workerTable(workers, rootID, historical = false) {
  const root = byID(rootID);
  const expanded = new Set(Array.from(root.querySelectorAll('details[open]'), node => node.dataset.label));
  root.replaceChildren();
  if (!workers.length) element('p', historical ? 'No retained disconnected identities.' : 'No authorized workers connected.', root);
  for (const lane of lanes) {
    const group = workers.filter(w => w.algorithm === lane.stats);
    if (!group.length) continue;
    element('h3', lane.name, root);
    const scroll = element('div', null, root);
    scroll.className = 'scroll';
    const table = element('table', null, scroll);
    table.className = 'responsive-table worker-table';
    const head = element('tr', null, element('thead', null, table));
    const columns = ['Worker', 'Status', 'Payout', 'Estimated rate', 'Difficulty / mode', 'Submitted', 'Accepted', 'Rejected', 'Last accepted', 'Qualified', 'Published', 'Refusals'];
    for (const name of columns) {
      const cell = element('th', name, head);
      cell.scope = 'col';
      if (name === 'Payout') cell.className = 'payout-cell';
    }
    const body = element('tbody', null, table);
    for (const w of group) {
      const row = element('tr', null, body);
      const label = w.name || 'Default worker';
      const work = w.shares;
      const mode = w.mode === 'vardiff' ? 'VarDiff' : w.mode;
      tableCell(row, columns[0], label + (w.sessions > 1 ? ' (' + w.sessions + ' sessions)' : ''));
      tableCell(row, columns[1], w.connection_status).className = 'status-cell';
      payoutCell(row, w);
      const values = [historical ? '—' : rate(w.estimated_hashes_per_second),
        historical ? '—' : (w.difficulty ? difficultyNumber.format(w.difficulty) : '—') + ' · ' + (mode || '—'),
        number.format(work.submitted), number.format(work.accepted),
        number.format(work.rejected) + ' · ' + percent(work.rejected, work.submitted),
        w.last_accepted ? new Date(w.last_accepted).toLocaleTimeString() : '—',
        number.format(w.ordinary_qualified || 0), number.format(w.published || 0)];
      values.forEach((value, i) => tableCell(row, columns[i + 3], value));
      const cell = tableCell(row, columns.at(-1), null);
      const reasons = Object.entries(work.rejected_by_reason || {}).filter(([, count]) => count > 0);
      if (!reasons.length) cell.textContent = '—';
      else {
        const details = element('details', null, cell);
        details.className = 'details-reasons';
        details.dataset.label = JSON.stringify([lane.stats, w.payout_address, label]);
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
  context.strokeStyle = '#3b3d3f';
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
  }
  if (!(data.activity || []).length) {
    const empty=element('td','No ordinary workshares found yet.',element('tr',null,root));
    empty.colSpan=7; empty.className='activity-empty';
  }
  show('activity-note',data.worker_history_evictions ? 'Some older worker attribution totals have aged out of the bounded history.' : '');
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
  show('peer-count', number.format(data.peer_count));
  show('rss', data.rss_bytes ? number.format(data.rss_bytes / 1048576) + ' MiB' : '—');
  show('cpu', number.format(data.cpu_percent_one_core) + '%');
  for (const axis of ['prime', 'region', 'zone']) show(axis, data.frontier?.[axis] ? number.format(data.frontier[axis]) : '—');
  show('frontier-status', (data.local_ready ? 'Local credit open' : 'Local credit fenced') +
    ' · ' + data.unresolved + ' pending observations');
  const workers = data.workers || [];
  show('worker-count', workers.length + (workers.length === 1 ? ' worker' : ' workers'));
  workerTable(workers, 'workers');
  const history = data.historical_workers || [];
  byID('historical-panel').hidden = !history.length;
  show('historical-count', '(' + history.length + ')');
  workerTable(history, 'historical-workers', true);
  ['sha-rate', 'scrypt-rate', 'kawpow-rate'].forEach((id, i) => {
    const total = workers.filter(w => w.algorithm === lanes[i].stats)
      .reduce((sum, w) => sum + (w.estimated_hashes_per_second || 0), 0);
    show(id, rate(total));
  });
  const modeLabel = data.publication_mode === 'off' ? 'Read-only • publication disabled' :
    data.publication_mode === 'sustained' ? 'Sustained publication enabled' : 'Pilot publication enabled';
  show('mode-badge', modeLabel);
  byID('mode-badge').className = 'mode-badge ' + (data.publication_mode === 'sustained' ? 'sustained' : '');
  show('publication-mode', modeLabel);
  const endpoints = byID('endpoints');
  endpoints.replaceChildren();
  lanes.forEach((lane, i) => {
    const endpoint = data.stratum_endpoints?.[i];
    const status = !endpoint ? 'disabled' : laneReady[i] ? 'template ready' : 'waiting for template';
    element('span', lane.name + ' · ' + (endpoint || 'disabled') + (endpoint ? ' · ' + status : ''), endpoints);
  });
  activityTable(data);
  const pub = byID('publication');
  pub.replaceChildren();
  const other = [];
  const columns = ['ordinary_qualified', 'publication_attempts', 'local_gossip_accepted', 'publication_withheld', 'full_block_class_local'];
  for (const lane of lanes) {
    const row = element('tr', null, pub);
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
