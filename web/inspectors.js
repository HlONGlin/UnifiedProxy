(() => {
  const isRemote = Boolean(document.documentElement.dataset.nodeId);
  const pending = [];
  let base = '', publication = null, busy = false, busyStage = '', review = null, draftVersion = 0;
  const pill = $('#commit-pill');
  const notice = $('#commit-status');
  const controls = Array.from(pill.querySelectorAll('button'));
  const mihomo = () => window.UPMihomoDraft;
  const persisted = () => app.state?.state?.inbounds || [];
  const editorRevisions = new WeakMap();

  const inboundId = change => change.inbound?.id || change.inboundId;
  const clientId = change => change.client?.id || change.clientId;
  const isDirty = () => Boolean(pending.length || mihomo()?.current() || publication);

  function inbounds() {
    if (!pending.length || publication) return persisted();
    const projected = new Map(persisted().map(inbound => [inbound.id, inbound]));
    for (const change of pending) {
      const id = inboundId(change);
      const prior = projected.get(id);
      if (change.kind === 'inbound') {
        projected.set(id, {...prior, ...change.inbound});
      } else if (change.kind === 'delete-inbound') {
        projected.delete(id);
      } else if (prior && change.kind === 'enable-inbound') {
        projected.set(id, {...prior, enabled:change.enabled});
      } else if (prior) {
        const clients = new Map((prior.clients || []).map(client => [client.id, client]));
        const key = clientId(change);
        if (change.kind === 'client') clients.set(key, {...clients.get(key), ...change.client});
        if (change.kind === 'delete-client') clients.delete(key);
        projected.set(id, {...prior, clients:Array.from(clients.values())});
      }
    }
    return Array.from(projected.values());
  }

  function update() {
    const dirty = isDirty();
    if (dirty) base ||= app.state?.draftRevision || '';
    else base = '';
    pill.hidden = !dirty;
    document.body.classList.toggle('has-draft', dirty);
    pill.setAttribute('aria-busy', String(busy));
    const count = pending.length + Number(Boolean(mihomo()?.current()));
    if (busy && busyStage) notice.textContent = busyStage;
    else notice.textContent = publication ? upT('draft.sent') : upT('draft.count', {n:count});
    if (base && !busy && !publication && base !== app.state?.draftRevision) notice.textContent = upT('draft.stale');
    for (const button of controls) button.disabled = busy || !base;
    const applyButton = $('#draft-apply');
    const applyKey = publication ? 'draft.retry' : isRemote ? 'draft.publish' : 'draft.apply';
    applyButton.dataset.i18n = applyKey;
    applyButton.textContent = upT(applyKey);
  }

  function canEdit(form) {
    if (busy || publication || !app.state?.draftRevision) {
      toast(upT(busy || publication ? 'draft.wait' : 'shell.loading'), true);
      return false;
    }
    const opened = editorRevisions.get(form);
    if ((base && base !== app.state.draftRevision) ||
        (form && (opened?.revision !== app.state.draftRevision || opened?.version !== draftVersion))) {
      toast(upT('draft.stale'), true);
      return false;
    }
    return true;
  }

  function begin(form) {
    if (!form || !canEdit()) return false;
    editorRevisions.set(form, {revision:app.state.draftRevision, version:draftVersion});
    return true;
  }

  function stageFrom(form, ...changes) {
    if (!form || !canEdit(form)) return false;
    return stage(...changes);
  }

  function stage(...changes) {
    if (!canEdit()) return false;
    for (const change of changes) {
      const id = inboundId(change), client = clientId(change);
      const replaced = pending.filter(item => inboundId(item) === id && (
        change.kind === 'inbound' || change.kind === 'delete-inbound' ||
        (change.kind === 'enable-inbound' && item.kind === 'enable-inbound') ||
        (client && client === clientId(item))
      ));
      for (const item of replaced) pending.splice(pending.indexOf(item), 1);
      const original = persisted().find(inbound => inbound.id === id);
      if (change.kind === 'delete-inbound' && !original) continue;
      if (change.kind === 'enable-inbound') {
        const staged = pending.find(item => item.kind === 'inbound' && inboundId(item) === id);
        if (staged) { staged.inbound.enabled = change.enabled; continue; }
        if (original?.enabled === change.enabled) continue;
      }
      if (change.kind === 'delete-client') {
        const parent = pending.find(item => item.kind === 'inbound' && inboundId(item) === id)?.inbound || original;
        if (!parent?.clients?.some(item => item.id === client)) continue;
      }
      pending.push(structuredClone(change));
    }
    draftVersion++;
    changed();
    renderInboundTable();
    return true;
  }

  function payload() {
    if (publication) return {};
    return {base: isDirty() ? base : '', changes: pending, mihomo: mihomo()?.current()};
  }

  function request(action, data = payload()) {
    return api('/api/config-draft?action=' + action, {method:'POST', body:JSON.stringify(data)});
  }

  function setBusy(value, stage = '') {
    busy = value;
    busyStage = value ? stage : '';
    mihomo()?.syncButtons();
    update();
  }

  function clear() {
    draftVersion++;
    pending.length = 0;
    publication = null;
    review = null;
    mihomo()?.reset();
    changed();
    renderInboundTable();
  }

  async function validate() {
    if (busy || !base) return;
    setBusy(true);
    try {
      const result = await request('validate', publication ? {base:publication.revision} : payload());
      if (result.fleetTask) await waitForNodeTask(result.fleetTask);
      toast(upT('draft.valid'));
    } catch (error) { toast(error.message, true); }
    finally { setBusy(false); }
  }

  async function apply() {
    if (busy || !base || !isDirty() || (!publication && !canEdit())) return;
    const zh = (window.upGetLang?.() || 'zh-CN').startsWith('zh');
    setBusy(true, isRemote ? (zh ? '正在下发配置…' : 'Publishing configuration…') : (zh ? '正在应用配置…' : 'Applying configuration…'));
    try {
      const data = publication ? {base: publication.revision, retryRevision: publication.desiredRevision} : payload();
      review = null;
      const result = await request('apply', data);
      if (result.fleetTask && result.online) {
        publication = result;
        setBusy(true, zh ? '等待节点热重载生效…' : 'Waiting for node reload…');
        await waitForNodeTask(result.fleetTask);
      }
      setBusy(true, zh ? '正在同步最新状态…' : 'Refreshing state…');
      await refresh({fresh:true});
      clear();
      (document.querySelector('.canvas-header button:not([disabled])') || $('#nav [aria-current]'))?.focus({preventScroll:true});
      toast(upT(result.fleetTask && !result.online ? 'draft.sent' : 'draft.applied'));
    } catch (error) {
      if (publication) await refresh({fresh:true});
      toast(error.message, true);
    } finally { setBusy(false); }
  }

  function drawer(id, title, wide = false) {
    const backdrop = document.createElement('div');
    backdrop.id = id;
    backdrop.className = 'modal-backdrop';
    backdrop.innerHTML = `<section class="modal-panel${wide ? ' drawer-wide' : ''}"><header class="modal-titlebar"><span data-i18n="${title}"></span><button type="button" class="modal-close" data-i18n-title="common.close">${SF('close')}</button></header><div class="modal-content inspector-body"></div></section>`;
    backdrop.firstElementChild.querySelector('.modal-close').onclick = () => { closeModal(backdrop); backdrop.remove(); };
    backdrop.onclick = event => { if (event.target === backdrop) backdrop.querySelector('.modal-close').click(); };
    document.body.append(backdrop);
    const body = backdrop.querySelector('.inspector-body');
    return {backdrop, body, open: () => openModal(id)};
  }

  function message(body, value, error = false) {
    const note = document.createElement('p');
    note.className = 'inspector-message';
    note.dataset.error = String(error);
    note.setAttribute('role', error ? 'alert' : 'status');
    note.textContent = value;
    body.append(note);
    return note;
  }

  function diffLines(before, after) {
    const old = before.split('\n'), next = after.split('\n');
    const lines = [];
    let i = 0, j = 0;
    const lookAhead = 80;
    while (i < old.length || j < next.length) {
      if (i < old.length && j < next.length && old[i] === next[j]) {
        lines.push(['', old[i++]]);
        j++;
        continue;
      }
      let remove = 1, add = 1;
      if (j === next.length) add = 0;
      else if (i === old.length) remove = 0;
      else {
        const oldMatch = old.slice(i + 1, i + lookAhead).indexOf(next[j]);
        const newMatch = next.slice(j + 1, j + lookAhead).indexOf(old[i]);
        if (oldMatch >= 0 && (newMatch < 0 || oldMatch <= newMatch)) { remove = oldMatch + 1; add = 0; }
        else if (newMatch >= 0) { remove = 0; add = newMatch + 1; }
      }
      while (remove--) lines.push(['removed', old[i++]]);
      while (add--) lines.push(['added', next[j++]]);
    }
    return lines;
  }

  function renderDiff(body, label, before, after) {
    const heading = document.createElement('h3');
    heading.dataset.i18n = label;
    heading.textContent = upT(label);
    body.append(heading);
    if (before === after) { message(body, upT('draft.noDiff')); return; }
    const block = document.createElement('pre');
    block.className = 'inspector-diff';
    for (const [kind, line] of diffLines(before, after)) {
      const span = document.createElement('span');
      span.className = kind;
      span.textContent = (kind === 'added' ? '+ ' : kind === 'removed' ? '− ' : '  ') + line;
      block.append(span);
    }
    body.append(block);
  }

  async function diff() {
    const panel = drawer('draft-diff-drawer', 'draft.diff', true);
    message(panel.body, upT('shell.loading'));
    panel.open();
    try {
      const data = publication && review ? review : await request('preview');
      panel.body.replaceChildren();
      renderDiff(panel.body, 'drawer.liveYaml', data.before, data.config);
      renderDiff(panel.body, 'draft.managed', data.beforeModel, data.model);
    } catch (error) { panel.body.replaceChildren(); message(panel.body, error.message, true); }
  }

  function yaml() {
    const panel = drawer('yaml-route-drawer', 'hub.yamlRoute', true);
    const tabs = document.createElement('div');
    panel.body.before(tabs);
    const yamlPage = document.createElement('div');
    yamlPage.className = 'inspector-page';
    yamlPage.innerHTML = `<label><span data-i18n="drawer.liveYaml"></span><textarea class="inspector-code" rows="22" readonly spellcheck="false"></textarea></label><div class="inspector-actions" hidden><button type="button" class="outline-btn" data-i18n="common.copy"></button><button type="button" class="outline-btn" data-i18n="modal.downloadYaml"></button></div>`;
    const code = yamlPage.querySelector('textarea');
    const [copy, download] = yamlPage.querySelectorAll('.inspector-actions button');
    copy.onclick = () => copyShareText(code.value, upT('msg.configCopied'));
    download.onclick = () => downloadText('config.yaml', code.value, 'application/x-yaml;charset=utf-8');
    const route = document.createElement('form');
    route.className = 'route-form';
    route.innerHTML = `<label><span data-i18n="drawer.destination"></span><input name="host" required placeholder="example.org"></label><label><span data-i18n="drawer.resolvedIP"></span><input name="ip" placeholder="192.0.2.1"></label><label><span data-i18n="drawer.port"></span><input type="number" name="port" min="1" max="65535" placeholder="443"></label><label><span data-i18n="drawer.network"></span><select name="network"><option value="">—</option><option value="tcp">TCP</option><option value="udp">UDP</option></select></label><button class="primary-btn" data-i18n="drawer.test"></button>`;
    route.onsubmit = async event => {
      event.preventDefault();
      const button = route.querySelector('button');
      const values = new FormData(route);
      route.querySelector('.inspector-message')?.remove();
      button.disabled = true;
      try {
        const result = await request('route', {...payload(), route:{host:values.get('host'), ip:values.get('ip'), port:Number(values.get('port')), network:values.get('network')}});
        const text = result.indeterminate ? upT('drawer.routeUnknown', {rule:result.rule}) : [result.rule, result.target].filter(Boolean).join('\n') || upT('hub.noMatches');
        message(route, text);
      } catch (error) { message(route, error.message, true); }
      finally { button.disabled = false; }
    };
    panel.body.append(yamlPage, route);
    UPDrawers.tabs(tabs, [['yaml','drawer.liveYaml'],['route','drawer.routeTest']], selected => {
      yamlPage.hidden = selected !== 'yaml';
      route.hidden = selected !== 'route';
      if (selected === 'yaml') updateYAML(panel.backdrop);
    });
    panel.open();
  }

  const latestYAML = new WeakMap();
  async function updateYAML(backdrop) {
    const requestId = (latestYAML.get(backdrop) || 0) + 1;
    latestYAML.set(backdrop, requestId);
    const page = backdrop.querySelector('.inspector-page');
    const code = page.querySelector('textarea');
    const actions = page.querySelector('.inspector-actions');
    actions.hidden = true;
    page.querySelector('.inspector-message')?.remove();
    const note = message(page, upT('shell.loading'));
    try {
      const data = isDirty() && !publication ? await request('preview') : await api('/api/raw-config');
      if (latestYAML.get(backdrop) !== requestId) return;
      code.value = data.config;
      actions.hidden = false;
      note.remove();
    } catch (error) {
      if (latestYAML.get(backdrop) !== requestId) return;
      code.value = '';
      actions.hidden = true;
      note.textContent = error.message;
      note.dataset.error = 'true';
    }
  }

  function subscription(username) {
    const panel = drawer('mobile-subscription-drawer', 'hub.preview');
    const settings = app.state?.state?.settings || {};
    const tokens = Object.entries(app.state?.state?.subscriptionTokens || {}).filter(([, token]) => validSubscriptionTokenClient(token));
    if (!tokens.length) {
      message(panel.body, upT('msg.noAvailableSubs'));
    } else {
      const label = document.createElement('label');
      const title = document.createElement('span');
      title.dataset.i18n = 'hub.subUsers';
      const select = document.createElement('select');
      for (const [name, token] of tokens.sort(([a], [b]) => a.localeCompare(b))) select.add(new Option(name, token));
      if (username && tokens.some(([name]) => name === username)) select.value = app.state.state.subscriptionTokens[username];
      label.append(title, select);
      const frame = document.createElement('iframe');
      frame.className = 'subscription-preview-frame';
      frame.title = upT('hub.preview');
      frame.referrerPolicy = 'no-referrer';
      frame.allow = 'clipboard-write';
      const link = document.createElement('a');
      link.className = 'outline-btn';
      link.target = '_blank';
      link.rel = 'noopener noreferrer';
      link.dataset.i18n = 'draft.openSubscription';
      select.onchange = () => { frame.src = link.href = subscriptionOrigin(settings) + subscriptionPublicPath(settings, select.value); };
      panel.body.append(label, frame, link);
      select.onchange();
    }
    panel.open();
  }

  function changed() {
    update();
    const yamlDrawer = $('#yaml-route-drawer');
    if (yamlDrawer && !yamlDrawer.querySelector('.inspector-page').hidden) updateYAML(yamlDrawer);
  }

  $('#draft-diff').onclick = diff;
  $('#draft-validate').onclick = validate;
  $('#draft-apply').onclick = apply;
  $('#draft-discard').onclick = async () => {
    if (!await upConfirm(upT(publication ? 'draft.confirmDismiss' : 'draft.confirmDiscard'), {danger:true})) return;
    if (!busy) clear();
  };
  document.addEventListener('up-state-rendered', update);
  window.addEventListener('up-langchange', update);
  window.UPInspectors = {subscription, yaml, begin, stage, stageFrom, inbounds, isDirty, canEdit, changed, apply, reset:clear, isApplying:() => busy, busy:() => busy || Boolean(publication)};
  update();
})();
