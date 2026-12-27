/* Machines: every node on the mesh, what it is, and what Mesh Pilot can do with it. */
P.machines = () => {
  let list = [], errs = {}, filt = '';
  const OSN = {linux: 'Linux', windows: 'Windows', macos: 'macOS', android: 'Android', ios: 'iOS'};
  main.innerHTML = `<div class="page">${head('Machines')}<div id="live">
    <div id="merr" class="notice" hidden></div>
    <div class="surface"><div class="head"><div><h2 id="mt">Mesh</h2><div class="muted sm" id="ms">Reading the mesh</div></div>
      <div class="acts"><input id="mq" placeholder="Filter machines" size="22" aria-label="Filter machines"><button class="btn" type="button" id="mr">Refresh</button></div></div>
      <div id="mb"><div class="loading">${skel(3)}</div></div></div>
    <div class="surface"><div class="head"><div><h2>Agents</h2><div class="muted sm" id="ds">Reading agents</div></div>
      <div class="acts"><button class="btn" type="button" id="da">Add an agent</button></div></div>
      <div id="dn" class="notice" hidden></div><div id="db"></div></div></div></div>`;
  // One chip per protocol that is not ruled out. Colour shows how sure we are; the tooltip shows the evidence and who may use it.
  const CAPCLS = {available: 'ok', authenticated: 'ok', detected: 'amber', error: 'bad'};
  const caps = m => {
    const c = m.capabilities || []; if (!c.length) return '<span class="muted">not scanned</span>';
    const shown = c.filter(x => x.state != 'unavailable' && x.state != 'unknown');
    if (!shown.length) return '<span class="muted">none found</span>';
    return shown.map(x => {
      const tip = `${x.state}${x.fresh ? '' : ' (stale)'}: ${x.evidence}${x.detail ? ' [' + x.detail + ']' : ''}. ${x.authorization.allowed ? 'You may use it.' : x.authorization.reason}`;
      return `<span class="chip ${CAPCLS[x.state] || ''}" title="${esc(tip)}">${esc(x.protocol.toUpperCase())}${x.state == 'detected' ? ' ?' : ''}</span>`;
    }).join(' ');
  };
  const draw = () => {
    const q = filt.toLowerCase(), rows = list.filter(m => !q || (m.name + m.os + m.owner).toLowerCase().includes(q));
    const on = list.filter(m => m.state == 'online').length;
    $('#mt').textContent = `${list.length} machine${list.length == 1 ? '' : 's'}`; $('#ms').textContent = `${on} online`;
    $('#merr').hidden = !Object.keys(errs).length; $('#merr').textContent = Object.entries(errs).map(([k, v]) => `${k}: ${v}`).join('. ');
    $('#mb').innerHTML = !rows.length ? '<div class="empty">No machines match.</div>' : `<div class="tw"><table class="stack"><thead><tr><th>Name</th><th>System</th><th>Status</th><th>Owner</th><th>Address</th><th>Protocols</th><th><span class="visually-hidden">Actions</span></th></tr></thead><tbody>${rows.map(m => {
      const st = m.state == 'gone' ? chip('gone') : m.state == 'stale' ? chip('status unknown', 'amber') : m.is_self ? chip('this machine', 'ok') : m.online ? chip('online', 'ok') : chip('offline');
      const acc = m.owned ? 'Yours' : esc(m.owner || 'Shared');
      return `<tr><td data-l="Name"><strong>${esc(m.name)}</strong></td><td data-l="System">${esc(OSN[m.os] || m.os)}</td><td data-l="Status">${st}</td><td class="muted" data-l="Owner">${acc}${m.owned ? '' : ' ' + chip('view only')}</td><td class="m muted" data-l="Address">${esc(m.addresses[0] || '')}</td><td data-l="Protocols">${caps(m)}</td><td class="r" data-l="">${m.agent && m.can_connect && m.online ? `<button class="btn s primary" type="button" data-connect="${esc(m.agent)}">Connect</button> ` : ''}${m.can_scan && !m.is_self ? `<button class="btn s" type="button" data-scan="${esc(m.id)}">Scan</button>` : ''}</td></tr>`;
    }).join('')}</tbody></table></div>`;
  };
  async function load(force) {
    const r = await get('/api/machines' + (force ? '?force=1' : '')); if (page != 'machines') return;
    list = r.machines; errs = r.errors; draw();
  }
  const open = e => { const c = e.target.closest('[data-connect]'); if (!c) return false; location.hash = 'desktop?d=' + encodeURIComponent(c.dataset.connect); return true };
  $('#mb').onclick = async e => {
    if (open(e)) return;
    const b = e.target.closest('[data-scan]'); if (!b) return; b.disabled = true; b.textContent = 'Scanning';
    try { const r = await post('/api/machines/probe', {id: b.dataset.scan}); if (r.error) toast(r.error); else { const m = list.find(x => String(x.id) == b.dataset.scan); if (m) m.capabilities = r.capabilities } } catch { toast('Scan failed') }
    draw();
  };
  // Agents: machines that run the Mesh Pilot agent and enrolled with a one-time code.
  let devs = [], sfp = '';
  const when = t => t ? new Date(t * 1000).toLocaleString() : 'never';
  let latest = '';
  const UPD = {running: ['updating', 'amber'], failed: ['update failed', 'bad'], rolled_back: ['rolled back', 'bad']};
  const ver = d => {
    if (!d.online) return '';
    const u = d.update && UPD[d.update.state];
    return (d.version ? esc(d.version) : 'unknown (reinstall once)') + (u ? ` <span title="${esc(d.update.message || '')}">${chip(u[0], u[1])}</span>` : '') + (u && d.update.message ? `<div class="sm muted">${esc(d.update.message)}</div>` : '');
  };
  const screen = d => !d.online || !d.screen ? '' : d.screen == 'live' ? '<div class="sm">Live video</div>' : `<div class="sm">Screenshots</div><div class="sm muted note">${esc(d.screen_note || '')}</div>`;
  const drawDevs = () => {
    const act = devs.filter(d => d.active).length, on = devs.filter(d => d.online).length;
    $('#ds').textContent = devs.length ? `${on} online of ${act} enrolled, ${devs.length - act} revoked · server key ${sfp}` : `None yet · server key ${sfp}`;
    $('#db').innerHTML = !devs.length ? '<div class="empty">No agents enrolled. Add one to share a machine\'s screen.</div>' : `<div class="tw"><table class="stack"><thead><tr><th>Name</th><th>System</th><th>Status</th><th>Version and screen</th><th>Address</th><th>Key</th><th>Enrolled</th><th>Last seen</th><th></th></tr></thead><tbody>${devs.map(d =>
      `<tr><td data-l="Name"><strong>${esc(d.name)}</strong></td><td data-l="System">${esc(OSN[d.os] || d.os)}</td><td data-l="Status">${!d.active ? chip('revoked', 'bad') : d.online ? chip('online', 'ok') : chip('not answering', 'amber')}</td><td class="muted" data-l="Version and screen">${ver(d)}${screen(d)}${d.online && d.wifi_warning ? `<div class="sm muted note">${esc(d.wifi_warning)}</div>` : ''}</td><td class="m muted" data-l="Address">${esc(d.addr || '')}</td><td class="m muted" data-l="Key">${esc(d.fingerprint)}</td><td class="muted" data-l="Enrolled">${esc(when(d.enrolled))}</td><td class="muted" data-l="Last seen">${esc(when(d.last_seen))}</td><td class="r" data-l="">${d.active ? `${d.online ? `<button class="btn s primary" type="button" data-connect="${esc(d.id)}">Connect</button> ` : ''}${d.can_update && !(d.update && d.update.state == 'running') ? `<button class="btn s" type="button" data-update="${esc(d.id)}" data-n="${esc(d.name)}">Update</button> ` : ''}<button class="btn s bad" type="button" data-revoke="${esc(d.id)}" data-n="${esc(d.name)}">Revoke</button>` : `<button class="btn s bad" type="button" data-remove="${esc(d.id)}" data-n="${esc(d.name)}">Remove</button>`}</td></tr>`).join('')}</tbody></table></div>`;
  };
  async function loadDevs() { const r = await get('/api/devices'); if (page != 'machines') return; devs = r.devices; sfp = r.server_fingerprint; latest = r.latest_version; drawDevs() }
  $('#da').onclick = async () => {
    $('#da').disabled = true;
    try {
      const r = await post('/api/devices/enrol-code', {});
      if (!r.ok) { toast(r.error || 'Could not create a code'); return }
      const n = $('#dn'); n.hidden = false;
      const cmd = `curl -fsSL ${location.origin}/install | sh -s -- --server ${location.origin} --code ${r.code}`;
      const win = `& ([scriptblock]::Create((irm ${location.origin}/install.ps1))) -Server ${location.origin} -Code '${r.code}'`;
      const row = (id, text) => `<br><code id="${id}cmd">${esc(text)}</code> <button class="btn s" type="button" id="${id}cp">Copy</button><br>`;
      n.innerHTML = `On a Linux machine, signed in to its desktop (not as root), run:${row('d', cmd)}On a Windows machine, signed in, run in PowerShell:${row('w', win)}It downloads the agent, checks it, enrols it and starts it, and installs ffmpeg if it is missing (add <code>--no-ffmpeg</code> on Linux or <code>-NoFFmpeg</code> on Windows to skip that). The code works once, so use one of the two, and expires in ${Math.round(r.expires_in / 60)} minutes. The installer prints the server key it pinned: it should be <strong>${esc(r.server_fingerprint)}</strong>. The machine needs Tailscale; otherwise add <code>--addr IP</code> (Windows: <code>-Addr IP</code>).`;
      for (const [id, text] of [['d', cmd], ['w', win]]) $(`#${id}cp`).onclick = () => navigator.clipboard && navigator.clipboard.writeText(text).then(() => toast('Command copied'), () => toast('Could not copy; select the text instead'));
    } catch (e) { if (e !== 0) toast('Could not create a code') } finally { $('#da').disabled = false }
  };
  $('#db').onclick = async e => {
    if (open(e)) return;
    const u = e.target.closest('[data-update]');
    if (u) {
      if (!await ask(`Update ${u.dataset.n} to ${latest}? The agent restarts, which ends any open screen. If the new version does not start, the old one is put back.`)) return;
      try { const r = await post('/api/devices/update', {id: u.dataset.update}); toast(r.ok ? 'Update started' : r.error || 'Could not update'); await loadDevs() } catch (x) { if (x !== 0) toast('Could not update') }
      return;
    }
    const m = e.target.closest('[data-remove]');
    if (m) {
      if (!await ask(`Remove ${m.dataset.n} from the list? The audit log keeps its history.`)) return;
      try { const r = await post('/api/devices/remove', {id: m.dataset.remove}); toast(r.ok ? 'Removed' : r.error || 'Could not remove'); await loadDevs() } catch (x) { if (x !== 0) toast('Could not remove') }
      return;
    }
    const b = e.target.closest('[data-revoke]'); if (!b) return;
    if (!await ask(`Revoke ${b.dataset.n}? The server will stop trusting this agent. It cannot be undone; the machine would have to enrol again.`)) return;
    try { const r = await post('/api/devices/revoke', {id: b.dataset.revoke}); if (r.ok) toast('Revoked'); else toast(r.error || 'Could not revoke'); await loadDevs() } catch (x) { if (x !== 0) toast('Could not revoke') }
  };
  loadDevs().catch(x => { if (x !== 0) $('#db').innerHTML = errbox(x) });
  $('#mq').oninput = e => { filt = e.target.value; draw() };
  $('#mr').onclick = () => Promise.all([load(true), loadDevs()]).then(() => toast('Refreshed'));
  load().catch(e => { if (e !== 0) $('#mb').innerHTML = errbox(e) });
  const t = setInterval(() => { if (page == 'machines') { load().catch(() => {}); loadDevs().catch(() => {}) } }, 10000); timers.push(t);
};
