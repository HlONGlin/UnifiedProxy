(() => {
  const root = document.documentElement;
  const portal = root.dataset.workspace === 'portal';
  const remoteNode = Boolean(root.dataset.nodeId);
  const control = root.dataset.fleetRole === 'control';
  const q = selector => document.querySelector(selector);
  const qa = selector => Array.from(document.querySelectorAll(selector));
  const rail = q('#sidebar');
  if (!rail) return;

  const tabsHost = q('#canvas-tabs');
  const actionsHost = q('#canvas-actions');
  const canvasStatus = q('#canvas-status');
  const shortcutSection = q('#server-shortcuts');
  const shortcutCount = q('#server-shortcuts-count');
  const shortcutList = q('#server-shortcuts-list');
  const shortcutAdd = q('#server-shortcuts-add');
  const hubKeys = {
    dashboard: 'hub.overview', inbounds: 'hub.inbounds', mihomo: 'hub.core',
    subtemplates: 'hub.delivery', fleet: 'hub.fleet', settings: 'hub.system',
  };
  const owners = {
    connections: 'dashboard', logs: 'dashboard', subusers: 'subtemplates',
    crosssubs: 'subtemplates', peers: 'fleet', migration: 'settings',
    backups: 'settings', 'system-core': 'settings',
  };
  const controlBase = portal ? panelBase() : panelBase().replace(/(?:host|nodes\/[^/]+)\/$/, '');
  const state = () => typeof app === 'object' ? app.state : null;
  const nodeTitles = {
    dashboard: 'nav.nodeOverview',
    inbounds: 'nav.nodeInbounds',
    mihomo: 'nav.nodeRouting',
    logs: 'nav.nodeConnections',
    subtemplates: 'nav.nodeSubscriptions',
  };
  const controlTitles = {
    fleet: 'nav.fleetNodes',
    tasks: 'nav.fleetTasks',
    certificates: 'nav.fleetCerts',
    subscriptions: 'nav.aggregatedSubscriptions',
    host: 'shell.host',
    settings: 'shell.host',
  };
  const portalHashes = {fleet: '', tasks: 'tasks', certificates: 'certs', subscriptions: 'subs'};
  const portalTabs = {fleet: 'nodes', tasks: 'tasks', certificates: 'certificates', subscriptions: 'templates'};
  const portalViewFromHash = () => ({'': 'fleet', tasks: 'tasks', certs: 'certificates', subs: 'subscriptions'})[location.hash.slice(1)] || 'fleet';
  const host = control && !portal && !remoteNode;
  const hub = view => remoteNode && ['logs','connections'].includes(view) ? 'logs' : owners[view] || view;
  const title = view => upT(host ? 'shell.host' : remoteNode ? (nodeTitles[view] || nodeTitles[hub(view)] || hubKeys.dashboard) : controlTitles[view] || hubKeys[owners[view] || view] || hubKeys.dashboard);
  let view = portal ? 'fleet' : (remoteNode ? 'dashboard' : control ? 'mihomo' : 'dashboard');
  let fleetUI;
  let fleetNodes = [];
  let loadedNodes = 0;
  let nodesRequest;
  let mobileOpen = false;
  let systemSection = '';
  let panelTab = 'general';

  function setMobile(open) {
    mobileOpen = open;
    rail.classList.toggle('open', open);
    q('#drawer-mask').hidden = !open;
    q('#drawer-handle').setAttribute('aria-expanded', String(open));
  }
  function replaceScopedNavigation() {
    const nav = q('#nav');
    if (!nav || portal) return;
    if (remoteNode) {
      nav.innerHTML = `
        <button type="button" data-view="dashboard" data-i18n-title="nav.nodeOverview" title="总览"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-dashboard"></use></svg><span data-i18n="nav.nodeOverview">总览</span></button>
        <button type="button" data-view="inbounds" data-i18n-title="nav.nodeInbounds" title="入站与用户"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-user"></use></svg><span data-i18n="nav.nodeInbounds">入站与用户</span></button>
        <button type="button" data-view="mihomo" data-i18n-title="nav.nodeRouting" title="出站与路由"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-branches"></use></svg><span data-i18n="nav.nodeRouting">出站与路由</span></button>
        <button type="button" data-view="logs" data-i18n-title="nav.nodeConnections" title="连接与日志"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-file-text"></use></svg><span data-i18n="nav.nodeConnections">连接与日志</span></button>
        <button type="button" data-view="subtemplates" data-i18n-title="nav.nodeSubscriptions" title="节点订阅"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-cloud"></use></svg><span data-i18n="nav.nodeSubscriptions">节点订阅</span></button>`;
      return;
    }
    if (control) {
      nav.innerHTML = `
        <button type="button" data-view="fleet" data-i18n-title="nav.fleetNodes" title="舰队节点"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-multi-control"></use></svg><span data-i18n="nav.fleetNodes">舰队节点</span></button>
        <button type="button" data-view="tasks" data-i18n-title="nav.fleetTasks" title="批量任务"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-bars"></use></svg><span data-i18n="nav.fleetTasks">批量任务</span></button>
        <button type="button" data-view="certificates" data-i18n-title="nav.fleetCerts" title="中央证书"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-safety"></use></svg><span data-i18n="nav.fleetCerts">中央证书</span></button>
        <button type="button" data-view="subscriptions" data-i18n-title="nav.aggregatedSubscriptions" title="聚合订阅"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-file-text"></use></svg><span data-i18n="nav.aggregatedSubscriptions">聚合订阅</span></button>
        <button type="button" data-view="host" data-i18n-title="shell.host" title="主机与全局默认"><svg class="sf-symbol" aria-hidden="true"><use href="#sf-setting"></use></svg><span data-i18n="shell.host">主机与全局默认</span></button>`;
    }
  }
  const placements = new Map();
  function place(target, element) {
    if (!element) return;
    if (!placements.has(element)) {
      const marker = document.createComment('');
      element.before(marker);
      placements.set(element, marker);
    }
    target.append(element);
  }
  function restorePlacement(container) {
    for (const [element, marker] of placements) {
      if (element.parentNode === container) marker.after(element);
    }
    container.replaceChildren();
  }
  function controlButton(key, callback, className = 'outline-btn', icon) {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = className;
    if (icon) button.insertAdjacentHTML('afterbegin', SF(icon));
    const label = document.createElement('span');
    label.dataset.i18n = key;
    label.textContent = upT(key);
    button.append(label);
    button.onclick = callback;
    return button;
  }
  function staticTabs(items, selected, go, fleetTabs = false) {
    const nav = document.createElement('nav');
    nav.setAttribute('aria-label', title(view));
    for (const [name, key] of items) {
      const button = controlButton(key, () => go(name));
      if (fleetTabs) button.dataset.fleetTab=name;
      if (name === selected) button.setAttribute('aria-current', 'page');
      nav.append(button);
    }
    tabsHost.append(nav);
  }
  function render(next = view) {
    view = next;
    const currentHub = hub(view);
    showSystemSection(view);
    q('#crumb').textContent = title(view);
    document.title = [title(view), state()?.nodeName, 'UnifiedProxy'].filter(Boolean).join(' | ');
    const activeNav = host ? 'host' : currentHub;
    for (const button of qa('#nav [data-view]')) {
      const active = button.dataset.view === activeNav;
      button.classList.toggle('active', active);
      if (active) button.setAttribute('aria-current', 'page');
      else button.removeAttribute('aria-current');
    }

    restorePlacement(tabsHost);
    restorePlacement(actionsHost);
    const groups = {
      dashboard: [['dashboard','hub.runtime'], ['connections','crumb.connections'], ['logs','crumb.logs']],
      subtemplates: [['subtemplates','crumb.subTemplates'], ['subusers','hub.subUsers'], ['crosssubs','hub.cross']],
      settings: [['settings','hub.panelAuth'], ['system-core','hub.coreNotice'], ['migration','hub.migration'], ['backups','hub.backups']],
      fleet: [['fleet','hub.fleetNodes'], ['peers','hub.peers']],
    };
    if (portal && fleetUI) {
      const items = fleetUI.tabs(view);
      if (items.length) staticTabs(items, fleetUI.current(), name => fleetUI.open(name), true);
      if (fleetUI.current() === 'advanced') actionsHost.append(controlButton('nav.backFleet', () => fleetUI.open('nodes')));
      if (view === 'certificates' && fleetNodes.length) {
        actionsHost.append(controlButton('hub.issueCertificate', () => q('#fleet-issue-name')?.focus(), 'outline-btn', 'plus'));
      }
    } else if (host) {
      staticTabs([['mihomo','hub.globalDefaults'], ['backups','hub.backups'], ['migration','hub.migration'], ['settings','hub.accountPanel']], view, go);
      const tools = window.UPHostFleet;
      if (tools && ['backups','migration'].includes(view)) {
        q(view === 'backups' ? '#backup-tools' : '#migration-tools').append(tools.element);
        const tab = view === 'backups' ? 'backup' : 'migration';
        if (tools.workspace.current() !== tab) tools.workspace.open(tab);
      }
    } else if (remoteNode) {
      if (currentHub === 'inbounds') place(tabsHost, q('#inbound-status-tabs'));
      else if (currentHub === 'mihomo') place(tabsHost, q('.mihomo-tabs'));
      else if (currentHub === 'logs') staticTabs([['connections','crumb.connections'], ['logs','crumb.logs']], view, go);
      else if (currentHub === 'subtemplates') staticTabs([['subtemplates','crumb.subTemplates'], ['subusers','hub.subUsers']], view, go);
    } else if (currentHub === 'inbounds') {
      place(tabsHost, q('#inbound-status-tabs'));
      if (q('#general-actions')) {
        // Keep the trigger and dropdown in the same positioning context.
        const menu = q('#general-menu');
        const wrapper = menu.parentElement;
        place(actionsHost, wrapper.id === 'general-wrapper' ? wrapper : wrapInboundMenu());
        place(actionsHost, q('#add-inbound'));
      }
    } else if (currentHub === 'mihomo') {
      place(tabsHost, q('.mihomo-tabs'));
      actionsHost.append(controlButton('hub.yamlRoute', () => q('#overview-config').click(), 'outline-btn', 'code'));
    } else if (groups[currentHub]) {
      const items = groups[currentHub].filter(([name]) => name !== 'peers' || !control)
        .filter(([name]) => name !== 'crosssubs' || !remoteNode);
      staticTabs(items, view, go);
      if (currentHub === 'subtemplates') actionsHost.append(controlButton('hub.preview', () => window.UPInspectors?.subscription(), 'outline-btn', 'qrcode'));
      if (currentHub === 'fleet' && !control) actionsHost.append(controlButton('hub.addNode', () => document.querySelector('#fleet-connect')?.click(), 'primary-btn', 'plus'));
    }
    tabsHost.hidden = !tabsHost.childElementCount;
    const data = state();
    canvasStatus.hidden = !data && !portal;
    const online = portal ? fleetNodes.some(node => node.online) : remoteNode ? data?.online : data?.running;
    canvasStatus.dataset.online = String(Boolean(online));
    canvasStatus.textContent = portal && !fleetNodes.length ? upT('shell.control') : upT(online ? 'hub.online' : 'hub.offline');
    updateWorkspace();
    window.UPServerWorkspace?.setViewTitle?.(title(view));
  }
  function wrapInboundMenu() {
    const button = q('#general-actions');
    const menu = q('#general-menu');
    const wrapper = document.createElement('div');
    wrapper.id = 'general-wrapper';
    button.before(wrapper);
    wrapper.append(button, menu);
    return wrapper;
  }
  function showSystemSection(name) {
    if (portal) return;
    if (host) {
      q('#settings-tabbar').hidden = false;
      qa('#settings-form > details').forEach(section => { section.hidden = false; });
      return;
    }
    const form = q('#settings-form');
    if (!form) return;
    const core = name === 'system-core';
    if (name === 'settings' || core) {
      const bar = q('#settings-tabbar');
      if (name !== systemSection) {
        if (core) panelTab = bar.querySelector('.active')?.dataset.settingsTab || 'general';
        bar.querySelector(`[data-settings-tab="${core ? 'general' : panelTab}"]`)?.click();
        systemSection = name;
      }
      bar.hidden = core;
      for (const [index,section] of Array.from(form.querySelectorAll(':scope > details')).entries()) {
        section.hidden = core !== [1,3,5].includes(index);
        if (core && !section.hidden) section.open = true;
      }
    }
  }
  function updateWorkspace() {
    if (!shortcutSection) return;
    shortcutSection.hidden = !control || remoteNode;
  }
  async function leave(url) {
    if (window.UPPanel?.isDirty() && !await upConfirm(upT('shell.leaveDirty'), {danger:true})) return;
    location.href = url;
  }
  function go(name) {
    setMobile(false);
    if (portal) {
      if (name === 'host') {
        leave(controlBase + 'host/');
      } else if (Object.prototype.hasOwnProperty.call(portalTabs, name)) {
        view = name;
        const hash = portalHashes[name];
        history.replaceState(history.state, '', location.pathname + (hash ? '#' + hash : ''));
        if (fleetUI) fleetUI.open(portalTabs[name]);
        render();
      } else {
        const node = fleetNodes.find(item => item.online) || fleetNodes.find(item => !item.revoked);
        if (node) leave(controlBase + 'nodes/' + encodeURIComponent(node.id) + '/#' + name);
        else addWorkspaceNode();
      }
    } else if (remoteNode && name === 'fleet') {
      leave(controlBase);
    } else if (control && !portal) {
      if (name === 'host' || name === 'mihomo') {
        setView('mihomo');
        history.replaceState(history.state, '', location.pathname);
      } else if (name === 'fleet') {
        leave(controlBase);
      } else if (name === 'tasks' || name === 'certificates' || name === 'subscriptions') {
        leave(controlBase + '#' + ({tasks:'tasks', certificates:'certs', subscriptions:'subs'})[name]);
      } else {
        setView(name);
      }
    } else {
      if (name === 'system-core') {
        setView('settings');
        history.replaceState(history.state,'','#system-core');
        render(name);
      } else setView(name);
      q('.canvas-body').scrollTop = 0;
    }
  }

  function nodeStatus(node) {
    const status = upT(node.online ? 'hub.online' : 'hub.offline');
    const latency = node.online && node.latencyMs > 0 ? node.latencyMs + ' ms' : '';
    const pending = Number(node.desiredRevision || 0) > Number(node.status?.revision || 0) ||
      (node.id === root.dataset.nodeId && window.UPInspectors?.isDirty());
    return [node.address, status, latency, pending ? upT('shell.pending') : ''].filter(Boolean).join(' · ');
  }
  async function loadNodes() {
    if (!control || Date.now() - loadedNodes < 15000) return;
    nodesRequest ||= fetch(controlBase + 'api/fleet', {headers: {Accept:'application/json'}})
      .then(async response => {
        if (!response.ok) throw new Error(upT('msg.requestFailed'));
        setNodes((await response.json()).data?.nodes);
      })
      .finally(() => { nodesRequest = null; });
    return nodesRequest;
  }
  function setNodes(nodes) {
    fleetNodes = (nodes || []).filter(node => !node.revoked);
    loadedNodes = Date.now();
    renderServerShortcuts();
  }

  function addWorkspaceNode() {
    if (portal) {
      go('fleet');
      fleetUI?.add();
    } else if (control) {
      leave(controlBase + '#fleet-enroll');
    } else {
      go('fleet');
      q('#fleet-connect')?.click();
    }
  }
  function renderServerShortcuts() {
    if (!shortcutList || !shortcutSection) return;
    shortcutSection.hidden = !control || remoteNode;
    shortcutCount.textContent = '(' + fleetNodes.length + ')';
    shortcutList.replaceChildren();
    for (const node of fleetNodes) {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'server-shortcut';
      button.title = nodeStatus(node);
      const dot = document.createElement('i');
      dot.className = 'server-shortcut-dot';
      dot.dataset.state = node.online ? 'online' : 'offline';
      const name = document.createElement('strong');
      name.textContent = node.name || node.id;
      const detail = document.createElement('small');
      detail.textContent = node.online && node.latencyMs > 0 ? `${node.latencyMs} ms` : (node.address || '—');
      button.append(dot, name, detail);
      button.onclick = () => leave(controlBase + 'nodes/' + encodeURIComponent(node.id) + '/');
      shortcutList.append(button);
    }
    if (shortcutAdd) shortcutAdd.innerHTML = SF('plus');
  }

  const commands = document.createElement('dialog');
  commands.className = 'cmd-modal';
  commands.id = 'cmd-modal';
  commands.innerHTML = '<div class="cmd-search">' + SF('search') + '<input type="search" id="cmd-search" autocomplete="off" role="combobox" aria-autocomplete="list" aria-controls="cmd-results" aria-expanded="true"><kbd class="command-key">Esc</kbd></div><div class="cmd-results" id="cmd-results" role="listbox"></div>';
  document.body.append(commands);
  const search = q('#cmd-search');
  const results = q('#cmd-results');
  let matches = [];
  let selected = 0;
  const item = (key, action, detail = '') => ({label: upT(key), action, detail});
  function score(text, query) {
    const value = text.toLocaleLowerCase();
    if (!query) return 0;
    const exact = value.indexOf(query);
    if (exact >= 0) return exact;
    let index = 0;
    for (const char of value) if (char === query[index]) index++;
    return index === query.length ? 100 + value.length : Infinity;
  }
  function commandList() {
    const entries = remoteNode ? nodeTitles : control ? {fleet:controlTitles.fleet,tasks:controlTitles.tasks,certificates:controlTitles.certificates,subscriptions:controlTitles.subscriptions,host:'shell.host'} : hubKeys;
    const base = Object.entries(entries).map(([name,key]) => item(key, () => go(name)));
    const utilities = [
      item('nav.theme', () => q('#theme-toggle').click()),
      item('hub.addNode', addWorkspaceNode),
    ];
    if (portal) {
      utilities.push(item('hub.preview', () => fleetUI?.preview()));
    } else {
      utilities.push(
        item('hub.yamlRoute', () => q('#overview-config').click()),
        item('inbounds.add', () => {go('inbounds'); q('#add-inbound').click();}),
        item('dash.restart', () => q('#overview-core-restart').click(), 'Mihomo'),
        item('dash.cpuHistory', () => q('#cpu-history-open').click()),
        item('modal.versionTitle', () => q('#overview-version').click()),
        item('common.refreshTitle', () => refresh()),
      );
    }
    return [...base, ...utilities];
  }
  function setSelected(index, scroll = true) {
    if (!matches.length) return;
    selected = (index + matches.length) % matches.length;
    const buttons = Array.from(results.querySelectorAll('button'));
    buttons.forEach((button, i) => button.setAttribute('aria-selected', String(i === selected)));
    search.setAttribute('aria-activedescendant', buttons[selected].id);
    if (scroll) buttons[selected].scrollIntoView({block:'nearest'});
  }
  function runCommand(index) {
    const match = matches[index];
    if (!match) return;
    commands.close();
    match.action();
  }
  function renderCommands() {
    const query = search.value.trim().toLocaleLowerCase();
    matches = commandList().map(command => ({...command, score: score([command.label,command.detail,command.search].join(' '), query)}))
      .filter(command => Number.isFinite(command.score)).sort((a,b) => a.score-b.score).slice(0, 40);
    results.replaceChildren();
    for (const [index, command] of matches.entries()) {
      const button = document.createElement('button');
      button.type = 'button';
      button.tabIndex = -1;
      button.id = 'cmd-result-' + index;
      button.setAttribute('role', 'option');
      const label = document.createElement('span');
      label.textContent = command.label;
      const detail = document.createElement('small');
      detail.textContent = command.detail;
      button.append(label, detail);
      button.onclick = () => runCommand(index);
      results.append(button);
    }
    if (!matches.length) {
      const empty = document.createElement('p');
      empty.className = 'ws-empty';
      empty.textContent = upT('hub.noMatches');
      results.append(empty);
      search.removeAttribute('aria-activedescendant');
    }
    setSelected(0, false);
  }
  function openCommands() {
    if (commands.open) { commands.close(); return; }
    search.value = '';
    search.placeholder = upT('shell.searchCommands');
    search.setAttribute('aria-label', search.placeholder);
    commands.setAttribute('aria-label', upT('shell.command'));
    renderCommands();
    commands.showModal();
    search.focus();
    loadNodes().then(() => { if (commands.open && search.value) renderCommands(); }).catch(() => {});
  }
  q('#command-open').onclick = openCommands;
  if (/Mac/.test(navigator.platform)) q('#command-open kbd').textContent = '⌘ K';
  search.oninput = renderCommands;
  search.onkeydown = event => {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      setSelected(selected + (event.key === 'ArrowDown' ? 1 : -1));
    } else if (event.key === 'Enter') {
      event.preventDefault();
      runCommand(selected);
    }
  };
  commands.onclick = event => { if (event.target === commands) commands.close(); };
  document.addEventListener('keydown', event => {
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
      event.preventDefault();
      openCommands();
    }
    if (event.key === 'Escape' && mobileOpen && !commands.open) setMobile(false);
  });

  q('#drawer-handle').onclick = () => setMobile(!rail.classList.contains('open'));
  q('#drawer-mask').onclick = () => setMobile(false);
  if (shortcutAdd) shortcutAdd.onclick = addWorkspaceNode;
  if (portal) {
    q('#sider-trigger').onclick = () => {
      const collapsed = document.body.classList.toggle('sider-collapsed');
      localStorage.setItem('up-sider-collapsed', String(collapsed));
      q('#sider-trigger').setAttribute('aria-expanded', String(!collapsed));
      q('#sider-trigger-use').setAttribute('href', collapsed ? '#sf-right' : '#sf-left');
    };
    const collapsed = localStorage.getItem('up-sider-collapsed') === 'true';
    document.body.classList.toggle('sider-collapsed', collapsed);
    q('#sider-trigger').setAttribute('aria-expanded', String(!collapsed));
    q('#sider-trigger-use').setAttribute('href', collapsed ? '#sf-right' : '#sf-left');
    q('#sidebar-logout').onclick = async () => {
      await fetch(panelURL('api/auth/logout'), {method:'POST'});
      location.href = panelURL('login');
    };
  }
  replaceScopedNavigation();
  for (const button of qa('#nav [data-view]')) button.onclick = () => go(button.dataset.view);
  const language = q('#rail-language');
  language.onchange = async () => {
    const value = language.value;
    await upSetLang(value);
    if (control) {
      try {
        const response = await fetch(controlBase + 'api/language', {
          method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({language:value}),
        });
        if (!response.ok) throw new Error(upT('msg.requestFailed'));
      } catch (error) { if (typeof toast === 'function') toast(error.message, true); }
    } else {
      const setting = q('#settings-form [name=language]');
      if (setting) { setting.value = value; setting.dispatchEvent(new Event('change', {bubbles:true})); }
    }
  };
  function localize() {
    language.value = upGetLang();
    language.setAttribute('aria-label', upT('settings.language'));
    render();
  }

  window.UPShell = {
    title, render, setNodes, go,
    registerFleet(handlers) {
      fleetUI = handlers;
      const initialView = portalViewFromHash();
      view = initialView;
      fleetUI.open(portalTabs[initialView]);
      render();
      if (location.hash === '#fleet-enroll') {
        history.replaceState(history.state, '', location.pathname);
        fleetUI.add();
      }
    },
    registerHost(handlers, element) { window.UPHostFleet = {workspace:handlers,element}; render(); },
    fleetView(name) {
      if (!portal || !fleetUI || !name) return;
      view = name;
      const hash = portalHashes[name];
      if (location.hash !== '#fleet-enroll') history.replaceState(history.state, '', location.pathname + (hash ? '#' + hash : ''));
      render();
    },
  };
  if (host && (!location.hash || location.hash === '#defaults') && typeof setView === 'function') go('mihomo');
  if (host) loadNodes().catch(() => {});
  window.addEventListener('up-langchange', localize);
  window.addEventListener('hashchange', () => {
    if (!portal || !fleetUI) return;
    const next = portalViewFromHash();
    if (next === view) return;
    view = next;
    fleetUI.open(portalTabs[next]);
    render();
  });
  document.addEventListener('up-state-rendered', () => {
    if (state()) {
      canvasStatus.hidden = false;
      const online = remoteNode ? state().online : state().running;
      canvasStatus.dataset.online = String(Boolean(online));
      canvasStatus.textContent = upT(online ? 'hub.online' : 'hub.offline');
    }
    updateWorkspace();
  });
  if (!portal) {
    const subscription = q('#settings-pane-subscription');
    if (subscription && q('#subscription-user-pane')) {
      subscription.classList.add('active');
      q('#subscription-user-pane').append(subscription);
      q('[data-settings-tab=subscription]')?.remove();
    }
    if (remoteNode) {
      q('#nav [data-view=settings]')?.setAttribute('hidden', '');
    }
    q('#cross-open').onclick = () => q('[data-general=cross-subscriptions]')?.click();
    for (const [container,tools] of [
      ['#migration-tools',[['ximport.button','#overview-import'],['modal.restore','#overview-backup']]],
      ['#backup-tools',[['modal.backupTitle','#overview-backup']]],
    ]) {
      for (const [key,selector] of tools) q(container).append(controlButton(key,()=>q(selector)?.click()));
    }
  }
  localize();
})();
