import {setLED} from '../display.js';
import {button, element, errorBlock} from '../prompts.js';
import {callout, checklist, clock, connectForm, heading, recheck, section} from './connect.js';

// Software on the clock: installs to the clock's internal storage over
// Wi-Fi, independent of the USB drive. The connection is the one shared with
// Connect and Maintenance (connect.js clock).
const S = {toolbox: null, checkedAddr: '', error: null, result: null};
let mount = null;

export function renderClockSoftware(root, _route, ui) {
  mount = {root, ui};
  draw();
  // Checking is read-only, so a connected clock is checked on arrival.
  if (usable() && !S.toolbox && !S.error) checkToolbox();
}

function draw() {
  const {root, ui} = mount;
  const st = clock.status;
  if (S.checkedAddr !== clock.addr || !st) {
    S.toolbox = S.result = null;
    S.checkedAddr = clock.addr;
  }
  setLED({icon: 'chip', iconColor: 'cyan', text: 'SOFTWARE', sub: 'CLOCK', color: 'cyan', progress: null});
  ui.setStatus(st ? 'Connected. Choose what to add to the clock.' : 'Connect to the clock to add software to it.');
  const nodes = [heading('Manage', 'Software on the clock', 'Installs to the clock’s internal storage over Wi-Fi. Works without the USB drive.')];
  nodes.push(section('WHAT THIS DOES', element('p', 'Adds optional software to the clock itself, so it is there whether or not the USB drive is plugged in. The USB drive keeps its own copy of anything you chose in Choose USB apps. Each card says exactly what it writes and asks you to confirm first.', 'prose')));
  nodes.push(section('BEFORE YOU START', checklist([
    'The clock runs its stock firmware with the USB drive unplugged, on its power supply.',
    'This computer is on the same Wi-Fi network as the clock.'
  ])));
  if (!st) {
    const card = element('div', null, 'card');
    card.append(element('p', 'Connect to the clock first.'), connectForm(ui, () => { draw(); checkToolbox(); }));
    nodes.push(card);
  } else if (st.softboot) {
    nodes.push(callout('danger', 'STARTED FROM USB', 'The clock is running the USB system. Unplug the drive and restart it into stock firmware before adding software to its internal storage.'));
  }
  const grid = element('div', null, 'grid2');
  grid.append(toolboxCard(ui), atomicstackCard());
  nodes.push(grid);
  nodes.push(section('WHAT HAPPENS NEXT', element('p', 'The command-line tools are ready as soon as the install finishes: log in to the clock and run nshbox followed by a tool name. Nothing restarts. Atomicstack on internal storage restarts the clock into the new interface.', 'prose')));
  root.replaceChildren(...nodes);
}

function usable() {
  return Boolean(clock.status && !clock.status.softboot);
}

function stateLine() {
  const t = S.toolbox;
  const line = element('p');
  if (!t) {
    line.append(element('span', 'NOT CHECKED', 'badge mute'));
    return line;
  }
  if (t.installed) line.append(element('span', 'INSTALLED', 'badge ok'), document.createTextNode(' nshbox ' + t.tag + ' at '), element('span', t.path, 'mono'));
  else if (t.kind === 'missing') line.append(element('span', 'NOT INSTALLED', 'badge mute'));
  else if (t.kind === 'file') line.append(element('span', 'OTHER VERSION', 'badge info'), document.createTextNode(' A different nshbox file is at '), element('span', t.path, 'mono'), document.createTextNode('. Install replaces it with ' + t.tag + '.'));
  else line.append(element('span', 'LEFT ALONE', 'badge danger'), document.createTextNode(' ' + t.path + ' is a ' + (t.kind === 'link' ? 'link' : 'non-file') + ' this app does not change.'));
  return line;
}

function toolboxCard(ui) {
  const node = element('article', null, 'card');
  const output = element('div', null, 'stack');
  output.setAttribute('aria-live', 'polite');
  const t = S.toolbox;
  const check = button('Check', () => checkToolbox());
  const install = button(t?.kind === 'file' && !t.installed ? 'Replace with ' + t.tag : 'Install', () => change(ui, 'device.toolboxInstall'), 'primary');
  const remove = button('Remove', () => change(ui, 'device.toolboxRemove'));
  check.disabled = !usable();
  install.disabled = !usable() || Boolean(t && (t.installed || t.kind === 'link' || t.kind === 'other'));
  remove.disabled = !usable() || !t?.installed;
  remove.hidden = !t?.installed;
  install.hidden = Boolean(t?.installed);
  if (S.result) output.append(callout('tip', 'DONE', S.result));
  if (S.error) output.append(errorBlock(S.error, S.error.code === 'declined' ? 'CANCELLED' : 'NOT CHANGED'));
  const foot = element('div', null, 'foot');
  foot.append(install, remove, check, element('span', 'Needs the clock', 'badge mute'));
  node.append(element('h3', 'Command-line tools (nshbox)'),
    element('p', 'One file that bundles common command-line tools, written to /data/bin/nshbox. Run a tool as nshbox <tool>. No command links are created and existing BusyBox links are never replaced. The clock does not need it to start.', 'muted'),
    stateLine(), foot, output);
  return node;
}

async function checkToolbox() {
  const {ui} = mount;
  if (!usable()) return;
  S.error = null;
  try {
    S.toolbox = await ui.run('device.toolboxStatus', {addr: clock.addr});
    S.checkedAddr = clock.addr;
  } catch (error) {
    S.error = error;
    if (error.code === 'unreachable') await recheck(ui, () => {});
  }
  draw();
}

async function change(ui, action) {
  S.error = S.result = null;
  draw();
  // The server asks for confirmation first; from the write on the step
  // cannot be cancelled, so Cancel hides and closing the window asks first.
  try {
    const res = await ui.run(action, {addr: clock.addr}, {onProgress: ev => {
      if (ev.Step === 'toolbox' && ev.Level === 'warning') {
        ui.lockCancel(true);
        ui.guard(true);
      }
      setLED({icon: 'chip', iconColor: 'cyan', text: 'NSHBOX', color: 'cyan', progress: null});
    }});
    S.toolbox = res.state;
    const installed = action === 'device.toolboxInstall';
    S.result = installed
      ? (res.changed ? 'nshbox ' + res.state.tag + ' is installed at ' + res.state.path + '.' : 'nshbox ' + res.state.tag + ' was already installed. Nothing changed.')
      : (res.changed ? 'nshbox was removed from the clock.' : 'nshbox was not installed. Nothing changed.');
  } catch (error) {
    S.error = error;
  }
  draw();
}

function atomicstackCard() {
  const node = element('article', null, 'card');
  const open = element('a', 'Open Atomicstack on internal storage', 'btn ghost');
  open.href = '#res';
  const foot = element('div', null, 'foot');
  foot.append(open, element('span', 'EXPERIMENTAL', 'badge danger'));
  node.append(element('h3', 'Atomicstack panel interface (experimental)'),
    element('p', 'Replaces the clock’s own interface with Atomicstack, so the clock runs it without the USB drive. The app builds the image from this clock’s own backup and the reviewed Atomicstack release; no other tools are needed. The next screen explains the risks and asks you to confirm twice; going back needs that backup.', 'muted'),
    foot);
  return node;
}
