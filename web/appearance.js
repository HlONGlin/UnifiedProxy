(() => {
  const root = document.documentElement;
  const preferenceKey = 'up-theme';
  const isMode = value => value === 'light' || value === 'dark';
  function stored(key) {
    try { return localStorage.getItem(key); } catch { return null; }
  }

  const defaultMode = root.dataset.theme === 'dark' ? 'dark' : 'light';
  function preferredMode() {
    const mode = stored(preferenceKey);
    if (isMode(mode)) return mode;
    const palette = stored('up-color-theme');
    try {
      const oldMode = JSON.parse(stored('up-appearance-modes') || '{}')?.[palette];
      if (isMode(oldMode)) return oldMode;
    } catch {}
    return stored('up-is-ultra-dark') === 'true' || palette === 't2' ? 'dark' : defaultMode;
  }

  let mode = preferredMode();
  function sync() {
    root.dataset.theme = mode;
    document.querySelectorAll('#sidebar-dark-toggle, #dark-mode, #theme-dark').forEach(input => {
      input.checked = mode === 'dark';
    });
    document.querySelectorAll('[data-theme-toggle]').forEach(button => {
      button.setAttribute('aria-pressed', String(mode === 'dark'));
    });
  }

  function setMode(value) {
    mode = value === 'dark' || value === true ? 'dark' : 'light';
    try { localStorage.setItem(preferenceKey, mode); } catch {}
    sync();
    root.dispatchEvent(new CustomEvent('up-appearance-change', {detail: {mode}}));
  }

  window.UPTheme = {setMode, sync, get mode() { return mode; }};
  sync();
  document.addEventListener('DOMContentLoaded', () => {
    document.querySelectorAll('[data-theme-toggle]').forEach(button => {
      button.addEventListener('click', () => setMode(mode === 'dark' ? 'light' : 'dark'));
    });
    sync();
  });
  window.addEventListener('storage', event => {
    if (event.key !== preferenceKey && event.key !== null) return;
    mode = preferredMode();
    sync();
  });
})();
