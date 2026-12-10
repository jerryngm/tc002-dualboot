import {setLED} from '../display.js';
import {button, element, errorBlock, toast} from '../prompts.js';
import {callout, checklist, clock, connectForm, eligibility, forgetClock, heading, macLocalNetworkNotice, moveClock, newAddressField, recheck, section, setClock, statusReadout} from './connect.js';
import {ram, switcher} from './journeys.js';

const STEPS = ['Check', 'Preview', 'Back up', 'Install', 'Restart', 'Verify'];
const LEDS = [['CHECK', 'chip', 'amber'], ['PREVIEW', 'chip', 'amber'], ['BACKUP', 'chip', 'amber'], ['WRITING', 'warn', 'red'], ['RESTART', 'clock', 'cyan'], ['DONE', 'check', 'green']];
const CAPTIONS = ['Check the clock before changing anything.', 'Review the changes. Nothing is written yet.', 'Backing up all six flash partitions.', 'Writing the dual-boot hook.', 'Waiting for the clock to restart.', 'Dual-boot is installed.'];
const METER = ['', '', 'Backing up mtd0–mtd5', 'Writing boot settings', 'Waiting for the clock (up to 90 s)', 'Verified'];
// Engine progress steps mapped to the stepper.
const STEP_OF = {backup: 2, stage1: 3, install: 3, switcher: 3, recovery: 3, verify: 4};

const S = {step: 0, unlockRAM: false, plan: null, planError: null, log: [], result: null, error: null, running: false, waiting: false};
let mount = null;

export function renderInstall(root, _route, ui) {
  mount = {root, ui};
  draw();
}

function draw() {
  if (!mount) return;
  const {root, ui} = mount;
  const st = S.step;
  document.getElementById('cap-eyebrow').textContent = `Install · step ${st + 1} of 6`;
  ui.setStatus(S.error ? S.error.message : CAPTIONS[st]);
  if (!S.running) {
    const [text, icon, color] = S.error ? ['STOPPED', 'warn', 'red'] : LEDS[st];
    setLED({icon, iconColor: color, text, sub: 'STEP ' + (st + 1) + '/6', color, progress: null});
  }
  const nodes = [heading('Step 1 of first-time setup', 'Install dual-boot', 'Dual-boot lets the clock start either its stock firmware or the system on a USB drive. This step changes the clock; everything it touches is backed up first.'), stepper()];
  if (S.error) nodes.push(...failed(ui));
  else if (st === 0) nodes.push(...check(ui));
  else if (st === 1) nodes.push(...preview(ui));
  else if (st < 5) nodes.push(...running(ui));
  else nodes.push(...done(ui));
  root.replaceChildren(...nodes);
}

function stepper() {
  const list = element('ol', null, 'stepper');
  list.setAttribute('aria-label', 'Installation steps');
  STEPS.forEach((name, index) => {
    const item = element('li');
    if (index < S.step || S.step === 5) item.className = 'done';
    else if (index === S.step) {
      item.className = S.error ? 'failed' : 'now';
      item.setAttribute('aria-current', 'step');
    }
    item.append(element('b', String(index + 1)), document.createTextNode(name));
    list.append(item);
  });
  return list;
}

function beforeYouStart() {
  return section('BEFORE YOU START', checklist([
    'The clock runs its stock firmware with the USB drive unplugged.',
    'The clock stays on its power supply for the whole install, a few minutes.',
    'This computer stays awake and on the same Wi-Fi network.'
  ]));
}

function check(ui) {
  const st = clock.status;
  if (!st) {
    const parts = [beforeYouStart()];
    const macNote = macLocalNetworkNotice(ui);
    if (macNote) parts.push(macNote);
    parts.push(element('p', 'First, connect to the clock so the app can check its state.', 'prose'), connectForm(ui, draw));
    return parts;
  }
  const verdict = eligibility(st);
  const actions = element('div', null, 'actions');
  if (verdict.ok) {
    actions.append(button('Preview changes', () => { S.step = 1; S.plan = null; S.planError = null; draw(); }, 'primary'));
  }
  actions.append(button('Check again', () => recheck(ui, draw)), button('Use a different clock', () => { forgetClock(); draw(); }));
  return [beforeYouStart(), statusReadout(st), verdict.node, actions];
}

function facts(entries) {
  const list = element('dl', null, 'kv');
  for (const [term, value, className] of entries) list.append(element('dt', term), value instanceof Node ? wrap('dd', value) : element('dd', value, className));
  return list;
}

function wrap(tag, ...children) {
  const node = element(tag);
  node.append(...children);
  return node;
}

const onOff = value => value ? 'On' : 'Off';

function changeCard(plan) {
  const card = element('div', null, 'card');
  const safety = element('span', plan.uboot_tail_invariant ? 'PASSES' : 'FAILS', 'badge ' + (plan.uboot_tail_invariant ? 'ok' : 'danger'));
  const safetyText = wrap('span', safety, document.createTextNode(plan.uboot_tail_invariant ? ' U-Boot code is untouched' : ' The change would touch U-Boot code; the app will not write it'));
  card.append(element('h3', 'What will change'), facts([
    ['Action', plan.action === 'install' ? 'Install the dual-boot hook' : plan.action],
    ['Written', 'Boot settings (mtd0 block 4) and the boot helper in /data/tc002/'],
    ['Extra RAM', onOff(plan.ram_unlocked_current) + ' → ' + onOff(plan.ram_unlocked_target)],
    ['Safety check', safetyText],
    ['Expected SHA-256', plan.expected_mtd0_sha256, 'mono']
  ]));
  const more = element('details');
  const inner = element('div', null, 'in');
  inner.append(facts([['Before', plan.bootargs_before, 'mono'], ['After', plan.bootargs_after, 'mono']]));
  more.append(element('summary', 'Boot settings before and after'), inner);
  card.append(more);
  return card;
}

function preview(ui) {
  const changes = element('div', null, 'stack');
  const order = element('div', null, 'card');
  const steps = element('ol');
  for (const text of ['Back up all six flash partitions to this computer and verify them', 'Copy the boot helper to the clock and check it', 'Rewrite the boot settings (about one second)', 'Restart the clock and confirm dual-boot works']) steps.append(element('li', text));
  order.append(element('h3', 'What happens, in order'), steps);
  const grid = element('div', null, 'grid2');
  grid.append(changes, order);

  const start = button('Start install', () => startInstall(ui, form), 'primary');
  start.disabled = true;
  async function loadPlan() {
    start.disabled = true;
    changes.replaceChildren(element('p', 'Reading the plan from the clock. Nothing is written.', 'muted'));
    try {
      S.plan = await ui.run('device.plan', {addr: clock.addr, unlockRAM: S.unlockRAM});
      S.planError = null;
      changes.replaceChildren(changeCard(S.plan));
      start.disabled = !S.plan.uboot_tail_invariant;
    } catch (error) {
      S.plan = null;
      S.planError = error;
      changes.replaceChildren(errorBlock(error, 'COULD NOT READ THE PLAN'), button('Try again', loadPlan));
    }
  }

  const ramCard = element('div', null, 'card');
  const toggle = element('label', null, 'switch');
  const ramBox = element('input');
  ramBox.type = 'checkbox';
  ramBox.id = 'ram';
  ramBox.checked = S.unlockRAM;
  ramBox.onchange = () => { S.unlockRAM = ramBox.checked; loadPlan(); };
  toggle.htmlFor = ramBox.id;
  toggle.append(ramBox, document.createTextNode(' Also unlock 16 MB extra RAM in stock mode'));
  const ramMore = element('details');
  const ramInner = element('div', null, 'in');
  ramInner.innerHTML = ram();
  ramInner.append(callout('warning', 'TRADE-OFF', 'Ulanzi has not tested its firmware with the smaller buffer. If the stock app misbehaves, turn the unlock off in Maintenance.'));
  ramMore.append(element('summary', 'How does the RAM unlock work?'), ramInner);
  ramCard.append(toggle, element('p', 'The USB system always gets the extra 16 MB, without this option. Turn it on if you also want it while the clock runs its original firmware. Off is the tested default; you can change it later in Maintenance.', 'muted'), ramMore);

  const form = switcherForm(ui);
  const actions = element('div', null, 'actions');
  actions.append(start, button('Back', () => { S.step = 0; draw(); }));
  queueMicrotask(loadPlan);
  return [grid, ramCard, form.node,
    callout('warning', 'KEEP THE CLOCK POWERED', 'The install takes a few minutes. Do not close this window or unplug the clock until it says Done.'),
    actions,
    section('WHAT HAPPENS NEXT', element('p', 'Start install asks you to confirm the clock is powered. After the backup is verified, a second confirmation comes right before the boot settings are rewritten.', 'prose'))];
}

// switcherForm is the optional switcher password set during install.
function switcherForm(ui) {
  const node = element('details');
  const inner = element('div', null, 'in');
  const explainer = element('div');
  explainer.innerHTML = switcher();
  const volume = element('select');
  volume.id = 'swvol';
  volume.append(new Option('Plug in the TC002BOOT drive, then refresh', ''));
  const volumeLabel = element('label', 'Mounted TC002BOOT drive');
  volumeLabel.htmlFor = volume.id;
  const refresh = button('Refresh drives', async () => {
    refresh.disabled = true;
    try {
      const found = await ui.run('setup.volumes', {});
      volume.replaceChildren(new Option(found.length ? 'Do not set a password now' : 'No TC002BOOT drive found', ''));
      for (const {path, problem} of found) volume.add(new Option(problem ? path + ' (' + problem + ')' : path, path));
    } catch (error) {
      toast(error.message);
    } finally { refresh.disabled = false; }
  });
  const fieldOf = (id, text) => {
    const field = element('div', null, 'field');
    const input = element('input');
    input.type = 'password';
    input.id = id;
    input.autocomplete = 'new-password';
    const label = element('label', text);
    label.htmlFor = id;
    field.append(label, input);
    return [field, input];
  };
  const [pwField, password] = fieldOf('swpw', 'Password');
  const [repeatField, repeat] = fieldOf('swpw2', 'Repeat password');
  const volumeField = element('div', null, 'field');
  volumeField.append(volumeLabel, volume, refresh);
  inner.append(explainer, volumeField, pwField, repeatField, element('p', 'The password is written to the drive just before the boot settings change. It is never saved on this computer or in logs.', 'muted'));
  node.append(element('summary', 'What is the boot switcher? Set its password now (optional)'), inner);
  return {
    node,
    values() {
      if (!volume.value && !password.value && !repeat.value) return {};
      if (!volume.value) throw new Error('Select the TC002BOOT drive for the switcher password, or clear the password fields.');
      if (password.value !== repeat.value) throw new Error('The two switcher passwords differ.');
      return {switcherVolume: volume.value, password: password.value, repeat: repeat.value};
    },
    clear() { password.value = repeat.value = ''; }
  };
}

function stamp() { return new Date().toTimeString().slice(0, 8); }

function logLine({t, lvl, step, msg}) {
  const line = element('span');
  line.append(element('span', t, 'muted'), document.createTextNode('  '), element('span', lvl.toUpperCase(), 'lv ' + lvl), document.createTextNode(' [' + step + '] ' + msg + '\n'));
  return line;
}

function logView() {
  const pre = element('pre', null, 'log');
  pre.setAttribute('aria-label', 'Install log');
  if (S.log.length) pre.append(...S.log.map(logLine));
  else pre.append(element('span', 'Progress appears here.', 'muted'));
  return pre;
}

let live = null;

function running(ui) {
  const label = element('span', METER[S.step]);
  const pct = element('span', '');
  const fill = element('i');
  const bar = element('div', null, 'bar');
  bar.append(fill);
  const head = element('div', null, 'row spread');
  head.append(label, pct);
  const meter = element('div', null, 'meter');
  meter.append(head, bar);
  const log = logView();
  const stop = button('Cancel', () => ui.cancel());
  stop.disabled = S.step === 3;
  if (stop.disabled) stop.title = 'Cannot cancel during the write';
  const actions = element('div', null, 'actions');
  actions.append(stop);
  live = {label, pct, fill, log, stop};
  const nodes = [meter, callout('danger', 'DO NOT UNPLUG', 'Do not close this window or unplug the clock.'), log, actions];
  // While the restarted clock is awaited, the user may know its new address.
  if (S.step === 4 && S.waiting) nodes.push(newAddressField(ui));
  return nodes;
}

function onProgress(ev, ui) {
  const lvl = String(ev.Level || 'info');
  const entry = {t: stamp(), lvl, step: ev.Step || '', msg: ev.Message || ''};
  S.log.push(entry);
  const target = STEP_OF[ev.Step];
  // "reconnect" without an address: waiting for the restarted clock; with
  // one: it was found there (app.js already moved the clock).
  const waiting = ev.Step === 'reconnect' ? !ev.Addr : S.waiting;
  if (waiting !== S.waiting && S.step === 4 && (target == null || target <= S.step)) {
    S.waiting = waiting;
    draw();
  } else if (target != null && target > S.step) {
    S.waiting = waiting;
    S.step = target;
    ui.lockCancel(S.step === 3);
    draw();
  } else if (live && live.log.isConnected) {
    if (S.log.length === 1) live.log.replaceChildren();
    live.log.append(logLine(entry));
  }
  if (!live || !live.log.isConnected) return;
  live.log.scrollTop = live.log.scrollHeight;
  const share = ev.Total > 0 ? ev.Current / ev.Total : null;
  live.label.textContent = METER[S.step] + (ev.Message ? ' · ' + ev.Message : '');
  live.pct.textContent = share == null ? '' : Math.round(share * 100) + '%';
  live.fill.style.width = share == null ? (S.step === 4 ? '100%' : '0') : (share * 100) + '%';
  const [text, icon, color] = LEDS[S.step];
  setLED({icon, iconColor: color, text, color, progress: share});
}

async function startInstall(ui, form) {
  let extra;
  try {
    extra = form.values();
  } catch (error) {
    toast(error.message);
    return;
  }
  form.clear();
  const args = {addr: clock.addr, unlockRAM: S.unlockRAM, ...extra};
  Object.assign(S, {step: 2, log: [], result: null, error: null, running: true, waiting: false});
  draw();
  ui.guard(true);
  try {
    S.result = await ui.run('device.install', args, {onProgress: ev => onProgress(ev, ui)});
    S.step = 5;
    if (S.result.newAddr) moveClock(S.result.newAddr);
    if (S.result.final) setClock(clock.addr, S.result.final);
  } catch (error) {
    S.error = error;
  } finally {
    args.password = args.repeat = '';
    S.running = false;
    S.waiting = false;
    live = null;
    draw();
  }
}

function saveLogButton(ui) {
  return button('Save debug log', async () => {
    if (!S.log.length) { toast('The log is empty.'); return; }
    const text = S.log.map(l => `${l.t} ${l.lvl.toUpperCase()} [${l.step}] ${l.msg}`).join('\n') + '\n';
    try { toast('Saved ' + await ui.run('device.saveText', {kind: 'install', text})); }
    catch (error) { toast(error.message); }
  });
}

function done(ui) {
  const backup = S.result?.backup;
  const card = element('div', null, 'card');
  card.append(element('h3', 'Your backup'));
  if (backup) {
    card.append(facts([['Folder', backup.dir, 'mono'], ['Files', 'mtd0–mtd5 and the partition table: ' + backup.files + ' files listed in SHA256SUMS.txt, all verified']]));
  }
  card.append(element('p', 'The backup contains your clock’s calibration and Wi-Fi details. Keep it private.', 'muted'));
  const foot = element('div', null, 'foot');
  if (backup) {
    foot.append(button('Open folder', async () => {
      try { await ui.run('device.openFolder', {path: backup.dir}); } catch (error) { toast(error.message); }
    }));
  }
  foot.append(saveLogButton(ui));
  card.append(foot);
  const next = element('a', 'Next: prepare the USB drive', 'btn primary');
  next.href = '#writer';
  const software = element('a', 'Next: add software to the clock', 'btn ghost');
  software.href = '#clock-software';
  const actions = element('div', null, 'actions');
  actions.append(next, software);
  return [callout('tip', 'DONE', 'Dual-boot is installed. The clock now starts stock firmware unless a prepared USB drive is plugged in.'), card, logView(),
    section('WHAT HAPPENS NEXT', element('p', 'Write the TC002 USB image to a drive, then choose the apps it starts. Optional software for the clock’s own storage, such as the command-line tools, is in Software on the clock.', 'prose'), actions)];
}

function failed(ui) {
  const error = S.error;
  const actions = element('div', null, 'actions');
  if (error.code === 'block4_restore_needed') {
    const recover = element('a', 'Open Recovery now', 'btn danger');
    recover.href = '#maintenance';
    actions.append(recover);
  } else {
    actions.append(button('Back to preview', () => { S.error = null; S.step = clock.status ? 1 : 0; S.plan = null; draw(); }, 'primary'));
  }
  actions.append(saveLogButton(ui), button('Check the clock again', () => { S.error = null; S.step = 0; recheck(ui, draw); }));
  const keep = callout('info', 'YOUR BACKUP', 'Backups that finished are kept in the backup folder. Maintenance lists them.');
  return [errorBlock(error, error.code === 'cancelled' || error.code === 'declined' ? 'CANCELLED' : 'INSTALL STOPPED'), keep, logView(), actions];
}
