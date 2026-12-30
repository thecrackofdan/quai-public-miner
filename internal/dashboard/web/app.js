// SPDX-License-Identifier: GPL-3.0-only
// The dashboard owns one HTTP refresh cycle. Scene subscribers receive the
// most recent snapshot and its connection state through this adapter.
const byID = id => document.getElementById(id);
const show = (id, text) => {
  const element = byID(id);
  if (element.textContent !== text) element.textContent = text;
};
const whole = new Intl.NumberFormat('en-US');
const percent = new Intl.NumberFormat('en-US', { style: 'percent', maximumFractionDigits: 2, minimumFractionDigits: 2 });
const lanes = ['sha256', 'scrypt', 'kawpow'];
const phaseLabels = {
  startup: 'Startup',
  fresh_bootstrap: 'Fresh bootstrap',
  shutdown: 'Shutdown',
  shutting_down: 'Shutdown',
};

let latestData = null;
let lastRefreshAt = null;
let refreshInFlight = false;
let refreshTimer;
let runtimeTimer;
let closed = false;
let request;
const subscribers = new Set();

function updateRuntime() {
  if (!Number.isFinite(latestData?.uptime_seconds)) return;
  let seconds = latestData.uptime_seconds;
  if (document.body.dataset.telemetry === 'online' && phaseLabels[latestData.status] !== 'Shutdown') {
    seconds += Math.max(0, Math.floor((Date.now() - lastRefreshAt) / 1000));
  }
  const unit = (divisor, base) => String(Math.floor(seconds / divisor) % base).padStart(2, '0');
  show('telemetry-runtime', `${Math.floor(seconds / 86400)}d ${unit(3600, 24)}h ${unit(60, 60)}m ${unit(1, 60)}s`);
}

function renderStatus() {
  const state = document.body.dataset.telemetry;
  const data = latestData;
  const phase = state === 'offline' ? 'Telemetry disconnected'
    : state === 'error' ? 'Display error'
    : phaseLabels[data?.status] || (data?.issuance_ready ? 'Mining ready' : data ? 'Verification fenced' : 'Startup');
  show('mining-status', phase);
  byID('mining-status').parentElement?.setAttribute('data-tone', state === 'offline' || state === 'error' ? 'offline'
    : phase === 'Mining ready' ? 'live' : phase === 'Shutdown' ? 'offline' : 'waiting');
  const mode = data?.publication_mode;
  const suffix = state !== 'online' && mode ? ' · last snapshot' : '';
  show('publication-state', mode ? `Publication ${mode}${suffix}` : 'Publication awaiting telemetry');
  show('runtime-state', state === 'online' && phase !== 'Shutdown' ? 'Continuous uptime' : data ? 'Last reported uptime' : 'Awaiting telemetry');
  updateRuntime();
}

function render(data) {
  const totals = Object.values(data.totals || {});
  const rejected = totals.reduce((sum, lane) => sum + (Number(lane.rejected) || 0), 0);
  const submitted = totals.reduce((sum, lane) => sum + (Number(lane.submitted) || 0), 0);
  show('gross-rate', submitted ? percent.format(rejected / submitted) : '—');
  show('gross-count', `${whole.format(rejected)} / ${whole.format(submitted)} rejected / submitted`);
  show('telemetry-peers', Number.isFinite(data.peer_count) ? whole.format(data.peer_count) : '—');
  for (const layer of ['prime', 'region', 'zone']) {
    const height = data.frontier?.[layer];
    show('height-' + layer, Number.isFinite(height) ? whole.format(height) : 'Unverified');
  }
  lanes.forEach((lane, index) => {
    const workers = (data.workers || []).filter(worker => worker.algorithm === lane && worker.connection_status === 'connected').length;
    show('lane-' + index, `${workers} ${workers === 1 ? 'worker' : 'workers'} · ${data.template_ready?.[index] ? 'Ready' : 'Waiting'}`);
  });
}

function notify(listener, payload) {
  try {
    listener(payload);
  } catch (error) {
    console.error('Dashboard subscriber failed', error);
  }
}

function payload() {
  return { state: document.body.dataset.telemetry, data: latestData, receivedAt: lastRefreshAt };
}

window.QuaiDashboard = Object.freeze({
  subscribe(listener) {
    subscribers.add(listener);
    notify(listener, payload());
    return () => subscribers.delete(listener);
  },
});

async function refresh() {
  if (refreshInFlight || closed) return;
  refreshInFlight = true;
  const button = byID('refresh-button');
  button.disabled = true;
  try {
    let data;
    try {
      request = new AbortController();
      const timer = setTimeout(() => request.abort(), 4000);
      try {
        const response = await fetch('/api/v1/telemetry', { cache: 'no-store', signal: request.signal });
        if (!response.ok) {
          const warming = !latestData && response.status === 503 && (await response.text()).trim() === 'telemetry warming up';
          document.body.dataset.telemetry = warming ? 'waiting' : 'offline';
          return;
        }
        data = await response.json();
      } finally {
        clearTimeout(timer);
      }
    } catch {
      if (!closed) document.body.dataset.telemetry = 'offline';
      return;
    }
    if (closed) return;
    try {
      render(data);
      latestData = data;
      lastRefreshAt = Date.now();
      document.body.dataset.telemetry = 'online';
    } catch (error) {
      console.error('Dashboard display failed', error);
      document.body.dataset.telemetry = 'error';
    }
  } finally {
    refreshInFlight = false;
    request = null;
    button.disabled = false;
    if (!closed) {
      renderStatus();
      const snapshot = payload();
      for (const listener of [...subscribers]) notify(listener, snapshot);
      refreshTimer = setTimeout(refresh, 5000);
    }
  }
}

byID('refresh-button').addEventListener('click', () => {
  clearTimeout(refreshTimer);
  refresh();
});
window.addEventListener('pagehide', event => {
  if (event.persisted) return;
  closed = true;
  request?.abort();
  clearTimeout(refreshTimer);
  clearInterval(runtimeTimer);
  subscribers.clear();
});
runtimeTimer = setInterval(updateRuntime, 1000);
refresh();
