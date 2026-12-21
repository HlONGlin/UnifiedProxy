/* Node selection shares the current document and keeps the active feature. */
(() => {
  const root = document.documentElement;
  let nodeID = root.dataset.nodeId || '';
  if (!nodeID) return;
  const controlBase = panelBase().replace(/nodes\/[^/]+\/$/, '');
  const nav = document.querySelector('#nav');
  const body = document.querySelector('.canvas-body');
  const commitPill = document.querySelector('#commit-pill');
  let nodes = [];
  const cacheKey = 'up-fleet-nodes:' + controlBase;
  try {
    const cached = JSON.parse(sessionStorage.getItem(cacheKey) || 'null');
    if (Array.isArray(cached)) nodes = cached.filter(node => node && !node.revoked);
  } catch {}
  let currentTitle = '';
  let switching = false;
  app.workspaceBase = panelBase();
  app.workspaceController = new AbortController();

  async function navigate(event, url) {
    if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (window.UPPanel?.isDirty?.() && !await upConfirm(upT('shell.leaveDirty'), {danger:true})) return;
    location.href = url;
  }

  const context = document.createElement('section');
  context.className = 'server-workspace-context';
  const back = document.createElement('a');
  back.className = 'server-workspace-back';
  back.href = controlBase;
  back.onclick = event => navigate(event, controlBase);
  const identity = document.createElement('div');
  identity.className = 'server-workspace-identity';
  const name = document.createElement('strong');
  const address = document.createElement('code');
  const status = document.createElement('span');
  identity.append(name, address, status);
  context.append(back, identity);
  nav.before(context);

  const bar = document.createElement('div');
  bar.className = 'server-workspace-bar';
  const breadcrumb = document.createElement('nav');
  breadcrumb.className = 'server-workspace-breadcrumb';
  const fleetCrumb = document.createElement('a');
  fleetCrumb.href = controlBase;
  fleetCrumb.onclick = event => navigate(event, controlBase);
  const separatorOne = document.createElement('span');
  separatorOne.textContent = '/';
  const separatorTwo = separatorOne.cloneNode(true);
  const pageCrumb = document.createElement('span');
  const switcher = document.createElement('div');
  switcher.className = 'server-workspace-switcher';
  const switcherButton = document.createElement('button');
  switcherButton.type = 'button';
  switcherButton.className = 'server-workspace-switcher-button';
  switcherButton.setAttribute('aria-haspopup', 'dialog');
  switcherButton.setAttribute('aria-expanded', 'false');
  switcherButton.setAttribute('aria-controls', 'server-workspace-node-picker');
  const dot = document.createElement('i');
  dot.className = 'server-shortcut-dot';
  const switcherValue = document.createElement('strong');
  const chevron = document.createElement('span');
  chevron.textContent = '▾';
  switcherButton.append(dot, switcherValue, chevron);
  const menu = document.createElement('div');
  menu.id = 'server-workspace-node-picker';
  menu.className = 'server-workspace-switcher-menu';
  menu.hidden = true;
  menu.setAttribute('role', 'dialog');
  const searchWrap = document.createElement('label');
  searchWrap.className = 'server-workspace-node-search';
  const searchIcon = document.createElement('span');
  searchIcon.innerHTML = SF('search');
  const search = document.createElement('input');
  search.type = 'search';
  search.autocomplete = 'off';
  searchWrap.append(searchIcon, search);
  const nodeList = document.createElement('div');
  nodeList.className = 'server-workspace-node-list';
  const addNode = document.createElement('a');
  addNode.className = 'server-workspace-add-node';
  addNode.href = controlBase + '#fleet-enroll';
  addNode.onclick = event => navigate(event, addNode.href);
  menu.append(searchWrap, nodeList, addNode);
  switcher.append(switcherButton, menu);
  breadcrumb.append(fleetCrumb, separatorOne, switcher, separatorTwo, pageCrumb);
  bar.append(breadcrumb);
  document.querySelector('.canvas-header').prepend(bar);

  function closeSwitcher(focus = false) {
    menu.hidden = true;
    switcherButton.setAttribute('aria-expanded', 'false');
    if (focus) switcherButton.focus({preventScroll:true});
  }

  async function switchNode(id, fromHistory = false) {
    if (id === nodeID) { closeSwitcher(true); return; }
    if (switching) return;
    switching = true;
    const previousURL = app.workspaceBase + location.hash;
    const target = controlBase + 'nodes/' + encodeURIComponent(id) + '/';
    try {
      if (window.UPInspectors?.isApplying()) throw new Error(upT('draft.wait'));
      if (window.UPPanel?.isDirty?.() && !await upConfirm(upT('shell.leaveDirty'), {danger:true})) {
        if (fromHistory) history.replaceState(history.state, '', previousURL);
        return;
      }
      app.workspaceSwitching = true;
      body.inert = true;
      body.classList.add('is-switching');
      commitPill.inert = true;
      switcherButton.setAttribute('aria-busy', 'true');
      const response = await fetch(target + 'api/state', {headers:{Accept:'application/json'}});
      const payload = await response.json();
      if (!response.ok) throw new Error(payload.message || upT('msg.requestFailed'));
      app.workspaceController.abort();
      await app.refreshing;
      app.workspaceController = new AbortController();
      nodeID = id;
      root.dataset.nodeId = id;
      app.workspaceBase = target;
      const nextURL = target + location.hash;
      if (fromHistory) history.replaceState(history.state, '', nextURL);
      else history.pushState(history.state, '', nextURL);
      app.state = payload.data ?? payload;
      app.settingsDirty = false;
      app.renderedSettings = '';
      app.editing = null;
      app.draftInboundClients = [];
      app.expandedInbounds.clear();
      app.lastRefreshError = '';
      closeDrawer();
      document.querySelectorAll('.modal-backdrop.open').forEach(modal => closeModal(modal));
      document.querySelectorAll('dialog[open]').forEach(dialog => dialog.close());
      closeInboundPopover();
      window.upCloseSelects?.();
      document.dispatchEvent(new Event('up-node-changed'));
      window.UPInspectors?.reset();
      renderState();
      renderSettings();
      renderViewIdentity();
      if (app.currentView === 'logs') renderLogs();
      if (app.currentView === 'connections') renderConnections();
      if (app.currentView === 'subtemplates') window.UPSubTemplates?.load();
      document.dispatchEvent(new Event('up-state-rendered'));
      closeSwitcher(true);
    } catch (error) {
      if (fromHistory && nodeID !== id) history.replaceState(history.state, '', previousURL);
      toast(error.message, true);
    } finally {
      switching = false;
      app.workspaceSwitching = false;
      body.inert = false;
      body.classList.remove('is-switching');
      commitPill.inert = false;
      switcherButton.removeAttribute('aria-busy');
    }
  }

  function renderNodes() {
    const query = search.value.trim().toLocaleLowerCase();
    nodeList.replaceChildren();
    const matches = nodes.filter(node => [node.name, node.id, node.address].some(value => String(value || '').toLocaleLowerCase().includes(query)));
    for (const node of matches) {
      const option = document.createElement('button');
      option.type = 'button';
      option.className = 'server-workspace-node-option';
      option.dataset.nodeId = node.id;
      option.dataset.active = String(node.id === nodeID);
      if (node.id === nodeID) option.setAttribute('aria-current', 'true');
      const statusDot = document.createElement('i');
      statusDot.className = 'server-shortcut-dot';
      statusDot.dataset.state = node.online ? 'online' : 'offline';
      const optionName = document.createElement('strong');
      optionName.textContent = node.name || node.id;
      const detail = document.createElement('small');
      detail.textContent = node.online && node.latencyMs > 0 ? node.latencyMs + ' ms' : node.address || '—';
      option.title = [node.name || node.id, node.address, upT(node.online ? 'hub.online' : 'hub.offline'), detail.textContent].filter(Boolean).join(' · ');
      option.append(statusDot, optionName, detail);
      option.onclick = () => switchNode(node.id);
      nodeList.append(option);
    }
    if (!matches.length) {
      const empty = document.createElement('p');
      empty.className = 'server-workspace-node-empty';
      empty.textContent = upT('hub.noMatches');
      nodeList.append(empty);
    }
  }

  function render() {
    const data = app.state;
    const node = nodes.find(item => item.id === nodeID);
    const nodeName = data?.nodeName || node?.name || nodeID;
    const nodeAddress = data?.nodeAddress || node?.address || '';
    const online = data?.online ?? node?.online;
    back.textContent = '← ' + upT('nav.backFleet');
    breadcrumb.setAttribute('aria-label', upT('shell.workspaceLocation'));
    fleetCrumb.textContent = upT('nav.fleetShort');
    name.textContent = nodeName;
    address.textContent = nodeAddress;
    status.textContent = [upT(online ? 'hub.online' : 'hub.offline'), online && node?.latencyMs > 0 ? node.latencyMs + ' ms' : ''].filter(Boolean).join(' · ');
    identity.title = [nodeName, nodeAddress, status.textContent].filter(Boolean).join(' · ');
    identity.dataset.online = dot.dataset.state = online ? 'online' : 'offline';
    switcherValue.textContent = [nodeName, nodeAddress].filter(Boolean).join(' · ');
    switcherButton.setAttribute('aria-label', upT('shell.switchNode') + ' · ' + nodeName);
    pageCrumb.textContent = currentTitle || upT('nav.nodeOverview');
    addNode.textContent = '+ ' + upT('hub.addNode');
    search.placeholder = upT('shell.searchNodes');
    search.setAttribute('aria-label', search.placeholder);
    menu.setAttribute('aria-label', upT('nav.servers'));
  }

  async function loadNodes() {
    try {
      let response = await fetch(controlBase + 'api/fleet/nodes', {headers:{Accept:'application/json'}});
      if (response.status === 405 || response.status === 404) {
        response = await fetch(controlBase + 'api/fleet', {headers:{Accept:'application/json'}});
      }
      if (!response.ok) return;
      const payload = await response.json();
      nodes = ((payload.data ?? payload).nodes || []).filter(node => !node.revoked);
      try { sessionStorage.setItem(cacheKey, JSON.stringify(nodes)); } catch {}
      render();
      renderNodes();
    } catch {}
  }

  switcherButton.onclick = () => {
    if (!menu.hidden) { closeSwitcher(); return; }
    search.value = '';
    renderNodes();
    menu.hidden = false;
    switcherButton.setAttribute('aria-expanded', 'true');
    search.focus();
    loadNodes();
  };
  search.oninput = renderNodes;
  switcher.addEventListener('keydown', event => {
    if (event.key === 'Escape') { event.preventDefault(); closeSwitcher(true); }
    if (!['ArrowDown', 'ArrowUp'].includes(event.key)) return;
    event.preventDefault();
    const options = Array.from(nodeList.querySelectorAll('button'));
    if (!options.length) return;
    const index = options.indexOf(document.activeElement);
    options[(index + (event.key === 'ArrowDown' ? 1 : options.length - 1)) % options.length].focus();
  });
  document.addEventListener('pointerdown', event => { if (!switcher.contains(event.target)) closeSwitcher(); });
  document.addEventListener('up-state-rendered', render);
  window.addEventListener('up-langchange', () => { render(); renderNodes(); });
  window.addEventListener('popstate', () => {
    const match = location.pathname.slice(controlBase.length).match(/^nodes\/([^/]+)\/$/);
    if (match) switchNode(decodeURIComponent(match[1]), true);
  });
  window.UPServerWorkspace = {setViewTitle(title) { currentTitle = title; render(); }};
  currentTitle = window.UPShell?.title(app.currentView) || '';
  render();
  loadNodes();
})();
