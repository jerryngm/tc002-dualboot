import {setLED} from '../display.js';
import {button, element, errorBlock, toast} from '../prompts.js';
import {callout, checklist, clock, connectForm, heading, moveClock, newAddressField, section} from './connect.js';

const MAX = 8 * 1024 * 1024;
const S = {ack: false, mode: 'install', files: {}, result: null, error: null,
  // In-app build: the backup list for one device, the built image, and the
  // "Use your own image file" toggle.
  backups: null, backupsFor: null, backupsError: null, built: null, building: false, buildError: null, ownFiles: false};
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
    'The clock stops its interface and Wi-Fi, writes on its own and restarts. Keep it powered until it is back.',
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
  input.onchange = () => { S.mode = value; S.result = S.error = null; S.files = {}; S.built = null; draw(); };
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
      // A chosen Atomicstack file replaces the built image on the clock side.
      if (kind === 'atomicstack') S.built = null;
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

function when(iso) {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) || d.getFullYear() < 2000 ? '' : d.toLocaleString();
}

function mib(bytes) {
  return (bytes / (1024 * 1024)).toFixed(1) + ' MiB';
}

// loadBackups asks for this clock's newest verified backup once per device.
async function loadBackups(ui) {
  const device = clock.status?.device_id;
  if (!device || S.backupsFor === device) return;
  S.backupsFor = device;
  S.backups = S.backupsError = null;
  try {
    S.backups = await ui.run('res.backups', {deviceId: device});
  } catch (error) {
    S.backupsError = error;
  }
  draw();
}

// backupsFailed shows a failed lookup with a retry.
function backupsFailed() {
  const retry = button('Try again', () => { S.backupsFor = null; draw(); });
  return [errorBlock(S.backupsError, 'BACKUPS UNAVAILABLE'), retry];
}

function backupSummary(b) {
  const parts = [element('p', b.name, 'mono')];
  const badge = element('p');
  badge.append(element('span', b.verified ? 'VERIFIED BACKUP' : 'NOT VERIFIED', b.verified ? 'badge ok' : 'badge warn'));
  parts.push(badge);
  const saved = when(b.time);
  if (saved) parts.push(element('p', 'Saved ' + saved, 'muted'));
  parts.push(element('p', 'SHA-256 ' + b.sha256, 'muted mono'));
  return parts;
}

function skippedList(skipped) {
  if (!skipped?.length) return [];
  const box = element('details');
  const list = element('ul');
  for (const s of skipped) list.append(element('li', s.name + ': ' + s.reason));
  box.append(element('summary', skipped.length + ' newer backup(s) not usable'), list);
  return [box];
}

// buildCard is the primary install path: build from this clock's newest
// verified backup and the reviewed Atomicstack release, all in this app.
function buildCard(ui) {
  const node = element('div', null, 'card');
  node.append(element('h3', 'Build from this clock’s backup and the pinned Atomicstack release'));
  if (!clock.status) {
    node.append(element('p', 'Connect to the clock first: the app picks the backup made from this clock.', 'muted'));
    return node;
  }
  loadBackups(ui);
  if (S.backupsError) {
    node.append(...backupsFailed());
    return node;
  }
  if (!S.backups) {
    node.append(element('p', 'Looking for this clock’s backups…', 'muted'));
    return node;
  }
  const b = S.backups.chosen;
  const rt = S.backups.runtime;
  node.append(element('p', 'Atomicstack ' + rt.tag + ' (' + rt.assetName + ', ' + mib(rt.size) + '), downloaded from its reviewed release and checked against the pinned SHA-256.', 'muted'));
  if (!b) {
    node.append(callout('warning', 'NO BACKUP OF THIS CLOCK', 'No verified backup with mtd3-res.bin was found for this clock in ' + S.backups.directory + '. Make a backup on the Install page first.'),
      ...skippedList(S.backups.skipped));
    return node;
  }
  node.append(...backupSummary(b), ...skippedList(S.backups.skipped));
  const actions = element('div', null, 'actions');
  const go = button(S.built ? 'Build again' : 'Build image', () => build(ui, b), S.built ? 'ghost' : 'primary');
  go.disabled = S.building;
  actions.append(go);
  node.append(actions);
  if (S.building) node.append(element('p', 'Building… this takes a few seconds.', 'muted'));
  if (S.buildError) node.append(errorBlock(S.buildError, 'BUILD FAILED'));
  if (S.built) {
    const done = element('div', null, 'stack');
    const badge = element('p');
    badge.append(element('span', 'ATOMICSTACK IMAGE BUILT', 'badge ok'));
    done.append(badge,
      element('p', 'SquashFS ' + mib(S.built.squashfsSize) + ' of the 8 MiB res partition', 'muted'),
      element('p', 'SHA-256 ' + S.built.image.sha256, 'muted mono'));
    node.append(done);
  }
  return node;
}

async function build(ui, backup) {
  S.building = true;
  S.built = S.buildError = null;
  delete S.files.atomicstack;
  draw();
  try {
    const r = await ui.run('res.build', {backup: backup.name, sha256: backup.sha256}, {onProgress: () => {
      setLED({icon: 'flask', iconColor: 'red', text: 'BUILD', sub: 'RES', color: 'red', progress: null});
    }});
    S.built = r;
    S.files.stock = {...r.stock, name: backup.name + '/mtd3-res.bin'};
    S.files.atomicstack = {...r.image, name: 'Built in this app'};
  } catch (error) {
    S.buildError = error;
  }
  S.building = false;
  draw();
}

// restoreBackupCard offers this clock's newest verified backup for a restore.
function restoreBackupCard(ui) {
  const node = element('div', null, 'card');
  node.append(element('h3', 'This clock’s newest backup'));
  if (!clock.status) {
    node.append(element('p', 'Connect to the clock first, or choose the backup file.', 'muted'));
    return node;
  }
  loadBackups(ui);
  const b = S.backups?.chosen;
  if (S.backupsError) node.append(...backupsFailed());
  else if (!S.backups) node.append(element('p', 'Looking for this clock’s backups…', 'muted'));
  else if (!b) node.append(element('p', 'No verified backup of this clock was found. Choose the mtd3-res.bin file instead.', 'muted'));
  else {
    node.append(...backupSummary(b));
    const actions = element('div', null, 'actions');
    const use = button(S.files.stock?.sha256 === b.sha256 ? 'Selected' : 'Use this backup', async () => {
      try {
        const v = await ui.run('res.stageBackup', {backup: b.name, sha256: b.sha256});
        S.files.stock = {...v, name: b.name + '/mtd3-res.bin'};
      } catch (error) {
        toast(error.message || 'Could not use this backup.');
      }
      draw();
    });
    use.disabled = S.files.stock?.sha256 === b.sha256;
    actions.append(use);
    node.append(actions);
  }
  return node;
}

function gated(ui) {
  const nodes = [section('BEFORE YOU START', checklist([
    'The clock runs its stock firmware with the USB drive unplugged, on its power supply.',
    'A verified backup of this clock made by this app (it holds mtd3-res.bin).',
    'For install: an internet connection to download the reviewed Atomicstack release.'
  ]))];
  const modes = element('div', null, 'opts');
  modes.setAttribute('role', 'radiogroup');
  modes.setAttribute('aria-label', 'What to do');
  modes.append(radio('install', 'Install Atomicstack', 'Builds the image from this clock’s backup, then writes it.'),
    radio('restore', 'Restore the stock interface', 'Needs this clock’s mtd3 backup only.'));
  nodes.push(modes);
  if (S.mode === 'install') {
    nodes.push(buildCard(ui));
    const own = element('details');
    own.open = S.ownFiles;
    own.ontoggle = () => { S.ownFiles = own.open; };
    const grid = element('div', null, 'grid2');
    grid.append(fileCard(ui, 'atomicstack', 'Atomicstack image', 'An image built from this clock’s backup, for example res-atomicstack.bin.'),
      fileCard(ui, 'stock', 'This clock’s backup', 'The original mtd3-res.bin saved from this clock.'));
    own.append(element('summary', 'Advanced: use your own image file'), grid);
    nodes.push(own);
  } else {
    const grid = element('div', null, 'grid2');
    grid.append(restoreBackupCard(ui), fileCard(ui, 'stock', 'Or choose the backup file', 'The original mtd3-res.bin saved from this clock.'));
    nodes.push(grid);
  }
  nodes.push(element('p', 'The image contains this clock’s own interface files: it is never shared or uploaded, and neither is the backup. The digest covers the full 8 MiB partition, including erased padding. Before writing a built image, the clock’s own kernel mounts it read-only as a check where memory allows.', 'muted'));

  if (!clock.status) {
    const card = element('div', null, 'card');
    card.append(element('p', 'Connect to the clock first.'), connectForm(ui, draw));
    nodes.push(card);
  }
  const actions = element('div', null, 'actions');
  const go = button(S.mode === 'install' ? 'Install Atomicstack' : 'Restore stock interface', () => write(ui, S.mode), 'danger');
  go.disabled = !clock.status || !ready() || S.building;
  actions.append(go);
  nodes.push(actions);
  if (S.result) nodes.push(resultCard());
  if (S.error && S.error.code !== 'res_restore_needed') nodes.push(...failure(ui));
  nodes.push(section('WHAT HAPPENS NEXT', element('p', 'The app checks the clock, has its kernel mount a built image read-only and copies the image to it. Then the clock works on its own: it stops the stock interface and its watchdog (its Wi-Fi goes off too), writes res, reads it back and restarts. The app waits for it to come back, then checks the clock’s write log and reads res again. The clock always restarts.', 'prose')));
  return nodes;
}

// PHASES maps engine progress steps to what the screen tells the user.
const PHASES = {
  res: ['1/4', 'Copying the image to the clock'],
  'res-wait': ['2–3/4', 'The clock is writing and will restart on its own. Its Wi-Fi is off until it is back.'],
  'res-verify': ['4/4', 'The clock is back: checking the write log and reading res again'],
};

async function write(ui, mode) {
  const args = {addr: clock.addr, mode, experimental: S.ack, stockSha256: S.files.stock?.sha256};
  if (mode === 'install') args.imageSha256 = S.files.atomicstack?.sha256;
  S.result = S.error = null;
  draw();
  ui.guard(true);
  const progress = element('div', null, 'stack');
  const phase = element('p', 'Checking the clock…');
  phase.setAttribute('aria-live', 'polite');
  const note = element('p', 'Cancel is unavailable while the write starts.', 'muted');
  progress.append(callout('danger', 'DO NOT UNPLUG', 'Do not close this window or unplug the clock.'), phase, note);
  mount.root.append(progress);
  let fallback = null;
  try {
    S.result = await ui.run('res.write', args, {onProgress: ev => {
      // Waiting for the restarted clock: offer the manual address field
      // until the engine finds the clock, possibly at a new address.
      if (ev.Step === 'reconnect' && !ev.Addr && !fallback) {
        fallback = newAddressField(ui);
        progress.append(fallback);
      } else if (ev.Step === 'reconnect' && ev.Addr) {
        fallback?.remove();
        phase.textContent = 'The clock is back at ' + ev.Addr.replace(/:5555$/, '') + '.';
      }
      // Starting the on-clock writer cannot be cancelled. Once it runs on its
      // own, Cancel only stops this app from waiting.
      if (ev.Step === 'res' && ev.Level === 'warning') ui.lockCancel(true);
      if (ev.Step === 'res-wait') {
        ui.lockCancel(false);
        note.textContent = 'Cancel only stops this app from waiting. It cannot stop the clock: keep it powered until it has restarted.';
      }
      const p = PHASES[ev.Step];
      if (p) phase.textContent = 'Step ' + p[0] + ': ' + p[1];
      setLED({icon: 'flask', iconColor: 'red', text: 'RES', sub: ev.Step === 'res-wait' || ev.Step === 'reconnect' ? 'WAIT' : null, color: 'red', progress: ev.Total > 0 ? ev.Current / ev.Total : null});
    }});
    S.result.mode = mode;
    if (S.result.newAddr) moveClock(S.result.newAddr);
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
  return box;
}

function failure(ui) {
  const error = S.error;
  if (error.code !== 'res_restore_needed') {
    const title = {declined: 'CANCELLED', cancelled: 'CANCELLED', res_unknown: 'CHECK THE CLOCK'}[error.code] || 'NOT WRITTEN';
    return [errorBlock(error, title)];
  }
  const actions = element('div', null, 'actions');
  const restore = button('Run Restore now', () => write(ui, 'restore'), 'danger');
  restore.disabled = !S.files.stock?.full;
  actions.append(restore);
  if (restore.disabled) toast('Choose this clock’s full mtd3-res.bin backup to restore.');
  return [actions, errorBlock(error, 'RESTORE NOW')];
}
