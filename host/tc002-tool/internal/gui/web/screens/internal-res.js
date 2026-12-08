import {setLED} from '../display.js';
import {button, element, errorBlock, toast} from '../prompts.js';
import {callout, checklist, clock, connectForm, heading, section} from './connect.js';

const MAX = 8 * 1024 * 1024;
const S = {ack: false, mode: 'install', files: {}, noReboot: false, result: null, error: null};
let mount = null;

export function renderInternalRes(root, _route, ui) {
  mount = {root, ui};
  draw();
}

function draw() {
  const {root, ui} = mount;
  setLED({icon: 'flask', iconColor: 'red', text: 'EXPER', sub: 'MTD3', color: 'red', progress: null});
  const nodes = [heading('Experimental', 'Atomicstack on internal storage', 'Installs Atomicstack in place of the stock interface on the clock itself, so it runs without the USB drive. You can restore the stock interface from this clock’s own backup.')];
  // A part-way write leads with the way back.
  if (S.error?.code === 'res_restore_needed') nodes.push(...failure(ui));
  const risks = element('ul');
  for (const text of [
    'This rewrites the clock’s internal res partition (mtd3).',
    'Going back to the Ulanzi interface needs the mtd3 backup from this clock. A backup from another clock will not work.',
    'If writing stops part-way, run Restore before anything else.',
    'The boot switcher and USB apps are not affected.'
  ]) risks.append(element('li', text));
  nodes.push(callout('danger', 'READ BEFORE CONTINUING', risks));
  const ack = element('label', null, 'switch');
  const box = element('input');
  box.type = 'checkbox';
  box.id = 'res-ack';
  box.checked = S.ack;
  box.onchange = () => { S.ack = box.checked; draw(); };
  ack.htmlFor = box.id;
  ack.append(box, document.createTextNode(' I understand this replaces my clock’s internal UI'));
  nodes.push(ack);
  if (S.ack) nodes.push(...gated(ui));
  root.replaceChildren(...nodes);
}

function radio(value, title, description) {
  const label = element('label', null, 'opt');
  const input = element('input');
  input.type = 'radio';
  input.name = 'res-mode';
  input.value = value;
  input.checked = S.mode === value;
  input.onchange = () => { S.mode = value; S.result = S.error = null; draw(); };
  label.append(input, element('span', title, 't'), element('span', description, 'd'));
  return label;
}

function readFile(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onerror = () => reject(new Error('Could not read the selected file.'));
    reader.onload = () => resolve(reader.result.split(',')[1]);
    reader.readAsDataURL(file);
  });
}

// fileCard picks a file and checks it on this computer with res.inspect.
function fileCard(ui, kind, title, hint) {
  const node = element('div', null, 'card');
  const input = element('input');
  input.type = 'file';
  input.id = 'res-file-' + kind;
  const label = element('label', 'Choose file');
  label.htmlFor = input.id;
  const field = element('div', null, 'field');
  field.append(label, input);
  const output = element('div', null, 'stack');
  output.setAttribute('aria-live', 'polite');
  const info = S.files[kind];
  if (info) output.append(...describe(kind, info));
  input.onchange = async () => {
    const file = input.files[0];
    delete S.files[kind];
    output.replaceChildren();
    if (!file) return draw();
    if (file.size === 0 || file.size > MAX) {
      output.replaceChildren(callout('warning', 'NOT A RES IMAGE', 'Choose a file of at most 8 MiB.'));
      return;
    }
    output.replaceChildren(element('p', 'Checking ' + file.name + '…', 'muted'));
    try {
      const checked = await ui.run('res.inspect', {image: await readFile(file), want: kind});
      S.files[kind] = {...checked, name: file.name};
      draw();
    } catch (error) {
      output.replaceChildren(errorBlock(error, 'CHECK FAILED'));
    }
  };
  node.append(element('h3', title), element('p', hint, 'muted'), field, output);
  return node;
}

function describe(kind, info) {
  const parts = [element('p', info.name, 'mono')];
  const badge = element('p');
  badge.append(element('span', kind === 'stock' ? 'STOCK RES' : 'ATOMICSTACK IMAGE', 'badge ok'));
  parts.push(badge, element('p', 'SHA-256 ' + info.sha256, 'muted mono'));
  if (kind === 'stock' && !info.full) {
    parts.push(callout('warning', 'NOT A FULL BACKUP', 'This file is not the full 8 MiB mtd3-res.bin. Restoring needs the complete backup of this clock.'));
  }
  return parts;
}

function ready() {
  const stock = S.files.stock;
  if (!stock || !stock.full) return false;
  return S.mode === 'restore' || Boolean(S.files.atomicstack);
}

function gated(ui) {
  const nodes = [section('BEFORE YOU START', checklist([
    'The clock runs its stock firmware with the USB drive unplugged, on its power supply.',
    'You have this clock’s own mtd3-res.bin backup.',
    'For install: the Atomicstack image built from that backup.'
  ]))];
  const modes = element('div', null, 'opts');
  modes.setAttribute('role', 'radiogroup');
  modes.setAttribute('aria-label', 'What to do');
  modes.append(radio('install', 'Install Atomicstack', 'Needs the Atomicstack image built from your backup and the backup itself.'),
    radio('restore', 'Restore the stock interface', 'Needs this clock’s mtd3 backup only.'));
  nodes.push(modes);
  const grid = element('div', null, 'grid2');
  if (S.mode === 'install') grid.append(fileCard(ui, 'atomicstack', 'Atomicstack image', 'Built from this clock’s backup, for example res-atomicstack.bin.'));
  grid.append(fileCard(ui, 'stock', 'This clock’s backup', 'The original mtd3-res.bin saved from this clock.'));
  nodes.push(grid, element('p', 'Build the Atomicstack image with platform/tc002-res/build-res-image.sh from your own backup. Never share it or the backup: they contain your clock’s own interface files. The digest covers the full 8 MiB partition, including erased padding.', 'muted'));

  const advanced = element('details');
  const inner = element('div', null, 'in');
  const toggle = element('label', null, 'switch');
  const noReboot = element('input');
  noReboot.type = 'checkbox';
  noReboot.id = 'res-no-reboot';
  noReboot.checked = S.noReboot;
  noReboot.onchange = () => { S.noReboot = noReboot.checked; };
  toggle.htmlFor = noReboot.id;
  toggle.append(noReboot, document.createTextNode(' No reboot'));
  inner.append(toggle, element('p', 'Leave the clock running after a verified write. The new interface starts on the next restart.', 'muted'));
  advanced.append(element('summary', 'Advanced'), inner);
  nodes.push(advanced);

  if (!clock.status) {
    const card = element('div', null, 'card');
    card.append(element('p', 'Connect to the clock first.'), connectForm(ui, draw));
    nodes.push(card);
  }
  const actions = element('div', null, 'actions');
  const go = button(S.mode === 'install' ? 'Install Atomicstack' : 'Restore stock interface', () => write(ui, S.mode), 'danger');
  go.disabled = !clock.status || !ready();
  actions.append(go);
  nodes.push(actions);
  if (S.result) nodes.push(resultCard());
  if (S.error && S.error.code !== 'res_restore_needed') nodes.push(...failure(ui));
  nodes.push(section('WHAT HAPPENS NEXT', element('p', 'The app checks the clock, stops the stock interface and its watchdog, writes res and reads it back. Then the clock restarts into the new interface.', 'prose')));
  return nodes;
}

async function write(ui, mode) {
  const args = {addr: clock.addr, mode, experimental: S.ack, stockSha256: S.files.stock?.sha256, noReboot: S.noReboot};
  if (mode === 'install') args.imageSha256 = S.files.atomicstack?.sha256;
  S.result = S.error = null;
  draw();
  ui.guard(true);
  const progress = element('div', null, 'stack');
  progress.append(callout('danger', 'DO NOT UNPLUG', 'Do not close this window or unplug the clock.'));
  mount.root.append(progress);
  try {
    S.result = await ui.run('res.write', args, {onProgress: ev => {
      // The write itself cannot be cancelled safely.
      if (ev.Step === 'res' && ev.Level === 'warning') ui.lockCancel(true);
      setLED({icon: 'flask', iconColor: 'red', text: 'RES', color: 'red', progress: ev.Total > 0 ? ev.Current / ev.Total : null});
    }});
    S.result.mode = mode;
  } catch (error) {
    S.error = error;
  }
  draw();
}

function resultCard() {
  const r = S.result;
  const text = r.kind === 'atomicstack'
    ? 'The internal interface now starts Atomicstack. Without the USB drive the clock starts Atomicstack. To go back, choose Restore the stock interface with this clock’s backup.'
    : 'The stock interface is restored.';
  const box = callout('tip', 'DONE', text, element('p', 'res SHA-256 ' + r.sha256, 'mono muted'));
  if (!r.rebooted) box.append(element('p', 'The clock was not restarted. The change applies on its next start.'));
  return box;
}

function failure(ui) {
  const error = S.error;
  if (error.code !== 'res_restore_needed') return [errorBlock(error, error.code === 'declined' ? 'CANCELLED' : 'NOT WRITTEN')];
  const actions = element('div', null, 'actions');
  const restore = button('Run Restore now', () => write(ui, 'restore'), 'danger');
  restore.disabled = !S.files.stock?.full;
  actions.append(restore);
  if (restore.disabled) toast('Choose this clock’s full mtd3-res.bin backup to restore.');
  return [actions, errorBlock(error, 'RESTORE NOW')];
}
