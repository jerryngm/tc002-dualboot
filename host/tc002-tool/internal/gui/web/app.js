import {setLED} from './display.js';
import {confirmAction, closePrompt, element, errorBlock, presentQuestion} from './prompts.js';
import {renderClockSoftware} from './screens/clock-software.js';
import {moveClock, renderConnect} from './screens/connect.js';
import {renderInstall} from './screens/install.js';
import {renderInternalRes} from './screens/internal-res.js';
import {renderJourney} from './screens/journeys.js';
import {renderMaintenance} from './screens/maintenance.js';
import {renderSetup, renderSetupDone} from './screens/setup.js';
import {renderWriter} from './screens/writer.js';

const view = document.getElementById('view');
const status = document.getElementById('status');
const progress = document.getElementById('progress');
const cancel = document.getElementById('cancel');
// The numbered entries follow the order required on a stock clock. Software
// on the clock sits under Manage next to Connect: it is a connected-clock
// task like Maintenance, but it also suits clocks without dual-boot, which
// Maintenance is not for.
const navigation = [
  ['Start', [['home', '·', 'Home']]],
  ['First-time setup', [['install', '1', 'Install dual-boot'], ['writer', '2', 'Prepare USB drive'], ['setup', '3', 'Choose USB apps']]],
  ['Manage', [['connect', '·', 'Connect to clock'], ['clock-software', '·', 'Software on the clock'], ['maintenance', '·', 'Maintenance']]],
  ['Experimental', [['res', '!', 'Internal Atomicstack']]],
  ['App', [['how', '?', 'How it works'], ['about', 'i', 'About & help']]]
];
const screens = {
  home: ['dualboot','amber','TC002','DUAL-BOOT SETUP','Ready','Choose what you want to do. Nothing is changed until you confirm a step.'],
  install: ['chip','amber','CHECK','STEP 1/6','Install · step 1 of 6','Check the clock before changing anything.'],
  writer: ['usb','amber','USB','DRIVE','Prepare USB drive','Start with an empty drive and a copy of the TC002 boot image.'],
  setup: ['usb','cyan','USB APPS','SETUP','Choose USB apps','Select a mounted TC002BOOT drive to begin.'],
  connect: ['wifi','cyan','CONNECT','WIFI','Connection','Connect to the clock over Wi-Fi.'],
  'clock-software': ['chip','cyan','SOFTWARE','CLOCK','Software on the clock','Installs to the clock’s internal storage over Wi-Fi. Works without the USB drive.'],
  maintenance: ['cog','amber','TOOLS','MAINT','Maintenance','Back up, update or recover a clock with dual-boot.'],
  res: ['flask','red','EXPER','MTD3','Experimental','Replaces the clock’s internal interface.'],
  how: ['info','cyan','HOW','IT WORKS','Guide','How dual-boot, the boot switcher and the RAM unlock work.'],
  about: ['info','cyan','ABOUT','HELP','About','Version, files and licences.']
};
const aliases = {drive:'writer',maintain:'maintenance',internal:'res',software:'clock-software'};
// Read-only lookups leave the panel showing the screen's own caption.
const lookups = new Set(['setup.volumes','drive.list','drive.image','device.backups','res.inspect','device.status','device.plan','device.toolboxStatus','device.openLocalNetwork','device.openAppManagement']);
const rail = document.getElementById('rail');
for (const [group, entries] of navigation) {
  const section = element('section');
  const list = element('ul');
  for (const [route, number, label] of entries) {
    const item = element('li');
    const link = element('a');
    link.href = '#' + route;
    const marker = element('span', number);
    marker.className = 'n';
    link.append(marker, document.createTextNode(label));
    item.append(link);
    list.append(item);
  }
  if (group === 'Manage') {
    const item = element('li');
    item.innerHTML = '<span class="soon" aria-disabled="true" title="Coming in a future update"><span class="n">·</span>USB cable<small>SOON</small></span>';
    list.append(item);
  }
  section.append(element('h3',group.toUpperCase()),list);
  rail.append(section);
}
let busy = false;
let pending;
let questionID;
let activeRoute;
let operationID;
let operationName;
let resumed = false;
let cancelLocked = false;
const source = new EventSource('/api/events');
const connected = new Promise(resolve => source.addEventListener('ready', resolve, {once:true}));

async function post(path, body) {
  const response = await fetch('/api/' + path, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(body)});
  if (!response.ok) throw new Error(await response.text() || response.statusText);
  return response;
}
function report(error) { status.textContent = error.message || String(error); }
function setBusy(value) {
  busy = value;
  cancel.hidden = !value || cancelLocked;
  if (!value) {
    progress.hidden = true;
    lockCancel(false);
    guard(false);
  }
}
// lockCancel hides Cancel while the clock's flash is being written.
function lockCancel(value) {
  cancelLocked = value;
  cancel.hidden = !busy || value;
}
function warnBeforeClosing(event) { event.preventDefault(); event.returnValue = ''; }
// guard asks the browser to confirm closing the window while a write runs.
function guard(value) {
  if (value) addEventListener('beforeunload', warnBeforeClosing);
  else removeEventListener('beforeunload', warnBeforeClosing);
}
async function cancelOperation() {
  if (cancelLocked) return;
  try { await post('cancel', {}); } catch (error) { report(error); }
}
cancel.onclick = cancelOperation;
// run starts an operation; hooks.onProgress receives its progress events.
function run(action, args = {}, hooks = {}) {
  if (pending || busy) return Promise.reject(new Error('Finish the current operation first.'));
  return new Promise((resolve,reject) => {
    const request = {resolve,reject, hooks, events:[]};
    pending = request;
    setBusy(true);
    connected.then(() => post('start',{action,args})).then(r => r.json()).then(({operationId}) => {
      request.id = operationId;
      const buffered = request.events.splice(0);
      for (const event of buffered) if (event.operationId === operationId) handleEvent(event);
    }).catch(error => {
      pending = null;
      setBusy(false);
      for (const event of request.events) handleEvent(event);
      reject(error);
    });
  });
}
function navigate(route) { location.hash = route; }
// suggestAddr offers the running operation an address where a restarted
// clock may be; the server validates it and the engine checks the clock.
const ui = {run,navigate,confirm:confirmAction,cancel:cancelOperation,lockCancel,guard,
  os: '',
  suggestAddr: addr => post('candidate', {addr}),
  setStatus: text => { status.textContent = text; }};
source.onmessage = ({data:raw}) => {
  const event = JSON.parse(raw);
  if (pending && !pending.id) { pending.events.push(event); return; }
  if (pending && pending.id !== event.operationId) return;
  handleEvent(event);
};
function failure(message, detail, code) {
  const error = new Error(message);
  if (detail) error.detail = detail;
  if (code) error.code = code;
  return error;
}
function handleEvent({type,data,operationId,detail,code}) {
  if (type === 'start') {
    operationID = operationId;
    operationName = data;
    setBusy(true);
    status.textContent = 'Operation in progress';
    return;
  }
  if (operationID && operationId && operationID !== operationId) return;
  if (type === 'progress') {
    status.textContent = data.Message || data.message || data.Step;
    const total = data.Total ?? data.total;
    const current = data.Current ?? data.current;
    progress.hidden = false;
    if (total > 0) { progress.max = total; progress.value = current; } else progress.removeAttribute('value');
    setLED({icon:'usb', text:data.Step || 'Setup', color:'cyan', progress:total > 0 ? current/total : null});
    // The clock came back at a new address: every screen follows it.
    if (data.Addr) moveClock(data.Addr);
    pending?.hooks?.onProgress?.(data);
  } else if (type === 'question' && questionID !== data.id) {
    questionID = data.id;
    presentQuestion(data, body => post('answer',body), cancelOperation, report).catch(report);
  } else if (type === 'answered' && questionID === data) {
    questionID = null;
    closePrompt({waiting:true});
  } else if (type === 'result' || type === 'error') {
    closePrompt();
    questionID = null;
    setBusy(false);
    const failed = type === 'error';
    const lookup = lookups.has(operationName) && !failed;
    status.textContent = failed ? data : lookup ? screens[activeRoute || 'home'][5] : 'Operation complete';
    if (!lookup) setLED({icon:failed?'warn':'check',text:failed?'Stopped':'Done',color:failed?'red':'green',progress:null});
    const current = pending;
    pending = null;
    if (current) {
      if (failed) current.reject(failure(data, detail, code)); else current.resolve(data);
    } else if (resumed) {
      resumed = false;
      if (!failed && operationName === 'setup.run' && Array.isArray(data)) {
        renderSetupDone(view, data, ui);
        return;
      }
      view.replaceChildren(element('h1', failed ? 'Operation stopped' : 'Operation complete'));
      if (failed) view.append(errorBlock(failure(data, detail, code)));
      if (operationName === 'setup.run') {
        const save = element('button', 'Save debug log');
        save.className = 'btn';
        save.onclick = async () => {
          try { status.textContent = 'Saved ' + await run('setup.log'); } catch (error) { report(error); }
        };
        view.append(save);
      }
      const back = element('button', 'Return to the screen');
      back.className = 'btn';
      back.onclick = route;
      view.append(back);
    }
  }
}
source.onerror = () => { status.textContent = 'Reconnecting to TC002 Dual-boot Setup…'; };
function renderAbout(section, about) {
  section.innerHTML = `<header><p class="eyebrow">App</p><h1>About &amp; help</h1></header>
    <dl class="kv"><dt>App version</dt><dd data-field="version"></dd>
    <dt>Built-in USB image</dt><dd data-field="usbImage"></dd>
    <dt>Backups</dt><dd class="mono" data-field="backupDir"></dd>
    <dt>Debug logs</dt><dd class="mono" data-field="debugLogDir"></dd>
    <dt>Fonts</dt><dd><a class="link" href="/LICENSE-fonts.txt" target="_blank" rel="noopener">Silkscreen</a>, <a class="link" href="/fonts/LICENSE-Plex.txt" target="_blank" rel="noopener">IBM Plex Sans</a> and <a class="link" href="/fonts/LICENSE-PlexMono.txt" target="_blank" rel="noopener">IBM Plex Mono</a>, SIL Open Font License</dd>
    <dt>Coming later</dt><dd>Connect by USB cable</dd></dl>
    <div class="actions"><label class="switch"><input type="checkbox" id="theme"> Light theme</label></div>`;
  for (const field of section.querySelectorAll('[data-field]')) field.textContent = about[field.dataset.field];
  const theme = section.querySelector('#theme');
  theme.checked = (document.documentElement.dataset.theme || (matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark')) === 'light';
  theme.onchange = () => { document.documentElement.dataset.theme = theme.checked ? 'light' : 'dark'; };
}
const renderers = {'clock-software':renderClockSoftware, connect:renderConnect, install:renderInstall, maintenance:renderMaintenance, res:renderInternalRes, setup:renderSetup, writer:renderWriter};
async function route() {
  let target = location.hash.slice(1);
  if (Object.hasOwn(aliases,target)) target = aliases[target];
  if (!Object.hasOwn(screens,target)) target = 'home';
  if (busy && activeRoute && activeRoute !== target) {
    history.replaceState(null,'','#'+activeRoute);
    return;
  }
  activeRoute = target;
  if (busy) {
    resumed = !pending;
    return;
  }
  document.querySelectorAll('nav a').forEach(a => {
    if (a.hash === '#'+target) a.setAttribute('aria-current','page'); else a.removeAttribute('aria-current');
  });
  const section = element('div');
  view.replaceChildren(section);
  const [icon, color, text, sub, caption, detail] = screens[target];
  setLED({icon, iconColor:color, color, text, sub, progress:null});
  document.getElementById('cap-eyebrow').textContent = caption;
  status.textContent = detail;
  try {
    if (['home','how'].includes(target)) {
      renderJourney(section,target);
    } else if (target === 'about') {
      const response = await fetch('/api/about');
      if (!response.ok) throw new Error('Could not load application information.');
      const about = await response.json();
      renderAbout(section,about);
    } else await renderers[target](section,target,ui);
  } catch (error) { report(error); }
}
connected.then(async () => {
  try {
    const r = await fetch('/api/about');
    if (r.ok) {
      const about = await r.json();
      ui.os = about.os || '';
      const el = document.getElementById('app-ver');
      if (el && about.version) el.textContent = about.version;
    }
  } catch {}
  addEventListener('hashchange',route);
  route();
});
const heartbeat = () => post('heartbeat',{}).catch(report);
heartbeat();
const heartbeatTimer = setInterval(heartbeat,5000);
addEventListener('pagehide', () => {
  clearInterval(heartbeatTimer);
  source.close();
  navigator.sendBeacon('/api/bye');
});
