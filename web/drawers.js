(() => {
  const stack = [];
  const focusable = 'button:not([disabled]), a[href], input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled]), summary, iframe, [tabindex="0"]';
  const visible = element => element?.isConnected && element.getClientRects().length > 0;
  const stops = panel => Array.from(panel.querySelectorAll(focusable)).filter(element => visible(element) && element.tabIndex >= 0);

  function open(backdrop) {
    if (!backdrop || stack.some(item => item.backdrop === backdrop)) return;
    const panel = backdrop.firstElementChild;
    if (!panel) return;
    const title = panel.querySelector('.modal-titlebar > :first-child, #drawer-title');
    if (title && !panel.hasAttribute('aria-labelledby')) {
      title.id ||= backdrop.id + '-heading';
      panel.setAttribute('aria-labelledby', title.id);
    }
    panel.setAttribute('role', 'dialog');
    panel.setAttribute('aria-modal', 'true');
    panel.tabIndex = -1;
    stack.push({backdrop, panel, previous: document.activeElement});
    backdrop.style.zIndex = String(1100 + stack.length * 2);
    backdrop.classList.add('open');
    (panel.querySelector('.modal-close, #close-drawer') || stops(panel)[0] || panel).focus({preventScroll:true});
  }

  function close(backdrop) {
    if (!backdrop) return;
    const index = stack.findIndex(item => item.backdrop === backdrop);
    backdrop.classList.remove('open');
    if (index < 0) return;
    const [{previous}] = stack.splice(index, 1);
    if (index !== stack.length) return;
    const beneath = stack.at(-1)?.panel;
    if (visible(previous) && (!beneath || beneath.contains(previous))) previous.focus({preventScroll:true});
    else if (beneath) (stops(beneath)[0] || beneath).focus({preventScroll:true});
    else document.querySelector('#nav [aria-current]')?.focus({preventScroll:true});
  }

  document.addEventListener('keydown', event => {
    if (event.defaultPrevented || document.querySelector('dialog[open], .up-dialog.open')) return;
    const item = stack.at(-1);
    if (!item) return;
    if (event.key === 'Escape') {
      if (document.querySelector('.swift-picker.open, .username-suggestion-menu.open') || event.target.getAttribute?.('aria-expanded') === 'true') return;
      event.preventDefault();
      event.stopImmediatePropagation();
      const dismiss = item.panel.querySelector('.modal-close, #close-drawer');
      if (dismiss) dismiss.click();
      else close(item.backdrop);
    } else if (event.key === 'Tab') {
      const list = stops(item.panel);
      const index = list.indexOf(document.activeElement);
      if (!list.length || index < 0 || (event.shiftKey ? index === 0 : index === list.length - 1)) {
        event.preventDefault();
        (list[event.shiftKey ? list.length - 1 : 0] || item.panel).focus();
      }
    }
  }, true);

  function tabs(container, choices, select) {
    container.className = 'drawer-tabs';
    container.setAttribute('role', 'tablist');
    const controls = [];
    function activate(name, focus = false) {
      for (const button of controls) {
        const selected = name === button.dataset.tab;
        button.setAttribute('aria-selected', String(selected));
        button.tabIndex = selected ? 0 : -1;
        if (selected && focus) button.focus();
      }
      select(name);
    }
    for (const [name, key] of choices) {
      const button = document.createElement('button');
      button.type = 'button';
      button.setAttribute('role', 'tab');
      button.dataset.tab = name;
      button.dataset.i18n = key;
      button.textContent = upT(key);
      button.onclick = () => activate(name);
      controls.push(button);
      container.append(button);
    }
    container.onkeydown = event => {
      const visible=controls.filter(button=>!button.hidden);
      const index = visible.indexOf(event.target);
      if (index < 0) return;
      const shift = event.key === 'ArrowLeft' ? -1 : event.key === 'ArrowRight' ? 1 : 0;
      if (!shift && event.key !== 'Home' && event.key !== 'End') return;
      event.preventDefault();
      const next = shift ? (index + shift + visible.length) % visible.length : event.key === 'Home' ? 0 : visible.length - 1;
      activate(visible[next].dataset.tab, true);
    };
    activate(choices[0][0]);
    return activate;
  }

  const form = document.querySelector('#inbound-form');
  const groups = [
    ['listener', 'drawer.listenTab', '.inbound-basic,.inbound-protocol'],
    ['transport', 'drawer.transportTab', '.inbound-transport,.inbound-security,.inbound-advanced'],
    ['clients', 'drawer.clientsTab', '.inbound-clients'],
  ];
  let showInboundTab;
  if (form) {
    const container = document.createElement('div');
    form.prepend(container);
    const quota = document.createElement('div');
    quota.className = 'form-grid inbound-quota';
    for (const name of ['totalGB', 'expiryTime', 'trafficReset', 'trafficResetDay']) {
      const field = form.elements.namedItem(name)?.closest('.field');
      if (field) quota.append(field);
    }
    form.querySelector('.inbound-clients .inbound-form-content').prepend(quota);
    const sections = groups.map(([name, , selector]) => [name, Array.from(form.querySelectorAll(selector))]);
    showInboundTab = tabs(container, groups, active => {
      for (const [name, elements] of sections) {
        for (const section of elements) section.hidden = name !== active;
      }
      if (active === 'clients') form.querySelector('.inbound-clients').open = true;
      form.querySelector('.drawer-body').scrollTop = 0;
    });
    let revealing = false;
    form.addEventListener('invalid', event => {
      if (revealing) return;
      const section = event.target.closest('.inbound-form-section');
      const group = sections.find(([, elements]) => elements.includes(section));
      if (!group) return;
      revealing = true;
      showInboundTab(group[0]);
      section.open = true;
      queueMicrotask(() => { revealing = false; });
    }, true);
  }

  window.UPDrawers = {open, close, tabs, inbound: name => showInboundTab?.(name || 'listener')};
})();
