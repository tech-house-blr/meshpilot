/* Settings. */
/* ---------- settings ---------- */
P.settings = () => {
  const S = getSet();
  const seg = (key, opts) => `<div class="seg" role="radiogroup" data-k="${key}">${opts.map(([v, l]) => `<button type="button" role="radio" data-v="${v}" aria-checked="${String(S[key]) == String(v)}">${l}</button>`).join('')}</div>`;
  const row = (t, d, ctl) => `<div class="srow"><div><div class="st">${t}</div><div class="sd muted">${d}</div></div><div>${ctl}</div></div>`;
  main.innerHTML = `<div class="page">${head('Settings')}
  <div class="surface"><div class="head"><h2>Appearance</h2></div><div class="sbody">
    ${row('Theme', 'Dark graphite, light paper, or follow this device.', seg('theme', [['dark', 'Dark'], ['light', 'Light'], ['system', 'System']]))}
    ${row('Accent colour', 'Used for selection, primary actions and the active page.', `<div class="swatches" role="radiogroup" data-k="accent">${ACCENTS.map(([k, h, l]) => `<button type="button" role="radio" class="sw2" data-v="${k}" aria-checked="${S.accent == k}" style="--h:${h}"><i></i><span>${l}</span></button>`).join('')}</div>`)}
    ${row('Density', 'Spacing and table row height.', seg('density', [['compact', 'Compact'], ['normal', 'Normal'], ['spacious', 'Spacious']]))}
    ${row('Text size', 'Scales all text and controls.', seg('text', [['small', 'Small'], ['normal', 'Default'], ['large', 'Large']]))}
  </div></div>
  <div class="srow end"><span class="muted sm">Saved in this browser only. Other devices keep their own settings.</span><button class="btn" id="rst" type="button">Reset to defaults</button></div></div>`;
  const upd = (k, v) => { const n = getSet(); n[k] = v; saveSet(n) };
  main.querySelectorAll('[data-k]').forEach(g => g.onclick = e => { const b = e.target.closest('[data-v]'); if (!b) return; let v = b.dataset.v; upd(g.dataset.k, v); g.querySelectorAll('[data-v]').forEach(x => x.setAttribute('aria-checked', x == b)) });
  $('#rst').onclick = () => { saveSet(Object.assign({}, SET_DEFAULT)); P.settings() };
};
