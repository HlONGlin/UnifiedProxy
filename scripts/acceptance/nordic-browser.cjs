// Run with Node, Playwright or playwright-core, a Chromium browser, and Mihomo.
// Usage: node scripts/acceptance/nordic-browser.cjs CONTROL NODE MIHOMO MMDB OUTPUT
// UP_PLAYWRIGHT can point to an unpacked Playwright package, UP_BROWSER to Edge.
const assert = require('node:assert/strict');
const {spawn, spawnSync} = require('node:child_process');
const {createHash} = require('node:crypto');
const {readFileSync, writeFileSync, mkdirSync, copyFileSync, openSync, closeSync, mkdtempSync} = require('node:fs');
const {createServer: createHTTPServer} = require('node:http');
const {createServer} = require('node:net');
const {resolve, join} = require('node:path');
const {setTimeout: delay} = require('node:timers/promises');
const {chromium} = require(process.env.UP_PLAYWRIGHT || 'playwright');

const args = process.argv.slice(2).map(value => resolve(value));
assert.equal(args.length, 5, 'usage: nordic-browser.cjs CONTROL NODE MIHOMO MMDB OUTPUT');
const [control, node, mihomo, mmdb, output] = args;
mkdirSync(output, {recursive: true});
const temp = mkdtempSync(join(output, 'fixture-'));
const username = 'nordic-fixture';
const password = 'local-test-fixture';
const themeModes = ['light', 'dark'];
const locales = {
  'zh-CN': '入站与用户', 'zh-TW': '入站與使用者', en: 'Inbounds & users',
  ja: 'インバウンドとユーザー', ru: 'Входящие и пользователи', fa: 'ورودی‌ها و کاربران',
  vi: 'Đầu vào và người dùng', es: 'Entradas y usuarios', tr: 'Gelen bağlantılar ve kullanıcılar',
  uk: 'Вхідні та користувачі', 'pt-BR': 'Entradas e usuários',
};
const results = {platform: process.platform, checks: [], contrasts: [], errors: []};
const processes = [];
const log = (name, details) => {
  results.checks.push(details === undefined ? {name} : {name, details});
  console.log('PASS ' + name);
};

async function eventually(label, condition, timeout = 25000) {
  const deadline = Date.now() + timeout;
  let last;
  do {
    try {
      const value = await condition();
      if (value) return value;
    } catch (error) { last = error; }
    await delay(125);
  } while (Date.now() < deadline);
  throw new Error(label, {cause: last});
}

async function listen(server) {
  await new Promise((resolve, reject) => server.listen(0, '127.0.0.1', resolve).once('error', reject));
  return server.address().port;
}

async function freePort() {
  const server = createServer();
  const port = await listen(server);
  await new Promise(resolve => server.close(resolve));
  return port;
}

function cli(binary, args, input) {
  const result = spawnSync(binary, args, {input, encoding: 'utf8', windowsHide: true, timeout: 50000});
  assert.equal(result.status, 0, result.stderr || String(result.error));
  return result.stdout;
}

async function fixture(name, binary) {
  const data = join(temp, name);
  const port = await freePort();
  mkdirSync(data);
  copyFileSync(mmdb, join(data, 'country.mmdb'));
  cli(binary, ['configure', '--data-dir', data, '--username', username, '--password-stdin',
    '--listen-ip', '127.0.0.1', '--port', String(port), '--path', 'checks', '--core-path', mihomo], password);
  const path = join(data, 'state.json');
  const state = JSON.parse(readFileSync(path, 'utf8'));
  state.settings.apiAddress = `127.0.0.1:${await freePort()}`;
  state.settings.language = 'en';
  writeFileSync(path, JSON.stringify(state));
  const origin = `http://127.0.0.1:${port}`;
  return {name, binary, data, origin, base: origin + '/checks/', settings: state.settings};
}

async function serve(fixture) {
  const file = openSync(join(output, fixture.name + '.log'), 'w');
  const process = spawn(fixture.binary, ['serve', '--data-dir', fixture.data], {
    cwd: fixture.data, stdio: ['ignore', file, file], windowsHide: true,
  });
  closeSync(file);
  processes.push(process);
  await eventually(fixture.name + ' failed to serve login', async () => {
    assert.equal(process.exitCode, null);
    return (await fetch(fixture.base + 'login', {signal: AbortSignal.timeout(1000)})).ok;
  });
}

async function api(context, base, path, data, status = 200, headers = {}) {
  const response = await context.request.fetch(base + path, data === undefined ? {headers} : {method: 'POST', data, headers});
  const envelope = await response.json();
  assert.equal(response.status(), status, `${path}: ${envelope.message || response.statusText()}`);
  return envelope.data;
}

function watch(context) {
  context.on('page', page => {
    page.on('pageerror', error => results.errors.push({url: page.url(), message: error.message, stack: error.stack}));
    page.on('console', message => {
      if (message.type() === 'error' && !message.text().startsWith('Failed to load resource:')) {
        results.errors.push({url:page.url(), message:message.text()});
      }
    });
  });
}

async function loggedInPage(context, fixture, checkLogin = false) {
  const page = await context.newPage();
  await page.goto(fixture.base + 'login');
  if (checkLogin) {
    const brand = page.locator('.up-brand');
    assert.equal((await brand.boundingBox()).width, 44);
    assert.equal(await brand.locator('rect').evaluate(rect => getComputedStyle(rect).fill), 'rgba(79, 91, 213, 0.12)');
    await page.locator('#settings-button').click();
    assert.equal((await page.locator('.theme-switch').boundingBox()).width, 44);
    for (const mode of ['dark', 'light']) {
      await page.locator('.theme-switch > span').click();
      await page.waitForFunction(mode => document.documentElement.dataset.theme === mode, mode);
    }
    await page.locator('#settings-button').click();
    await page.screenshot({path: join(output, 'login.png')});
  }
  await page.locator('#username').fill(username);
  await page.locator('#password').fill(password);
  await page.locator('#login-button').click();
  await page.waitForURL(fixture.base);
  await page.waitForFunction(() => !document.documentElement.hasAttribute('data-i18n-pending'));
  if (checkLogin) log('Login, branded icon and two theme positions');
  return page;
}

async function checkIcons(page) {
  const expected = JSON.parse(readFileSync(join(__dirname, 'icon-contract.json'), 'utf8'));
  const actual = await page.evaluate(async () => {
    const ids = [...document.querySelectorAll('symbol[id^=sf-]')].map(symbol => symbol.id).sort();
    const icon = new DOMParser().parseFromString(await (await fetch(panelURL('media/unifiedproxy.svg'))).text(), 'image/svg+xml');
    return {ids, mark: icon.querySelector('#up-mark').getAttribute('d'), radius: icon.querySelector('rect').getAttribute('rx')};
  });
  assert.deepEqual(actual.ids, expected.slice().sort());
  assert.equal(actual.mark, 'M12 15v12a8 8 0 0 0 16 0V15M28 15h4a6 6 0 0 1 0 12h-4');
  assert.equal(actual.radius, '12.8');
  log('Original UP geometry and all ' + expected.length + ' icon IDs');
}

async function firstPaint(context, page, host, workspace) {
  await page.addInitScript(() => {
    window.nordicFrames = [];
    function record() {
      const label = document.querySelector('#nav [data-view=inbounds] span');
      if (label && getComputedStyle(label).visibility === 'visible') {
        const text = label.textContent.trim();
        if (window.nordicFrames.at(-1) !== text) window.nordicFrames.push(text);
      }
      requestAnimationFrame(record);
    }
    requestAnimationFrame(record);
  });
  const delayedAsset = url => url.pathname.endsWith('/static/xray-import.js');
  await page.route(delayedAsset, async route => {
    await delay(180);
    await route.continue();
  });
  try {
    for (const [language, label] of Object.entries(locales)) {
      await api(context, host, 'api/language', {language});
      await page.evaluate(() => localStorage.setItem('up-language', 'en'));
      await page.goto(workspace);
      await page.waitForFunction(expected => window.nordicFrames.includes(expected), label);
      if (workspace !== host) await page.evaluate(() => refresh());
      assert.deepEqual(await page.evaluate(() => window.nordicFrames), [label], language);
      assert.equal(await page.locator('html').getAttribute('lang'), language);
      assert.equal(await page.locator('html').getAttribute('dir'), language === 'fa' ? 'rtl' : 'ltr');
      log(language + ' first visible frame', {label});
    }
  } finally {
    await page.unroute(delayedAsset);
    await api(context, host, 'api/language', {language: 'en'});
  }
}

async function view(page, name) {
  if (page.viewportSize().width <= 768 && !await page.locator('#nav').isVisible()) await page.locator('#drawer-handle').click();
  await page.locator(`#nav [data-view="${name}"]`).click();
  await page.locator(`#view-${name}`).waitFor({state: 'visible'});
}

async function stageInbound(page, name, port) {
  await page.locator('#add-inbound').click();
  const form = page.locator('#inbound-form');
  await form.waitFor({state: 'visible'});
  await form.locator('[name=name]').fill(name);
  await form.locator('[name=listen]').fill('127.0.0.1');
  await form.locator('[name=port]').fill(String(port));
  await page.locator('[data-tab=clients]').click();
  await form.locator('[name=totalGB]').fill('1');
  await form.locator('[data-client-field=totalGB]').fill('1');
  await page.locator('#save-inbound').click();
  await form.waitFor({state: 'hidden'});
  await page.locator('#commit-pill').waitFor();
}

async function editClientQuota(page, inboundId, gigabytes) {
  const expand = page.locator(`.client-manage-trigger[data-expand-inbound="${inboundId}"]`);
  if (await expand.getAttribute('aria-expanded') !== 'true') await expand.click();
  await page.locator(`[data-edit-client^="${inboundId}:"]`).first().click();
  const editor = page.locator('#client-form');
  await editor.locator('[name=totalGB]').fill(String(gigabytes));
  await page.locator('#save-client').click();
  await editor.waitFor({state:'hidden'});
}

function responseFor(page, action) {
  return page.waitForResponse(response => new URL(response.url()).searchParams.get('action') === action &&
    response.url().includes('/api/config-draft'));
}

async function submitDraft(page, button, status = 200) {
  const pending = responseFor(page, button);
  await page.locator('#draft-' + button).click();
  const response = await pending;
  const body = await response.json();
  assert.equal(response.status(), status, body.message);
  return body.data;
}

async function discard(page) {
  await page.locator('#draft-discard').click();
  await page.locator('.up-dialog-panel .modal-footer .danger-btn').click();
  await page.locator('#commit-pill').waitFor({state: 'hidden'});
}

function waitForAPI(page, path, method) {
  return page.waitForResponse(response => new URL(response.url()).pathname.endsWith('/api/' + path) &&
    response.request().method() === method);
}

async function standaloneTools(page, context, base) {
  await view(page, 'mihomo');
  await page.locator('#canvas-tabs [data-mihomo-tab=outbounds]').click();
  const warp = waitForAPI(page, 'mihomo/warp', 'GET');
  await page.locator('#mihomo-warp').click();
  assert.equal((await (await warp).json()).data.account, null);
  const warpDrawer = page.locator('#warp-modal [role=dialog]');
  assert.equal((await warpDrawer.boundingBox()).width, 440);
  await warpDrawer.locator('#warp-empty').waitFor();
  await page.keyboard.press('Escape');
  await warpDrawer.waitFor({state: 'hidden'});
  log('WARP drawer and authenticated empty-account state');

  const vpn = waitForAPI(page, 'mihomo/vpngate', 'GET');
  await page.locator('#mihomo-vpngate').click();
  const vpnStatus = (await (await vpn).json()).data;
  assert.ok(vpnStatus.presets.some(country => country.code === 'JP'));
  const vpnDrawer = page.locator('#vpngate-modal [role=dialog]');
  assert.equal((await vpnDrawer.boundingBox()).width, 440);
  if (process.platform === 'win32') {
    assert.equal(vpnStatus.install.supported, false);
    await vpnDrawer.getByText('VPNGate is supported only on Linux servers', {exact: true}).waitFor();
    assert.ok(await vpnDrawer.locator('#vpngate-install-button').isHidden());
  }
  await page.keyboard.press('Escape');
  await vpnDrawer.waitFor({state: 'hidden'});
  log('VPNGate drawer and platform support state');

  await view(page, 'settings');
  await page.locator('#canvas-tabs [data-i18n="hub.backups"]').click();
  await page.locator('#backup-tools button').click();
  const backup = page.locator('#backup-modal');
  assert.equal(await backup.locator('#restore-identity').isChecked(), false);
  const zipDownload = page.waitForEvent('download');
  await backup.locator('a[download]').click();
  const zip = await zipDownload;
  assert.match(zip.suggestedFilename(), /\.zip$/i);
  const zipPath = join(temp, 'standalone.zip');
  await zip.saveAs(zipPath);
  await page.keyboard.press('Escape');
  await backup.waitFor({state: 'hidden'});

  await page.locator('#canvas-tabs [data-i18n="hub.migration"]').click();
  await page.locator('#migration-tools [data-i18n="ximport.button"]').click();
  const name = 'VM imported Xray ingress';
  const importConfig = {inbounds: [{tag: name, protocol: 'socks', listen: '127.0.0.1', port: await freePort(),
    settings: {auth: 'password', accounts: [{user: 'xray-fixture', pass: 'local-fixture'}]}}]};
  await page.locator('#ximport-content').fill(JSON.stringify(importConfig));
  const migration = waitForAPI(page, 'import/xray', 'POST');
  await page.locator('#ximport-start').click();
  const imported = await migration;
  assert.equal(imported.status(), 200);
  assert.equal((await imported.json()).data.inbounds, 1);
  const logDownload = page.waitForEvent('download');
  await page.locator('#ximport-download').click();
  assert.match((await logDownload).suggestedFilename(), /\.txt$/i);
  assert.ok((await api(context, base, 'api/state')).state.inbounds.some(item => item.name === name));
  await page.keyboard.press('Escape');
  await page.locator('#xray-import-modal').waitFor({state: 'hidden'});
  log('3x-ui / Xray config import and downloadable conversion log');

  await page.locator('#canvas-tabs [data-i18n="hub.backups"]').click();
  await page.locator('#backup-tools button').click();
  const restoration = waitForAPI(page, 'backup', 'POST');
  await backup.locator('#restore-backup-file').setInputFiles(zipPath);
  await page.locator('.up-dialog-panel .modal-footer .danger-btn').click();
  const restored = await restoration;
  assert.equal(restored.status(), 200);
  assert.equal((await restored.json()).data.identityReplaced, false);
  await backup.waitFor({state: 'hidden'});
  const inbounds = (await api(context, base, 'api/state')).state.inbounds;
  assert.ok(inbounds.some(item => item.name === 'VM YAML ingress'));
  assert.ok(!inbounds.some(item => item.name === name));
  log('Standalone ZIP download and restore with local identity protected');
}

async function themeMatrix(page) {
  await page.locator('.toast.show').waitFor({state: 'hidden'});
  for (const width of [1440, 1280, 390]) {
    await page.setViewportSize({width, height: 920});
    for (const theme of themeModes) {
      await page.evaluate(theme => UPTheme.setMode(theme), theme);
      await view(page, 'dashboard');
      const geometry = await page.evaluate(() => {
        const canvas = document.querySelector('.workspace-canvas');
        const rail = document.querySelector('.shell-rail');
        const css = getComputedStyle(canvas);
        return {radius: css.borderRadius, bodyWidth: document.documentElement.scrollWidth, rail: rail.offsetWidth,
          canvas: css.backgroundColor, shell: getComputedStyle(document.querySelector('.app-shell')).backgroundColor};
      });
      assert.equal(geometry.radius, '14px');
      assert.equal(geometry.bodyWidth, width);
      if (width > 768) assert.equal(geometry.rail, 236);
      assert.equal(geometry.canvas, theme === 'light' ? 'rgb(255, 255, 255)' : 'rgb(20, 25, 35)');
      assert.equal(geometry.shell, theme === 'light' ? 'rgb(235, 238, 243)' : 'rgb(13, 17, 23)');
      const gauges = await page.locator('.gauge').evaluateAll(items => items.map(item => {
        const track = item.querySelector('.gauge-svg').getBoundingClientRect();
        const value = item.querySelector('.gauge-value').getBoundingClientRect();
        const caption = item.querySelector('.gauge-caption').getBoundingClientRect();
        return {height: track.height, clearance: caption.top - track.bottom, gap: track.top - value.bottom};
      }));
      assert.equal(gauges.length, 4);
      for (const {height, clearance, gap} of gauges) {
        assert.equal(height, 4);
        assert.ok(clearance >= 0 && gap >= 0, 'The gauge must leave room for its label and value');
      }
      const contrast = await page.evaluate(() => {
        const style = getComputedStyle(document.documentElement);
        const rgb = key => style.getPropertyValue('--' + key).trim().slice(1).match(/../g).map(hex => parseInt(hex, 16) / 255);
        const luminance = rgb => rgb.map(v => v <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4)
          .reduce((sum, v, i) => sum + v * [.2126, .7152, .0722][i], 0);
        return [['text-primary', 'bg-canvas'], ['text-muted', 'bg-card'], ['text-on-accent', 'accent']].map(([fg, bg]) => {
          const [low, high] = [luminance(rgb(fg)), luminance(rgb(bg))].sort((a, b) => a - b);
          return {fg, bg, ratio: (high + .05) / (low + .05)};
        });
      });
      for (const pair of contrast) {
        assert.ok(pair.ratio >= 4.5, JSON.stringify({theme, ...pair}));
        results.contrasts.push({width, theme, ...pair});
      }
      await page.screenshot({path: join(output, `${width}-${theme}-overview.png`)});
      await view(page, 'inbounds');
      const table = page.locator('#inbounds-table');
      if (width === 390) {
        const scroll = await table.evaluate(element => {
          const container = element.closest('.inbounds-table-wrap');
          container.scrollLeft = container.scrollWidth;
          return {containerWidth:container.clientWidth, contentWidth:container.scrollWidth,
            scrollLeft:container.scrollLeft, tableWidth:element.querySelector('table')?.getBoundingClientRect().width};
        });
        assert.ok(scroll.contentWidth > scroll.containerWidth && scroll.scrollLeft > 0,
          'mobile inbound table must scroll horizontally ' + JSON.stringify(scroll));
      }
      const trigger = page.locator('#add-inbound');
      await trigger.click();
      const drawer = page.locator('#drawer-backdrop.open > .drawer');
      await drawer.waitFor();
      assert.equal(Math.round((await drawer.boundingBox()).width), Math.min(width - 12, 440));
      assert.equal(await drawer.locator('[role=tab]').count(), 3);
      assert.equal(await page.evaluate(() => document.activeElement.id), 'close-drawer');
      await page.keyboard.press('Shift+Tab');
      assert.equal(await page.evaluate(() => document.activeElement.id), 'save-inbound');
      await page.keyboard.press('Escape');
      await drawer.waitFor({state: 'hidden'});
      assert.equal(await page.evaluate(() => document.activeElement.id), 'add-inbound');
      log(`${width}px ${theme} canvas, contrast, table and drawer`);
    }
  }
  await page.setViewportSize({width: 1440, height: 920});
  await page.evaluate(() => UPTheme.setMode('light'));
}

async function standaloneChecks(browser) {
  const standalone = await fixture('standalone', node);
  await serve(standalone);
  const ctx = await browser.newContext({viewport: {width: 1440, height: 920}, reducedMotion: 'reduce'});
  await ctx.grantPermissions(['clipboard-read', 'clipboard-write'], {origin: standalone.origin});
  watch(ctx);
  const page = await loggedInPage(ctx, standalone, true);
  await page.waitForFunction(() => app.state?.running);
  await checkIcons(page);
  const previous = await api(ctx, standalone.base, 'api/state');
  await view(page, 'inbounds');
  await stageInbound(page, 'VM local ingress', await freePort());
  assert.equal((await api(ctx, standalone.base, 'api/state')).draftRevision, previous.draftRevision);
  await page.locator('#draft-diff').click();
  await page.locator('#draft-diff-drawer .added').filter({hasText: 'VM local ingress'}).first().waitFor();
  await page.keyboard.press('Escape');
  await submitDraft(page, 'validate');
  await submitDraft(page, 'apply');
  await page.locator('#commit-pill').waitFor({state: 'hidden'});
  const applied = await api(ctx, standalone.base, 'api/state');
  const inbound = applied.state.inbounds.find(item => item.name === 'VM local ingress');
  assert.ok(inbound);
  assert.equal(applied.startedAt, previous.startedAt);
  const token = applied.state.subscriptionTokens[inbound.clients[0].username];
  assert.ok(token);
  log('Local draft isolation, line diff, Mihomo validation, hot reload and subscription token');
  await themeMatrix(page);
  await view(page, 'dashboard');
  const cpuHistory = waitForAPI(page, 'server/cpuHistory/2', 'GET');
  await page.locator('#cpu-history-open').click();
  const cpuDrawer = page.locator('#cpu-history-modal');
  await cpuDrawer.locator('#cpu-history-chart').waitFor();
  assert.equal((await cpuHistory).status(), 200);
  const fiveHours = waitForAPI(page, 'server/cpuHistory/300', 'GET');
  await cpuDrawer.locator('#cpu-history-span').selectOption('300');
  assert.equal((await fiveHours).status(), 200);
  await page.keyboard.press('Escape');
  await cpuDrawer.waitFor({state: 'hidden'});
  log('CPU history drawer from the hardware strip, 2-minute and 5-hour views');
  for (const hub of ['dashboard', 'inbounds', 'mihomo', 'subtemplates', 'fleet', 'settings']) await view(page, hub);
  assert.equal(await page.locator('#nav [data-view]').count(), 6);
  assert.equal(await page.locator('.server-workspace-switcher').count(), 0);
  assert.ok(await page.locator('.server-shortcuts').isHidden());
  await page.keyboard.press('Control+k');
  await page.locator('.cmd-modal').waitFor();
  await page.keyboard.press('Escape');
  await page.locator('.cmd-modal').waitFor({state: 'hidden'});
  log('Six local hubs and Ctrl+K');
  await view(page, 'inbounds');
  await stageInbound(page, 'VM discarded ingress', await freePort());
  await discard(page);
  assert.equal((await api(ctx, standalone.base, 'api/state')).draftRevision, applied.draftRevision);
  await view(page, 'mihomo');
  await page.locator('#basics-mode').selectOption('direct');
  await page.locator('#commit-pill').waitFor();
  const preview = responseFor(page, 'preview');
  await page.locator('#canvas-actions button:has([data-i18n="hub.yamlRoute"])').click();
  const yaml = page.locator('#yaml-route-drawer');
  const previewResponse = await preview;
  const previewBody = await previewResponse.json();
  assert.equal(previewResponse.status(), 200, previewBody.message);
  assert.equal(JSON.parse(previewBody.data.model).basics.mode, 'direct');
  const yamlMode = /^mode:[ \t]*(.*)$/m.exec(previewBody.data.config)?.[1]?.trim();
  assert.ok(['direct', '"direct"', "'direct'"].includes(yamlMode), 'unexpected YAML mode: ' + yamlMode);
  await yaml.locator('.inspector-actions').waitFor();
  assert.equal(await yaml.locator('textarea').inputValue(), previewBody.data.config);
  const downloadEvent = page.waitForEvent('download');
  await yaml.locator('[data-i18n="modal.downloadYaml"]').click();
  const download = await downloadEvent;
  assert.equal(download.suggestedFilename(), 'config.yaml');
  assert.equal(readFileSync(await download.path(), 'utf8'), previewBody.data.config);
  await yaml.locator('[data-tab=route]').click();
  await yaml.locator('[name=host]').fill('example.org');
  await yaml.locator('form button').click();
  await yaml.getByText('DIRECT', {exact: true}).waitFor();
  await page.keyboard.press('Escape');
  await discard(page);
  log('Mihomo settings draft, matching YAML preview and download, route simulation and discard');
  await view(page, 'subtemplates');
  await page.locator('#canvas-tabs button:has([data-i18n="hub.subUsers"])').click();
  await page.locator('#manage-subscription-tokens').click();
  const user = page.locator('.subscription-token-row').filter({hasText:inbound.clients[0].username});
  await user.locator('[data-copy-subscription]').click();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  assert.ok(copied.endsWith('/' + token));
  await user.locator('[data-preview-subscription]').click();
  const frame = page.frameLocator('.subscription-preview-frame');
  await frame.locator('#sub-qr').waitFor();
  const caesar = new URL(await frame.locator('#caesar-import').getAttribute('href'));
  assert.equal(caesar.protocol, 'clash-caesar:');
  assert.equal(caesar.searchParams.get('url'), await frame.locator('#clash-url').innerText());
  assert.equal(caesar.searchParams.get('name'), inbound.clients[0].username);
  assert.equal(await frame.locator('meter').getAttribute('max'), '100');
  assert.equal(await frame.locator('.node-head .status').innerText(), 'Online');
  const qr = await frame.locator('#sub-qr').evaluate(canvas => {
    const pixels = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height).data;
    const shades = new Set();
    for (let i = 0; i < pixels.length; i += 4) shades.add(pixels[i]);
    return Array.from(shades);
  });
  assert.ok(qr.includes(0) && qr.includes(255), 'QR should render dark and light pixels');
  for (const platform of ['android', 'ios', 'mac']) {
    await frame.locator(`#${platform}-btn`).click();
    await frame.locator(`#${platform}-menu [role=menuitem]`).first().waitFor();
  }
  await frame.locator('.node-copy').click();
  const nodeURL = await frame.locator('.node-url').innerText();
  await eventually('Node link must be copied', async () => await page.evaluate(() => navigator.clipboard.readText()) === nodeURL);
  const url = await frame.locator('#sub-url').innerText();
  await frame.locator('#sub-url').click();
  await eventually('Subscription URL must be copied', async () => await page.evaluate(() => navigator.clipboard.readText()) === url);
  assert.equal(url, copied);
  await page.screenshot({path: join(output, 'subscription-preview.png')});
  log('Per-user copy and live mobile portal with quota, node status, QR, platform menus and Caesar deep link');
  await page.locator('#mobile-subscription-drawer .modal-close').click();
  await page.locator('#subscription-tokens-modal .modal-close').click();
  await view(page, 'inbounds');
  await page.locator(`[data-edit-inbound="${inbound.id}"]`).click();
  await page.locator('#inbound-form [data-tab=clients]').click();
  await page.locator('#inbound-client-list [data-draft-client-edit]').click();
  await page.locator('#client-form [name=totalGB]').fill('2');
  await page.locator('#save-client').click();
  await page.locator('#client-form').waitFor({state:'hidden'});
  await page.locator('#save-inbound').click();
  await page.locator('#inbound-form').waitFor({state:'hidden'});
  await editClientQuota(page, inbound.id, 3);
  assert.equal((await api(ctx, standalone.base, 'api/state')).draftRevision, applied.draftRevision);
  await submitDraft(page, 'apply');
  await page.locator('#commit-pill').waitFor({state:'hidden'});
  const edited = await api(ctx, standalone.base, 'api/state');
  assert.equal(edited.state.inbounds.find(item => item.id === inbound.id).clients[0].total, 3 * 1073741824);
  assert.equal(edited.state.subscriptionTokens[inbound.clients[0].username], token);
  assert.equal(edited.startedAt, applied.startedAt);
  assert.equal(edited.state.inbounds.find(item => item.id === inbound.id).clients[0].createdAt, inbound.clients[0].createdAt);
  log('Client editor in the inbound drawer and repeated edits retain identity, subscription and running core');

  await page.locator('#general-actions').click();
  await page.locator('[data-general=import]').click();
  const importPort = await freePort();
  const source = `type: socks\nname: VM YAML ingress\nlisten: 127.0.0.1\nport: ${importPort}\nudp: true\nusers:\n  - username: yaml-client\n    password: local-fixture\n`;
  await page.locator('#inbound-import-yaml').fill(source);
  await page.locator('#import-inbound-submit').click();
  await page.locator('#inbound-import-form').waitFor({state:'hidden'});
  await page.locator('#commit-pill').waitFor();
  assert.equal((await api(ctx, standalone.base, 'api/state')).draftRevision, edited.draftRevision);
  const imported = page.getByRole('button', {name:'VM YAML ingress',exact:true});
  await imported.click();
  await page.locator('#inbound-form [data-tab=clients]').click();
  assert.ok(await page.locator('#inbound-form [name=simpleAuthEnabled]').isChecked());
  await page.locator('#inbound-add-bulk').click();
  const bulk = page.locator('#client-bulk-form');
  await bulk.locator('[name=prefix]').fill('drawer-');
  await bulk.locator('[name=last]').fill('2');
  await bulk.locator('button[type=submit]').click();
  await bulk.waitFor({state:'hidden'});
  assert.equal(await page.locator('#inbound-client-list [data-draft-client-edit]').count(), 3);
  await page.locator('#save-inbound').click();
  await page.locator('#inbound-form').waitFor({state:'hidden'});
  await page.locator('#general-actions').click();
  await page.locator('[data-general=bulk]').click();
  await bulk.locator('[name=inboundId]').selectOption({label:'VM YAML ingress'});
  await bulk.locator('[name=prefix]').fill('menu-');
  await bulk.locator('[name=last]').fill('2');
  await bulk.locator('button[type=submit]').click();
  await bulk.waitFor({state:'hidden'});
  assert.equal((await api(ctx, standalone.base, 'api/state')).draftRevision, edited.draftRevision);
  await submitDraft(page, 'apply');
  await page.locator('#commit-pill').waitFor({state:'hidden'});
  const final = await api(ctx, standalone.base, 'api/state');
  assert.deepEqual(final.state.inbounds.find(item => item.name === 'VM YAML ingress').clients.map(client => client.username),
    ['yaml-client', 'drawer-1', 'drawer-2', 'menu-1', 'menu-2']);
  assert.equal(final.startedAt, applied.startedAt);
  log('YAML import and both bulk-account entry points share one draft and apply without restarting Mihomo');
  await standaloneTools(page, ctx, standalone.base);
  await api(ctx, standalone.base, 'api/core/stop', {});
  await ctx.close();
}

async function fleetRecovery(page, context, host) {
  const files = new Map();
  const authorization = 'Basic ' + Buffer.from('fixture:local-backup').toString('base64');
  const dav = createHTTPServer(async (request, response) => {
    if (request.headers.authorization !== authorization) {
      response.writeHead(401).end();
      return;
    }
    if (request.method === 'PUT') {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      files.set(request.url, Buffer.concat(chunks));
      response.writeHead(201).end();
    } else if (request.method === 'GET' && files.has(request.url)) {
      response.end(files.get(request.url));
    } else {
      response.writeHead(404).end();
    }
  });
  const davPort = await listen(dav);
  try {
    await page.goto(host + 'host/');
    await page.locator('#canvas-tabs').getByRole('button', {name:'Backup & WebDAV'}).click();
    const backupDownload = page.waitForEvent('download');
    await page.locator('#fleet-content a[download="fleet-backup.json"]').click();
    assert.equal((await backupDownload).suggestedFilename(), 'fleet-backup.json');
    const service = page.locator('#fleet-content details').filter({hasText: 'WebDAV remote backup'});
    await service.locator('summary').click();
    await service.getByLabel('WebDAV URL').fill(`http://127.0.0.1:${davPort}/fleet.json`);
    await service.getByLabel('Username').fill('fixture');
    await service.getByLabel('Password').fill('local-backup');
    const upload = waitForAPI(page, 'fleet/backup', 'POST');
    await service.getByRole('button', {name: 'Upload backup'}).click();
    assert.equal((await upload).status(), 200);
    const original = files.get('/fleet.json');
    assert.ok(original?.length > 0);
    const checksum = files.get('/fleet.json.sha256');
    assert.equal(checksum.toString(), createHash('sha256').update(original).digest('hex'));
    const temporary = await api(context, host, 'api/fleet/nodes', {name: 'After backup', address: '127.0.0.1'});
    async function restore(status) {
      const download = waitForAPI(page, 'fleet/backup', 'POST');
      await service.getByRole('button', {name: 'Restore from WebDAV'}).click();
      await page.locator('.up-dialog-panel .modal-footer .danger-btn').click();
      assert.equal((await download).status(), status);
      return (await api(context, host, 'api/fleet')).nodes;
    }
    files.set('/fleet.json.sha256', Buffer.from('invalid'));
    assert.ok((await restore(400)).some(item => item.id === temporary.id));
    files.set('/fleet.json.sha256', checksum);
    const restored = await restore(200);
    assert.equal(restored.length, 2);
    assert.ok(!restored.some(item => item.id === temporary.id));
    log('Fleet backup download and authenticated loopback WebDAV upload, checksum rejection and restore');
  } finally {
    await new Promise(resolve => dav.close(resolve));
  }

  await page.locator('#canvas-tabs').getByRole('button', {name:'Legacy migration'}).click();
  const legacy = {version: 1, settings: {}, tasks: [], nodes: [{id: 'legacy-fixture',
    name: 'VM legacy migration', address: '127.0.0.1', apiKey: 'obsolete-local-fixture', ports: [{
      id: 'legacy-port', port: await freePort(), protocol: 'TCP', proxyType: 'mieru',
      username: 'legacy-user', password: 'local-fixture', enabled: true,
    }]}]};
  await page.locator('#fleet-content input[type=file]').setInputFiles({name:'merit.json', mimeType:'application/json',
    buffer:Buffer.from(JSON.stringify(legacy))});
  const migration = waitForAPI(page, 'fleet/import/merit', 'POST');
  await page.getByRole('button', {name: 'Import and convert'}).click();
  assert.equal((await migration).status(), 200);
  const conversion = page.waitForEvent('download');
  await page.locator('a[download="merit-conversion-log.json"]').click();
  assert.equal((await conversion).suggestedFilename(), 'merit-conversion-log.json');
  const nodes = (await api(context, host, 'api/fleet')).nodes;
  assert.ok(nodes.some(item => item.name === 'VM legacy migration' && item.desiredRevision > 0));
  log('Legacy merit.json migration creates a node policy and exposes the conversion log');
}

async function controlNavigation(page, host) {
  const sidebar = page.locator('#nav [data-view]');
  const tabs = page.locator('#canvas-tabs');
  for (const [path, active, labels] of [
    ['', 'fleet', []],
    ['#tasks', 'tasks', ['Launch task', 'Execution history & audit']],
    ['#certs', 'certificates', []],
    ['#subs', 'subscriptions', ['Subscription Templates', 'Cross-node aggregation policies']],
    ['host/', 'host', ['Global defaults', 'Backup & WebDAV', 'Legacy migration', 'Account & panel']],
  ]) {
    await page.goto(host + path);
    await page.locator(`#nav [data-view="${active}"][aria-current=page]`).waitFor();
    if (labels.length) await tabs.locator('button').first().waitFor();
    assert.equal(await sidebar.count(), 5);
    assert.deepEqual(await tabs.locator('button').allTextContents(), labels);
    if (!labels.length) assert.ok(await tabs.isHidden());
    assert.deepEqual(await page.locator('#crumb').evaluate(title => {
      const css = getComputedStyle(title);
      return [css.fontSize,css.fontWeight,css.letterSpacing];
    }), ['20px','600','-0.4px']);
    if (active === 'tasks') {
      await tabs.getByRole('button', {name:labels[1]}).click();
      await page.locator('#fleet-tasks').waitFor();
      assert.ok(await page.locator('[data-fleet-batch-submit]').isHidden());
    }
    if (active === 'subscriptions') {
      await page.locator('#subtpl-variants button').first().waitFor();
      await tabs.getByRole('button', {name:labels[1]}).click();
      assert.ok(await page.locator('#subtpl-root').isHidden());
      await tabs.getByRole('button', {name:labels[0]}).click();
      await page.locator('#subtpl-variants button').first().waitFor();
    }
  }
  log('Five control routes with module-specific tabs and 20px headings');
}

async function fleetChecks(browser) {
  const controller = await fixture('control', control);
  await serve(controller);
  const ctx = await browser.newContext({viewport: {width: 1440, height: 920}, reducedMotion: 'reduce'});
  await ctx.grantPermissions(['clipboard-read', 'clipboard-write'], {origin: controller.origin});
  watch(ctx);
  const page = await loggedInPage(ctx, controller);
  const host = controller.base;
  await controlNavigation(page, host);
  await page.goto(host);
  await page.locator('#nav [data-view=fleet][aria-current=page]').waitFor();
  const name = 'VM Nordic child';
  await page.locator('#server-shortcuts-add').click();
  const form = page.locator('#fleet-add-form');
  await form.getByLabel(/^Server name/).fill(name);
  await form.getByLabel(/^Child server public address/).fill('127.0.0.1');
  const cardResponse = waitForAPI(page, 'fleet/nodes', 'POST');
  const tokenResponse = waitForAPI(page, 'fleet/tokens', 'POST');
  await form.locator('button[type=submit]').click();
  const card = (await (await cardResponse).json()).data;
  const token = (await (await tokenResponse).json()).data;
  const enrollment = page.locator('dialog[open]').filter({has: page.locator('[data-enrollment-node]')});
  await enrollment.waitFor();
  assert.equal((await enrollment.boundingBox()).width, 440);
  const command = await enrollment.locator('.fleet-command').first().textContent();
  assert.ok(command.includes(controller.origin + '/fleet/v1/install.sh') && command.includes(token.token));
  await enrollment.getByRole('button', {name: 'Copy one-command setup'}).click();
  await enrollment.getByText(/^Setup command copied/).waitFor();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  assert.ok(copied === command, 'Enrollment clipboard must match the displayed command');
  const installer = await ctx.request.get(controller.origin + '/fleet/v1/install.sh');
  assert.equal(installer.status(), 200);
  const script = await installer.text();
  assert.match(script, /\bsystemctl\b/);
  assert.match(script, /\brc-service\b/);
  await enrollment.getByRole('button', {name: 'Close', exact: true}).click();
  log('Workspace enrollment drawer, clipboard and served systemd/OpenRC installer');
  const child = await fixture('child', node);
  cli(node, ['agent', 'join', '--data-dir', child.data, '--control', controller.origin,
    '--control-key', token.controlKey, '--token-stdin', '--name', name], token.token);
  await serve(child);
  const fleet = () => api(ctx, host, 'api/fleet');
  const findNode = async () => (await fleet()).nodes.find(item => item.id === card.id);
  await eventually('Child must report online with a running Mihomo', async () => {
    const status = await findNode();
    return status?.online && status.status?.running && status.status.capabilities.includes('validate-state');
  });
  await eventually('Child must report a measured heartbeat latency', async () => (await findNode()).latencyMs > 0);
  await page.reload();
  const option = page.locator('#server-shortcuts-list .server-shortcut').filter({hasText: name});
  await option.waitFor();
  assert.equal((await option.boundingBox()).height, 36);
  assert.match(await option.innerText(), /\d+ ms|127\.0\.0\.1/);
  const filters = page.getByRole('group', {name:'Connection status'});
  await filters.getByRole('button', {name:'Offline',exact:true}).click();
  await page.locator('.fleet-node-card').waitFor({state:'hidden'});
  await filters.getByRole('button', {name:'Online',exact:true}).click();
  await page.locator('.fleet-node-card').waitFor();
  await page.locator('#nav [data-view=certificates]').click();
  await page.locator('#canvas-actions').getByRole('button', {name:'Issue certificate'}).click();
  assert.equal(await page.locator('#fleet-issue-name').evaluate(input => document.activeElement === input), true);
  await page.locator('#nav [data-view=fleet]').click();
  await option.click();
  const workspace = host + 'nodes/' + card.id + '/';
  await page.waitForURL(workspace);
  await page.waitForFunction(() => app.state?.online);
  log('Control portal, authenticated enrollment, measured heartbeat latency and workspace search');
  await firstPaint(ctx, page, host, workspace);
  await page.goto(workspace);
  await page.waitForFunction(() => app.state?.online);
  await view(page, 'inbounds');
  await stageInbound(page, 'VM fleet ingress', await freePort());
  const validation = await submitDraft(page, 'validate');
  assert.equal(validation.fleetTask.kind, 'validate-state');
  await page.waitForFunction(() => !document.querySelector('#draft-apply').disabled, null, {timeout: 65000});
  const published = await submitDraft(page, 'apply');
  assert.equal(published.fleetTask.kind, 'apply-state');
  await page.locator('#commit-pill').waitFor({state: 'hidden', timeout: 70000});
  await eventually('Child must acknowledge the published revision', async () => (await findNode()).status.revision === published.desiredRevision);
  assert.match(readFileSync(join(child.data, 'config.yaml'), 'utf8'), /VM fleet ingress/);
  log('Fleet draft validation, policy publication and child acknowledgement');
  await page.screenshot({path: join(output, 'child-inbounds.png')});
  const childCtx = await browser.newContext();
  await api(childCtx, child.base, 'api/auth/login', {username, password});
  const installed = await api(childCtx, child.base, 'api/state');
  assert.ok(installed.state.inbounds.some(item => item.name === 'VM fleet ingress'));
  await api(childCtx, child.base, 'api/core/stop', {}, 409);
  const configPath = join(child.data, 'config.yaml');
  const previousConfig = readFileSync(configPath);
  const occupied = createServer();
  try {
    await stageInbound(page, 'VM fleet retry', await listen(occupied));
    const failed = await submitDraft(page, 'apply');
    const task = await eventually('Child must reject the occupied port', async () => {
      const task = await api(ctx, workspace, 'api/node-tasks/' + failed.fleetTask.id);
      return task.result && task;
    });
    assert.notEqual(task.result.status, 'success');
    assert.deepEqual(readFileSync(configPath), previousConfig);
    assert.equal((await api(childCtx, child.base, 'api/state')).draftRevision, installed.draftRevision);
    await page.locator('#draft-apply[data-i18n="draft.retry"]:enabled').waitFor();
    await page.locator('#draft-diff').click();
    await page.locator('#draft-diff-drawer .added').filter({hasText:'VM fleet retry'}).first().waitFor();
    await page.keyboard.press('Escape');
    await new Promise(resolve => occupied.close(resolve));
    const retried = await submitDraft(page, 'apply');
    assert.equal(retried.desiredRevision, failed.desiredRevision);
    await page.locator('#commit-pill').waitFor({state:'hidden',timeout:70000});
    await eventually('Retry must reach the child', async () => (await findNode()).status.revision === retried.desiredRevision);
    assert.match(readFileSync(configPath, 'utf8'), /VM fleet retry/);
    log('Failed fleet publication preserves the running configuration and retries the same revision');
  } finally {
    if (occupied.listening) await new Promise(resolve => occupied.close(resolve));
  }
  const secondName = 'VM Nordic second child';
  const secondCard = await api(ctx, host, 'api/fleet/nodes', {name:secondName, address:'127.0.0.1'});
  const secondToken = await api(ctx, host, 'api/fleet/tokens', {nodeId:secondCard.id, name:secondName});
  const second = await fixture('second-child', node);
  cli(node, ['agent', 'join', '--data-dir', second.data, '--control', controller.origin,
    '--control-key', secondToken.controlKey, '--token-stdin', '--name', secondName], secondToken.token);
  await serve(second);
  const secondWorkspace = host + 'nodes/' + secondCard.id + '/';
  const managed = installed.state.inbounds.find(item => item.name === 'VM fleet ingress');
  const batchUser = managed.clients[0].username;
  await api(ctx, secondWorkspace, 'api/inbounds', {...managed,id:'',port:await freePort()});
  const nodeIDs = [card.id, secondCard.id];
  const revisions = async () => {
    const state = await fleet();
    return nodeIDs.map(id => state.nodes.find(node => node.id === id)?.status?.revision || 0);
  };
  const desiredRevisions = async () => {
    const state = await fleet();
    return nodeIDs.map(id => state.nodes.find(node => node.id === id)?.desiredRevision || 0);
  };
  await eventually('Both children must have applied their starting policy', async () => {
    const installed = await revisions();
    const desired = await desiredRevisions();
    return installed.every((revision, i) => revision > 0 && revision === desired[i]);
  });
  const batchBase = await desiredRevisions();
  const stale = {nodes:nodeIDs, action:'quota', username:batchUser, total:5 * 1073741824};
  const staleReview = await api(ctx, host, 'api/fleet/batch', {...stale,preview:true});
  await page.goto(host);
  await page.locator('#fleet-select-all').check();
  await page.locator('[data-fleet-batch-tasks]').click();
  await page.locator('[data-fleet-batch-action]').selectOption('quota');
  await page.locator('.fleet-field:has-text("Username") input').fill(batchUser);
  await page.locator('.fleet-field input[type=number]').fill('4');
  await page.locator('[data-fleet-batch-submit]').click();
  const batch = page.locator('dialog[open]:has([data-fleet-batch-publish])');
  await batch.locator('.fleet-batch-targets li').last().waitFor();
  assert.equal(await batch.locator('.fleet-batch-targets li').count(), 2);
  assert.deepEqual(await desiredRevisions(), batchBase);
  await batch.locator('[data-fleet-batch-publish]').click();
  await batch.waitFor({state:'hidden'});
  const publishedBatch = await desiredRevisions();
  assert.deepEqual(publishedBatch, batchBase.map(revision => revision + 1));
  await api(ctx, host, 'api/fleet/batch', {...stale,base:staleReview.base}, 409);
  assert.deepEqual(await desiredRevisions(), publishedBatch);
  await eventually('Both children must acknowledge the quota batch', async () => {
    const applied = await revisions();
    return applied.every((revision,i) => revision === publishedBatch[i]);
  });
  await page.goto(workspace + '#inbounds');
  await page.waitForFunction(() => app.state?.nodeName && app.currentView === 'inbounds');
  await page.evaluate(() => {
    window.originalNav = document.querySelector('#nav');
    window.originalActive = document.querySelector('#nav [aria-current=page]');
  });
  assert.equal(await page.locator('#nav [data-view]').count(), 5);
  const picker = page.locator('.server-workspace-switcher-button');
  const search = page.locator('.server-workspace-node-search input');
  const secondOption = page.locator('.server-workspace-node-option').filter({hasText:secondName});
  for (const theme of themeModes) {
    await page.evaluate(theme => UPTheme.setMode(theme), theme);
    await picker.click();
    await search.fill(secondName);
    await secondOption.waitFor();
    assert.equal((await secondOption.boundingBox()).height, 36);
    assert.deepEqual(await search.evaluate(input => {
      const style = getComputedStyle(input);
      return [style.outlineWidth, style.borderTopWidth, style.boxShadow, getComputedStyle(input.parentElement).boxShadow];
    }), ['0px','0px','none','rgba(79, 91, 213, 0.12) 0px 0px 0px 3px']);
    assert.equal(await page.locator('.server-workspace-node-list').evaluate(list => getComputedStyle(list,'::-webkit-scrollbar').width), '5px');
    await page.screenshot({path:join(output, 'node-picker-' + theme + '.png')});
    await page.keyboard.press('Escape');
  }
  await picker.click();
  await search.fill(secondName);
  const targetState = secondWorkspace + 'api/state';
  const failState = route => route.fulfill({status:503, json:{message:'Fixture node unavailable'}});
  await page.route(targetState, failState);
  await secondOption.click();
  await page.locator('#toast').getByText('Fixture node unavailable').waitFor();
  assert.equal(page.url(), workspace + '#inbounds');
  assert.equal(await page.evaluate(() => app.state.nodeName), name);
  await page.unroute(targetState, failState);
  await page.keyboard.press('Escape');
  await stageInbound(page, 'VM unsaved switch draft', await freePort());
  await picker.click();
  await search.fill(secondName);
  await secondOption.click();
  await page.locator('.up-dialog.open').getByRole('button', {name:'Cancel'}).click();
  assert.equal(page.url(), workspace + '#inbounds');
  await page.locator('#commit-pill').waitFor();
  await picker.click();
  await search.fill(secondName);
  await secondOption.click();
  await page.locator('.up-dialog.open .danger-btn').click();
  await page.waitForURL(secondWorkspace + '#inbounds');
  await page.waitForFunction(({id,name}) => app.currentView === 'inbounds' && app.state?.nodeName === name && document.documentElement.dataset.nodeId === id && UPFleet.selectedNode === id, {id:secondCard.id,name:secondName});
  assert.ok(await page.evaluate(() => window.originalNav === document.querySelector('#nav') && window.originalActive === document.querySelector('#nav [aria-current=page]')));
  assert.ok(await page.locator('#view-inbounds').getByText('VM fleet retry', {exact:true}).isHidden());
  await page.locator('#view-inbounds').getByText('VM fleet ingress', {exact:true}).waitFor();
  await page.locator('#commit-pill').waitFor({state:'hidden'});
  await page.goBack();
  await page.waitForFunction(name => app.state?.nodeName === name, name);
  await page.goForward();
  await page.waitForFunction(name => app.state?.nodeName === name, secondName);
  const viewport = page.viewportSize();
  await page.setViewportSize({width:390,height:844});
  await page.locator('#toast.show').waitFor({state:'hidden'});
  await picker.click();
  const pickerBox = await page.locator('#server-workspace-node-picker').boundingBox();
  assert.ok(pickerBox && pickerBox.x >= 0 && pickerBox.x + pickerBox.width <= 390);
  await page.screenshot({path:join(output, 'node-picker-mobile.png')});
  await page.keyboard.press('Escape');
  await page.setViewportSize(viewport);
  await page.locator('#nav [data-view=logs]').click();
  await page.locator('#canvas-tabs').getByRole('button', {name:'Live Connections',exact:true}).click();
  await picker.click();
  await search.fill(name);
  await page.locator('.server-workspace-node-option').filter({hasText:name}).click();
  await page.waitForURL(workspace + '#connections');
  assert.equal(await page.locator('#canvas-tabs [aria-current=page]').innerText(), 'Live Connections');
  await page.waitForFunction(name => app.state?.nodeName === name, name);
  assert.ok(await page.evaluate(() => window.originalNav === document.querySelector('#nav')));
  log('Node picker in both themes, failed loads, draft confirmation and in-place switching with browser history');
  const secondCtx = await browser.newContext();
  await api(secondCtx, second.base, 'api/auth/login', {username, password});
  for (const [browserContext, base] of [[childCtx,child.base],[secondCtx,second.base]]) {
    const state = await api(browserContext, base, 'api/state');
    const user = state.state.inbounds.flatMap(inbound => inbound.clients).find(client => client.username === batchUser);
    assert.equal(user.total, 4 * 1073741824);
    assert.equal(user.id, managed.clients[0].id);
  }
  log('Two-node quota review, stale review conflict, policy receipts and client identity');
  await secondCtx.close();
  await childCtx.close();
  await fleetRecovery(page, ctx, host);
  await ctx.close();
}

async function main() {
  const browser = await chromium.launch({headless: true, executablePath: process.env.UP_BROWSER || undefined});
  results.browser = browser.version();
  try {
    await standaloneChecks(browser);
    await fleetChecks(browser);
    assert.deepEqual(results.errors, []);
    log('No JavaScript exceptions');
    results.passed = true;
  } catch (error) {
    results.failure = error.stack;
    for (const context of browser.contexts()) {
      const page = context.pages().at(-1);
      if (page) await page.screenshot({path: join(output, 'failure.png'), timeout: 4000}).catch(() => {});
    }
    throw error;
  } finally {
    writeFileSync(join(output, 'browser-results.json'), JSON.stringify(results, null, 2));
    await browser.close();
    for (const child of processes) {
      if (child.exitCode !== null || !child.pid) continue;
      if (process.platform === 'win32') spawnSync('taskkill', ['/pid', String(child.pid), '/t', '/f'], {windowsHide: true});
      else child.kill('SIGTERM');
    }
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
