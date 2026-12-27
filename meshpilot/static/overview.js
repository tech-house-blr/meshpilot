/* Overview: every machine by what you can do with it now, what needs attention, and recent activity. */
P.overview = () => {
  const OSN = {linux: 'Linux', windows: 'Windows', macos: 'macOS', android: 'Android', ios: 'iOS'};
  main.innerHTML = `<div class="page">${head('Overview')}<p class="muted" id="os">Reading the mesh</p>
    <div class="ovg"><section id="live">${skel(5)}</section><aside><h2>Needs attention</h2><div id="on"></div><h2>Recent activity</h2><div id="oa"></div></aside></div></div>`;
  const ago = t => { const s = Math.max(0, Date.now() / 1000 - t); return s < 60 ? 'just now' : s < 3600 ? Math.floor(s / 60) + ' min ago' : s < 86400 ? Math.floor(s / 3600) + ' h ago' : Math.floor(s / 86400) + ' d ago' };
  const EVENTS = {'login': 'Signed in', 'logout': 'Signed out', 'machines.connect': 'Screen opened', 'machines.disconnect': 'Screen closed', 'agent.enrol': 'Agent added', 'devices.update': 'Agent update', 'devices.revoke': 'Agent revoked', 'devices.remove': 'Agent removed', 'devices.enrol-code': 'Enrolment code created', 'machines.probe': 'Machine scanned', 'sessions.revoke': 'Session signed out', 'sessions.revoke-others': 'Other sessions signed out', 'session.rejected': 'Session rejected'};
  const load = async () => {
    const [m, d, a] = await Promise.all([get('/api/machines'), get('/api/devices'), get('/api/audit')]); if (page != 'overview') return;
    const dev = Object.fromEntries(d.devices.map(x => [x.id, x]));
    const mine = m.machines.filter(x => x.owned && x.state != 'gone'), others = m.machines.length - mine.length;
    const on = mine.filter(x => x.online || x.is_self);
    $('#os').textContent = `${on.length} online, ${mine.length - on.length} offline` + (others ? `, ${others} belong${others == 1 ? 's' : ''} to other people` : '');
    const note = x => { const v = dev[x.agent]; if (!v) return x.is_self ? 'Runs Mesh Pilot' : 'No agent'; if (!v.online) return x.online ? 'Agent not answering' : 'Agent installed'; return v.screen == 'live' ? 'Screen: live video' : v.screen ? 'Screen: screenshots' : 'Agent ready' };
    const ready = x => x.agent && x.can_connect && dev[x.agent] && dev[x.agent].online;
    const row = x => `<div class="ovr"><div><b>${esc(x.name)}</b><div class="muted sm">${esc(OSN[x.os] || x.os)}</div></div><div>${x.online || x.is_self ? chip('online', 'ok') : chip('offline')}</div><div class="muted">${note(x)}</div><div>${ready(x) ? `<a class="btn primary" href="#desktop?d=${encodeURIComponent(x.agent)}">Connect</a>` : ''}</div></div>`;
    const groups = [['Ready to connect', on.filter(ready)], ['Online', on.filter(x => !ready(x))], ['Offline', mine.filter(x => !on.includes(x))]];
    $('#live').innerHTML = groups.filter(g => g[1].length).map(([t, l]) => `<h2>${t}</h2>${l.map(row).join('')}`).join('') || '<div class="empty">No machines found. <a href="#machines">Add an agent</a>.</div>';
    const need = [];
    d.devices.filter(v => v.active).forEach(v => {
      if (v.can_update) need.push([v.name, `Agent ${v.version || ''} can be updated to ${d.latest_version}.`]);
      if (v.wifi_warning) need.push([v.name, v.wifi_warning]);
      if (v.update && ['failed', 'rolled_back'].includes(v.update.state)) need.push([v.name, v.update.message || 'The last update did not finish.']);
    });
    Object.entries(m.errors).forEach(([k, v]) => need.push([k, v]));
    $('#on').innerHTML = need.length ? need.map(([n, t]) => `<p><a href="#machines"><b>${esc(n)}</b></a><br><span class="muted">${esc(t)}</span></p>`).join('') : '<p class="muted">Nothing right now.</p>';
    const name = e => (dev[e.resource] || dev[(e.detail || {}).id] || {}).name;
    $('#oa').innerHTML = a.entries.slice(0, 6).map(e => `<p>${esc(EVENTS[e.event] || e.event)}${name(e) ? ' on ' + esc(name(e)) : ''}${e.outcome == 'ok' ? '' : ' ' + chip(e.outcome)}<br><span class="muted">${esc(ago(e.ts))}</span></p>`).join('') || '<p class="muted">No activity yet.</p>';
  };
  every(load, 10000);
};

/* command palette */
(() => {
  const dlg = document.createElement('dialog'); dlg.id = 'pal'; dlg.setAttribute('aria-label', 'Jump to');
  dlg.innerHTML = '<input id="pq" autocomplete="off" placeholder="Jump to a page or run an action" aria-label="Jump to"><ul id="pl" role="listbox"></ul>';
  document.body.appendChild(dlg);
  const pages = ['overview', 'machines', 'activity', 'users', 'settings'];
  const cmds = [...pages.map(p => ({n: 'Go to ' + p[0].toUpperCase() + p.slice(1), f: () => { location.hash = p }})),
    {n: 'Log out', f: () => { location = '/logout' }}];
  let sel = 0, list = cmds;
  const draw = () => { $('#pl').innerHTML = list.length ? list.map((c, i) => `<li role="option" aria-selected="${i == sel}" data-i="${i}">${esc(c.n)}</li>`).join('') : '<li class="muted">Nothing matches</li>' };
  const open = () => { $('#pq').value = ''; list = cmds; sel = 0; draw(); dlg.showModal(); $('#pq').focus() };
  const run = i => { const c = list[i]; if (!c) return; dlg.close(); c.f() };
  $('#pq').oninput = e => { const q = e.target.value.toLowerCase(); list = cmds.filter(c => c.n.toLowerCase().includes(q)); sel = 0; draw() };
  $('#pq').onkeydown = e => { if (e.key == 'ArrowDown') { sel = Math.min(sel + 1, list.length - 1); draw(); e.preventDefault() } else if (e.key == 'ArrowUp') { sel = Math.max(sel - 1, 0); draw(); e.preventDefault() } else if (e.key == 'Enter') run(sel) };
  $('#pl').onclick = e => { const li = e.target.closest('[data-i]'); if (li) run(+li.dataset.i) };
  dlg.addEventListener('click', e => { if (e.target == dlg) dlg.close() });
  addEventListener('keydown', e => { const t = e.target.tagName; if ((e.key == 'k' && (e.ctrlKey || e.metaKey)) || (e.key == '/' && !['INPUT', 'SELECT', 'TEXTAREA'].includes(t))) { e.preventDefault(); open() } });
  const b = document.getElementById('jump'); if (b) b.onclick = open;
})();
nav();
