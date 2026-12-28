// RemKit Browser Bridge (Manifest V3)
// Thin native-messaging proxy connecting shared tabs (the "RemKit" tab group)
// to remkit-agent via `remkit-agent browser-host`.
//
// Wire protocol:
//   Host -> Extension: { type: "bridge", connected: true|false }
//                      { id, method, params }
//   Extension -> Host: { type: "hello", protocol, capabilities, browser, engine, version, fileAccess }
//                      { id, result } | { id, error }
//                      { type: "event", event, ... }

const HOST = 'dev.remkit.browser';
const GROUP = 'RemKit';
const PROTOCOL = '1.3';
const BRIDGE = 1;
const CAPABILITIES = ['cdp.session', 'call', 'configure'];

let port = null;
let connected = false;
const attached = new Set();
const DEFAULTS = { followOpeners: true };
let config = { ...DEFAULTS };
const closing = new Set();
let sharing = Promise.resolve();

function withGroupLock(work) {
  const next = sharing.then(work, work);
  sharing = next.catch(() => {});
  return next;
}

function connect() {
  if (port) return;
  try {
    port = chrome.runtime.connectNative(HOST);
  } catch (error) {
    port = null;
    return;
  }
  port.onMessage.addListener(received);
  port.onDisconnect.addListener(() => {
    port = null;
    setConnected(false);
  });
}

function setConnected(value) {
  if (connected === value) return;
  connected = value;
  if (!value) {
    config = { ...DEFAULTS };
  }
  showState();
  if (value) hello();
}

async function hello() {
  const [fileAccess, version] = await Promise.all([
    chrome.extension.isAllowedFileSchemeAccess().catch(() => null),
    chromiumVersion(),
    withGroupLock(consolidatedGroups).catch(() => null),
  ]);
  if (!connected) return;
  send({
    type: 'hello',
    protocol: BRIDGE,
    capabilities: CAPABILITIES,
    browser: browserName(),
    engine: version ? `Chromium ${version}` : 'Chromium',
    version: chrome.runtime.getManifest().version,
    fileAccess,
  });
}

async function chromiumVersion() {
  try {
    const { fullVersionList } = await navigator.userAgentData.getHighEntropyValues(['fullVersionList']);
    const chromium = fullVersionList?.find((b) => b.brand === 'Chromium');
    if (chromium?.version) return chromium.version;
  } catch (error) {
    // Fallback to userAgent below.
  }
  return /(?:Chrome|Chromium)\/([\d.]+)/.exec(navigator.userAgent)?.[1] ?? null;
}

function browserName() {
  const brands = navigator.userAgentData?.brands ?? [];
  const named = brands.find((b) => !/Not.A.Brand|Chromium/i.test(b.brand));
  return named?.brand ?? brands.find((b) => /Chromium/i.test(b.brand))?.brand ?? 'Chromium';
}

function showState() {
  chrome.action.setBadgeBackgroundColor({ color: connected ? '#0067e6' : '#c0392b' });
  chrome.action.setBadgeText({ text: connected ? '' : '!' });
  chrome.action.setTitle({
    title: connected
      ? 'RemKit: connected (click to share/unshare this tab)'
      : 'RemKit: not connected (start remkit-agent & run remkit-agent browser install-host)',
  });
}

async function waitConnection() {
  for (let waited = 0; !connected && port && waited < 1500; waited += 100) {
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  return connected;
}

function send(message) {
  if (!port) return;
  try {
    port.postMessage(message);
  } catch (error) {
    // Disconnected; handled by onDisconnect.
  }
}

function emitEvent(name, fields) {
  if (connected) send({ type: 'event', event: name, ...fields });
}

async function received(message) {
  if (message.type === 'bridge') {
    setConnected(message.connected === true);
    return;
  }
  if (message.id === undefined) return;
  try {
    const result = await handle(message.method, message.params ?? {});
    send({ id: message.id, result: result ?? null });
  } catch (error) {
    send({ id: message.id, error: String(error?.message ?? error) });
  }
}

async function handle(method, params) {
  switch (method) {
    case 'tabs.list':
      return (await sharedTabs()).map(describe);
    case 'tabs.create':
      return describe(await createTab(params.url, params.active !== false));
    case 'tabs.close':
      await sharedTab(params.tabId);
      await closeTabs(params.tabId);
      return null;
    case 'tabs.activate': {
      const tab = await sharedTab(params.tabId);
      await chrome.tabs.update(tab.id, { active: true });
      await chrome.windows.update(tab.windowId, { focused: true });
      return null;
    }
    case 'cdp': {
      await sharedTab(params.tabId);
      await attach(params.tabId);
      const target = params.sessionId
        ? { tabId: params.tabId, sessionId: params.sessionId }
        : { tabId: params.tabId };
      return await chrome.debugger.sendCommand(target, params.method, params.params ?? {});
    }
    case 'configure':
      config = { ...DEFAULTS, ...(params ?? {}) };
      return config;
    case 'detach':
      await detach(params.tabId);
      return null;
    default:
      throw new Error(`Unknown method ${method}`);
  }
}

function describe(tab) {
  return {
    tabId: tab.id,
    windowId: tab.windowId,
    title: tab.title ?? '',
    url: tab.url ?? tab.pendingUrl ?? '',
    active: tab.active,
    loading: tab.status === 'loading',
  };
}

async function closeTabs(tabIds) {
  const ids = (Array.isArray(tabIds) ? tabIds : [tabIds]).filter((id) => typeof id === 'number');
  if (!ids.length) return;
  for (const id of ids) {
    closing.add(id);
    await detach(id);
  }
  try {
    await chrome.tabs.ungroup(ids).catch(() => {});
    await chrome.tabs.remove(ids);
  } finally {
    setTimeout(() => {
      for (const id of ids) closing.delete(id);
    }, 0);
  }
}

async function groups() {
  try {
    return await chrome.tabGroups.query({ title: GROUP });
  } catch (error) {
    if (/No current window/i.test(String(error?.message))) return [];
    throw error;
  }
}

async function consolidatedGroups() {
  const all = await groups();
  if (all.length <= 1) return all;
  const byWindow = new Map();
  const kept = [];
  for (const group of all) {
    const primary = byWindow.get(group.windowId);
    if (!primary) {
      byWindow.set(group.windowId, group);
      kept.push(group);
      continue;
    }
    try {
      const tabs = await chrome.tabs.query({ groupId: group.id });
      const ids = tabs.map((t) => t.id).filter((id) => id !== undefined);
      if (ids.length) {
        await chrome.tabs.group({ tabIds: ids, groupId: primary.id });
      }
    } catch (error) {
      // Closed meanwhile.
    }
  }
  return kept;
}

async function sharedTabs() {
  const tabs = [];
  for (const group of await groups()) {
    tabs.push(...(await chrome.tabs.query({ groupId: group.id })));
  }
  return tabs;
}

async function isShared(tab) {
  if (!tab || tab.groupId === undefined || tab.groupId < 0) return false;
  try {
    return (await chrome.tabGroups.get(tab.groupId)).title === GROUP;
  } catch (error) {
    return false;
  }
}

async function sharedTab(tabId) {
  const tab = await chrome.tabs.get(tabId);
  if (!(await isShared(tab))) {
    throw new Error(`Tab ${tabId} is not shared with RemKit (move it into the "RemKit" tab group or click the toolbar icon).`);
  }
  return tab;
}

async function createTab(url, active) {
  const [group] = await withGroupLock(consolidatedGroups);
  let windowId = group?.windowId;
  if (windowId === undefined) {
    try {
      windowId = (await chrome.windows.getLastFocused({ windowTypes: ['normal'] })).id;
    } catch (error) {
      windowId = undefined;
    }
  }
  let tab;
  if (windowId === undefined) {
    const win = await chrome.windows.create({ url: url || 'about:blank', focused: active });
    tab = win.tabs[0];
  } else {
    tab = await chrome.tabs.create({ url: url || 'about:blank', windowId, active });
  }
  await share(tab);
  return chrome.tabs.get(tab.id);
}

function share(tab) {
  return withGroupLock(async () => {
    const fresh = await chrome.tabs.get(tab.id);
    const openGroups = await consolidatedGroups();
    const group = openGroups.find((g) => g.windowId === fresh.windowId);
    if (group) {
      if (fresh.groupId !== group.id) {
        await chrome.tabs.group({ tabIds: fresh.id, groupId: group.id });
      }
      return;
    }
    const groupId = await chrome.tabs.group({
      tabIds: fresh.id,
      createProperties: { windowId: fresh.windowId },
    });
    await chrome.tabGroups.update(groupId, { title: GROUP, color: 'blue' });
  });
}

// Toolbar click toggles sharing the active tab with RemKit.
chrome.action.onClicked.addListener(async (tab) => {
  connect();
  if (!(await waitConnection())) return;
  if (await isShared(tab)) {
    await chrome.tabs.ungroup(tab.id);
    await detach(tab.id);
  } else {
    await share(tab);
  }
});

// Auto-share child tabs/popups opened from a shared tab.
chrome.tabs.onCreated.addListener(async (tab) => {
  if (!config.followOpeners || tab.openerTabId === undefined) return;
  try {
    const opener = await chrome.tabs.get(tab.openerTabId);
    if (!(await isShared(opener))) return;
    await share(tab);
    emitEvent('tab', { tab: describe(await chrome.tabs.get(tab.id)) });
  } catch (error) {
    // Ignore closed or popup windows without group support.
  }
});

async function attach(tabId) {
  if (attached.has(tabId)) return;
  try {
    await chrome.debugger.attach({ tabId }, PROTOCOL);
  } catch (error) {
    if (!/already attached/i.test(String(error?.message))) throw error;
  }
  attached.add(tabId);
}

async function detach(tabId) {
  if (!attached.delete(tabId)) return;
  try {
    await chrome.debugger.detach({ tabId });
  } catch (error) {
    // Already detached.
  }
}

chrome.debugger.onEvent.addListener((source, method, params) => {
  if (source.tabId === undefined) return;
  emitEvent('cdp', {
    tabId: source.tabId,
    ...(source.sessionId ? { sessionId: source.sessionId } : {}),
    method,
    params: params ?? {},
  });
});

chrome.debugger.onDetach.addListener((source, reason) => {
  if (source.tabId === undefined) return;
  attached.delete(source.tabId);
  emitEvent('detached', { tabId: source.tabId, reason });
});

chrome.tabs.onUpdated.addListener(async (tabId, change, tab) => {
  if (closing.has(tabId)) return;
  if (!('url' in change || 'title' in change || 'status' in change || 'groupId' in change)) return;
  if ('groupId' in change && !(await isShared(tab))) {
    await detach(tabId);
    emitEvent('unshared', { tabId });
    return;
  }
  if (await isShared(tab)) emitEvent('tab', { tab: describe(tab) });
});

chrome.tabs.onRemoved.addListener((tabId) => {
  closing.delete(tabId);
  attached.delete(tabId);
  emitEvent('closed', { tabId });
});

chrome.action.setBadgeText({ text: '!' });
chrome.action.setBadgeBackgroundColor({ color: '#c0392b' });
chrome.runtime.onStartup.addListener(connect);
chrome.runtime.onInstalled.addListener(connect);
chrome.alarms.create('connect', { periodInMinutes: 1 });
chrome.alarms.onAlarm.addListener(connect);
connect();
