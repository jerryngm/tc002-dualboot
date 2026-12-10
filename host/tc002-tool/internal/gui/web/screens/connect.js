import {setLED} from '../display.js';
import {button, element, errorBlock} from '../prompts.js';

// The clock this window talks to. Status is the last `status --json` result.
export const clock = {addr: '', status: null};

const chip = document.getElementById('conn');

function hostOf(addr) {
  return addr.replace(/:5555$/, '');
}

function updateChip() {
  if (!clock.status) {
    chip.className = 'chip off';
    chip.textContent = 'NOT CONNECTED';
    return;
  }
  chip.className = clock.status.softboot ? 'chip warn' : 'chip on';
  chip.textContent = hostOf(clock.addr) + ' · ' + String(clock.status.state).toUpperCase();
}

export function setClock(addr, status) {
  clock.addr = addr;
  clock.status = status;
  updateChip();
}

// moveClock records the address a restarted clock came back at (the
// engine found the same device_id there) and updates the title-bar chip.
export function moveClock(addr) {
  if (!addr || addr === clock.addr) return;
  clock.addr = addr;
  updateChip();
}

// newAddressField lets the user give the address of a restarted clock the
// running operation waits for. The app keeps searching by itself and uses
// the address only if the same clock answers there.
export function newAddressField(ui) {
  const form = element('form', null, 'stack');
  const field = element('div', null, 'field');
  const input = element('input');
  input.type = 'text';
  input.id = 'clock-new-ip';
  input.inputMode = 'decimal';
  input.autocomplete = 'off';
  input.spellcheck = false;
  input.placeholder = '192.168.1.50';
  const label = element('label', 'Can’t find the clock? Enter its new IP');
  label.htmlFor = input.id;
  field.append(label, input, element('span', 'A restart can give the clock a new address. The app also looks for it on this network by itself, and continues only where the same clock answers. Your router’s list of connected devices shows its address.', 'hint'));
  const send = element('button', 'Try this address', 'btn');
  send.type = 'submit';
  const actions = element('div', null, 'actions');
  actions.append(send);
  const note = element('p', '', 'muted');
  note.setAttribute('aria-live', 'polite');
  form.append(field, actions, note);
  form.onsubmit = async event => {
    event.preventDefault();
    const addr = input.value.trim();
    if (!/^[0-9A-Za-z.:[\]-]+$/.test(addr)) {
      note.textContent = 'Enter an IP address like 192.168.1.50.';
      input.focus();
      return;
    }
    send.disabled = true;
    try {
      await ui.suggestAddr(addr);
      note.textContent = 'Checking ' + addr + ' for the clock…';
      input.value = '';
    } catch (error) {
      note.textContent = error.message;
    } finally {
      send.disabled = false;
    }
  };
  return form;
}

export function forgetClock() {
  clock.status = null;
  updateChip();
}

const stateWords = {
  factory: 'Stock firmware, dual-boot not installed',
  installed: 'Dual-boot installed',
  'foreign-env': 'Boot settings changed by something other than this app',
  unknown: 'Not recognised'
};

export function section(label, ...content) {
  const node = element('section', null, 'section');
  node.append(element('span', label, 'label'), ...content);
  return node;
}

export function checklist(items) {
  const list = element('ul', null, 'checklist');
  for (const item of items) list.append(element('li', item));
  return list;
}

export function callout(level, tag, ...content) {
  const box = element('div', null, 'callout ' + level);
  box.append(element('span', tag, 'tag'), ...content.map(part => typeof part === 'string' ? element('p', part) : part));
  return box;
}

export function heading(eyebrow, title, lede) {
  const header = element('header');
  header.append(element('p', eyebrow, 'eyebrow'), element('h1', title));
  if (lede) header.append(element('p', lede, 'lede'));
  return header;
}

// macLocalNetworkNotice renders a macOS-only permission requirement card with
// direct buttons to System Settings -> Privacy & Security panes.
export function macLocalNetworkNotice(ui) {
  if (ui?.os !== 'darwin') return null;
  const note = element('p', '', 'muted');
  note.setAttribute('aria-live', 'polite');
  const actions = element('div', null, 'actions');
  actions.append(
    button('Open Local Network settings', async () => {
      try {
        await ui.run('device.openLocalNetwork', {});
        note.textContent = 'Opened System Settings → Privacy & Security → Local Network. Enable TC002 Dual-boot Setup (or toggle it off and back on after an update).';
      } catch (e) {
        note.textContent = e.message;
      }
    }),
    button('Open App Management settings', async () => {
      try {
        await ui.run('device.openAppManagement', {});
        note.textContent = 'Opened System Settings → Privacy & Security → App Management. Enable TC002 Dual-boot Setup if macOS blocked it.';
      } catch (e) {
        note.textContent = e.message;
      }
    })
  );
  return callout('info', 'MACOS PERMISSIONS REQUIRED',
    'macOS requires Local Network permission so this app can connect to your clock’s local Wi-Fi IP address (port 5555), and may also require App Management permission. Enable TC002 Dual-boot Setup in System Settings below (after updating to a new release, toggle it off and back on and delete older copies of the app).',
    actions, note);
}

// statusReadout shows a StatusResult in plain words.
export function statusReadout(st) {
  const card = element('div', null, 'card');
  const top = element('div', null, 'row spread');
  top.append(element('h3', 'Clock status'), element('span', String(st.state).toUpperCase(), 'badge ' + (st.state === 'installed' ? 'ok' : st.state === 'factory' ? 'info' : 'danger')));
  const list = element('dl', null, 'kv');
  const rows = [
    ['State', stateWords[st.state] || st.state],
    ['Hook version', st.hook_version ? String(st.hook_version) : '—'],
    ['Started from USB', st.softboot ? 'Yes' : 'No'],
    ['Extra RAM (stock mode)', st.ram_unlocked ? 'Unlocked' : 'No'],
    ['Device ID', st.device_id || '—', 'mono'],
    ['Kernel', st.uname_v || '—', 'mono']
  ];
  for (const [term, value, className] of rows) list.append(element('dt', term), element('dd', value, className));
  card.append(top, list);
  return card;
}

// eligibility explains whether the engine will change this clock, exactly
// as Install decides: never under softboot, only in factory or installed.
export function eligibility(st) {
  if (st.softboot) {
    return {ok:false, node:callout('danger', 'STARTED FROM USB', 'The clock is running the USB system. Unplug the USB drive, restart the clock so it starts its stock firmware, then check again. The app changes the clock only from its stock firmware.')};
  }
  if (st.state === 'factory') return {ok:true, node:callout('tip', 'GOOD TO GO', 'The clock is on stock firmware, so dual-boot can be installed.')};
  if (st.state === 'installed') return {ok:true, node:callout('info', 'ALREADY INSTALLED', 'Dual-boot is already installed. Installing again backs up the clock and rewrites the same boot settings. To update the boot helper or change extra RAM, use Maintenance.')};
  return {ok:false, node:callout('danger', 'NOT CHANGED BY THIS APP', 'The clock’s boot settings are in a state this app does not recognise (' + st.state + '). It will not write to this clock. If an earlier install failed, use Maintenance › Recovery with this clock’s backup.')};
}

// connectForm asks for the IP address and runs a status check.
export function connectForm(ui, onConnected) {
  const form = element('form', null, 'stack');
  const field = element('div', null, 'field');
  const input = element('input');
  input.type = 'text';
  input.id = 'clock-ip';
  input.inputMode = 'decimal';
  input.autocomplete = 'off';
  input.spellcheck = false;
  input.placeholder = '192.168.1.50';
  input.value = clock.addr ? hostOf(clock.addr) : '';
  const label = element('label', 'Clock IP address');
  label.htmlFor = input.id;
  field.append(label, input, element('span', 'The clock listens on port 5555 while it runs its stock firmware.', 'hint'));
  const help = element('details');
  const helpBody = element('div', null, 'in');
  helpBody.append(checklist([
    'Open your router’s list of connected devices and look for the clock (often named after Ulanzi or TC002).',
    'Or open the clock’s details in the Ulanzi app.',
    'Use the same network as this computer. A guest or isolated Wi-Fi network blocks the connection.'
  ]));
  help.append(element('summary', 'Where do I find the IP?'), helpBody);
  const check = element('button', 'Check clock', 'btn primary');
  check.type = 'submit';
  const actions = element('div', null, 'actions');
  actions.append(check);
  const output = element('div', null, 'stack');
  output.setAttribute('aria-live', 'polite');
  form.append(field, help, actions, output);
  form.onsubmit = async event => {
    event.preventDefault();
    const addr = input.value.trim();
    if (!/^[0-9A-Za-z.:[\]-]+$/.test(addr)) {
      output.replaceChildren(callout('warning', 'CHECK THE ADDRESS', 'Enter an IP address like 192.168.1.50.'));
      input.focus();
      return;
    }
    check.disabled = input.disabled = true;
    output.replaceChildren(element('p', 'Connecting to the clock…', 'muted'));
    setLED({icon:'wifi', iconColor:'cyan', text:'CONNECTING', color:'cyan', progress:null});
    try {
      const st = await ui.run('device.status', {addr});
      setClock(addr, st);
      output.replaceChildren();
      onConnected(st);
    } catch (error) {
      forgetClock();
      setLED({icon:'warn', iconColor:'red', text:'NO LINK', color:'red', progress:null});
      const errNodes = [errorBlock(error, 'COULD NOT CONNECT')];
      if (/Local Network/i.test(error?.message || '')) {
        const permActions = element('div', null, 'actions');
        const openNote = element('p', '', 'muted');
        openNote.setAttribute('aria-live', 'polite');
        permActions.append(
          button('Open Local Network settings', async () => {
            try {
              await ui.run('device.openLocalNetwork', {});
              openNote.textContent = 'Opened System Settings → Privacy & Security → Local Network. Toggle TC002 Dual-boot Setup off and back on, then quit and reopen the app (or try again).';
            } catch (e) {
              openNote.textContent = e.message;
            }
          }, 'primary'),
          button('Try again', () => form.requestSubmit())
        );
        errNodes.push(callout('info', 'MACOS LOCAL NETWORK PERMISSION',
          'macOS does not let apps re-show the Local Network popup automatically after an update. Open Local Network settings below, toggle TC002 Dual-boot Setup off and back on, and remove older copies of the app.',
          permActions, openNote));
      }
      output.replaceChildren(...errNodes);
    } finally {
      check.disabled = input.disabled = false;
    }
  };
  return form;
}

function usbCableCard() {
  const card = element('div', null, 'card disabled');
  card.setAttribute('aria-disabled', 'true');
  card.append(element('span', 'FUTURE UPDATE', 'badge mute'), element('h3', 'USB cable — coming in a future update'),
    element('p', 'Connecting the clock directly to this computer is not available yet.', 'muted'));
  return card;
}

export function renderConnect(root, _route, ui) {
  const draw = () => renderConnect(root, _route, ui);
  const st = clock.status;
  const nodes = [heading('Connection', 'Connect to your clock', 'On stock firmware the clock accepts setup connections over Wi-Fi on port 5555. Enter its IP address and the app checks what is installed. Checking changes nothing on the clock.')];
  nodes.push(section('BEFORE YOU START', checklist([
    'Unplug the USB drive and let the clock start its stock firmware.',
    'Connect the clock to Wi-Fi in the Ulanzi app.',
    'Keep this computer on the same network.'
  ])));
  if (st) {
    setLED({icon:'wifi', iconColor:'cyan', text:'LINK OK', sub:hostOf(clock.addr).split('.').slice(2).join('.'), color:'green', progress:null});
    ui.setStatus('Connected over Wi-Fi.');
    const actions = element('div', null, 'actions');
    actions.append(button('Check again', () => recheck(ui, draw)), button('Use a different clock', () => { forgetClock(); draw(); }));
    nodes.push(statusReadout(st), eligibility(st).node, actions);
    const next = element('div', null, 'actions');
    const link = element('a', st.state === 'installed' ? 'Open maintenance' : 'Continue to install', 'btn primary');
    link.href = st.state === 'installed' ? '#maintenance' : '#install';
    next.append(link);
    nodes.push(section('WHAT HAPPENS NEXT', element('p', st.state === 'installed' ? 'Back up the clock, update the boot helper or change extra RAM in Maintenance.' : 'Install dual-boot: the app previews the change, backs up the clock and then writes its boot settings.', 'prose'), next));
  } else {
    const macNote = macLocalNetworkNotice(ui);
    if (macNote) nodes.push(macNote);
    nodes.push(connectForm(ui, draw));
  }
  nodes.push(callout('warning', 'ALREADY RUNNING AWTRIX NG?', 'AWTRIX NG closes port 5555 when it starts, so this app cannot reach it over Wi-Fi. Start the clock in stock mode first.'), usbCableCard());
  root.replaceChildren(...nodes);
}

// recheck refreshes the status of the connected clock.
export async function recheck(ui, then) {
  try {
    setClock(clock.addr, await ui.run('device.status', {addr: clock.addr}));
  } catch (error) {
    forgetClock();
    ui.setStatus(error.message);
  }
  then();
}
