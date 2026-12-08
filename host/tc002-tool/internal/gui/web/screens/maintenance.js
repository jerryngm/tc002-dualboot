import {setLED} from '../display.js';
import {button, element, errorBlock, toast} from '../prompts.js';
import {callout, checklist, clock, connectForm, heading, recheck, section, setClock} from './connect.js';

let mount = null;

export function renderMaintenance(root, _route, ui) {
  mount = {root, ui};
  draw();
}

function draw() {
  const {root, ui} = mount;
  const st = clock.status;
  setLED({icon: 'cog', iconColor: 'amber', text: 'TOOLS', sub: st ? (st.ram_unlocked ? 'RAM +16' : 'RAM STD') : 'MAINT', color: 'amber', progress: null});
  ui.setStatus(st ? 'Connected. Choose a task.' : 'Connect to the clock for tasks that change it.');
  const nodes = [heading('Manage', 'Maintenance', 'Tasks for a clock that already has dual-boot. Each one explains what it changes before it runs.')];
  nodes.push(section('BEFORE YOU START', checklist([
    'The clock runs its stock firmware with the USB drive unplugged, on its power supply.',
    'Tasks that rewrite the boot settings ask you to confirm first. Back up the clock before them.'
  ])));
  if (!st) {
    const card = element('div', null, 'card');
    card.append(element('p', 'Tasks marked “Needs the clock” connect over Wi-Fi.'), connectForm(ui, draw));
    nodes.push(card);
  } else if (st.softboot) {
    nodes.push(callout('danger', 'STARTED FROM USB', 'The clock is running the USB system. Unplug the drive and restart it into stock firmware before changing it.'));
  }
  const grid = element('div', null, 'grid3');
  grid.append(backupCard(ui), ramCard(ui), stage1Card(ui), switcherCard(ui), ramlogCard(ui));
  nodes.push(grid, recovery(ui));
  nodes.push(section('WHAT HAPPENS NEXT', element('p', 'Changes to extra RAM take effect after the clock restarts. Each task shows its result in its card. Save the crash log to attach it to a problem report.', 'prose')));
  root.replaceChildren(...nodes);
}

// card builds a task card whose button runs task and shows its outcome.
function card(title, description, label, task, {needsClock = true, style = '', extra = []} = {}) {
  const node = element('article', null, 'card');
  const output = element('div', null, 'stack');
  output.setAttribute('aria-live', 'polite');
  const run = button(label, async () => {
    run.disabled = true;
    output.replaceChildren(element('p', 'Working…', 'muted'));
    try {
      const shown = await task(output);
      if (shown !== undefined) output.replaceChildren(...[].concat(shown).map(part => typeof part === 'string' ? element('p', part) : part));
    } catch (error) {
      output.replaceChildren(errorBlock(error));
    } finally {
      run.disabled = needsClock && !clock.status;
    }
  }, style);
  run.disabled = needsClock && !clock.status;
  const foot = element('div', null, 'foot');
  foot.append(run);
  if (needsClock) foot.append(element('span', 'Needs the clock', 'badge mute'));
  node.append(element('h3', title), element('p', description, 'muted'), ...extra, foot, output);
  return node;
}

function openFolderButton(ui, path) {
  return button('Open folder', async () => {
    try { await ui.run('device.openFolder', {path}); } catch (error) { toast(error.message); }
  });
}

function backupCard(ui) {
  return card('Back up the clock', 'Copy all six flash partitions to this computer and verify them. Nothing on the clock changes.', 'Back up now', async () => {
    const saved = await ui.run('device.backup', {addr: clock.addr});
    const done = element('p');
    done.append(element('span', 'VERIFIED', 'badge ok'), document.createTextNode(' Saved ' + saved.files + ' files to '), element('span', saved.dir, 'mono'));
    return [done, openFolderButton(ui, saved.dir), element('p', 'The backup contains calibration and Wi-Fi details. Keep it private.', 'muted')];
  });
}

function ramCard(ui) {
  const unlocked = Boolean(clock.status?.ram_unlocked);
  const state = element('p');
  const more = element('a', 'How it works', 'link');
  more.href = '#how';
  state.append(element('span', unlocked ? 'UNLOCKED' : 'STANDARD', 'badge ' + (unlocked ? 'ok' : 'mute')), document.createTextNode(' '), more);
  return card('Extra RAM in stock mode', 'Shrinks the 24 MB media buffer stock firmware reserves to 8 MB, giving apps about 49 MB instead of 33 MB. The USB system always has it. Rewrites one value in the boot settings.', unlocked ? 'Turn off' : 'Turn on', async () => {
    ui.lockCancel(true);
    ui.guard(true);
    const message = await ui.run('device.ramUnlock', {addr: clock.addr, enable: !unlocked});
    await recheck(ui, () => {});
    toast(message);
    draw();
  }, {extra: [state]});
}

function stage1Card(ui) {
  return card('Update the boot helper', 'Replace the boot helper on the clock with the version in this app. Boot settings are not touched.', 'Update', async () => {
    // The server asks for confirmation first; after that the swap cannot be
    // cancelled, so Cancel stays hidden and closing the window asks first.
    ui.lockCancel(true);
    ui.guard(true);
    const message = await ui.run('device.upgradeStage1', {addr: clock.addr});
    try { setClock(clock.addr, await ui.run('device.status', {addr: clock.addr})); } catch { /* the update result stands */ }
    return message;
  });
}

function ramlogCard(ui) {
  return card('Crash log', 'Read the kernel log the clock kept from its last start. Useful when reporting a problem.', 'Read log', async () => {
    const {text} = await ui.run('device.ramlog', {addr: clock.addr});
    const pre = element('pre', text || '(The log is empty.)', 'log');
    const save = button('Save', async () => {
      try { toast('Saved ' + await ui.run('device.saveText', {kind: 'ramlog', text: text || '\n'})); } catch (error) { toast(error.message); }
    });
    return [pre, save];
  });
}

function switcherCard(ui) {
  const form = element('form', null, 'card');
  form.innerHTML = `
    <h3>Boot switcher password</h3>
    <p class="muted">Set or change the password for the switcher page. Plug the TC002BOOT drive into this computer.</p>
    <div class="field">
      <label for="switcher-volume">Mounted TC002BOOT drive</label>
      <select id="switcher-volume" name="volume" required><option value="">Select a mounted drive</option></select>
    </div>
    <div class="foot"><button class="btn ghost" type="button">Refresh drives</button></div>
    <div class="field"><label for="switcher-password">New password</label><input id="switcher-password" name="password" type="password" autocomplete="new-password" required></div>
    <div class="field"><label for="switcher-repeat">Repeat password</label><input id="switcher-repeat" name="repeat" type="password" autocomplete="new-password" required></div>
    <div class="foot"><button class="btn" type="submit" disabled>Set password</button></div>
    <output aria-live="polite"></output>`;
  const {volume, password, repeat} = form.elements;
  const refresh = form.querySelector('[type=button]');
  const submit = form.querySelector('[type=submit]');
  const output = form.querySelector('output');
  volume.onchange = () => { submit.disabled = !volume.value; };
  refresh.onclick = async () => {
    refresh.disabled = volume.disabled = submit.disabled = true;
    const previous = volume.value;
    volume.replaceChildren(new Option('Select a mounted drive', ''));
    output.textContent = 'Looking for mounted TC002BOOT drives…';
    try {
      const volumes = await ui.run('setup.volumes', {});
      for (const {path} of volumes) volume.add(new Option(path, path, false, path === previous));
      output.textContent = volumes.length ? '' : 'No mounted TC002BOOT drive found.';
    } catch (error) {
      output.textContent = error.message;
    } finally {
      refresh.disabled = volume.disabled = false;
      submit.disabled = !volume.value;
    }
  };
  form.onsubmit = async event => {
    event.preventDefault();
    if (password.value !== repeat.value) { output.textContent = 'The two passwords differ.'; return; }
    const args = {volume: volume.value, password: password.value, repeat: repeat.value};
    password.value = repeat.value = '';
    submit.disabled = true;
    output.textContent = 'Working…';
    try {
      output.textContent = await ui.run('device.password', args);
    } catch (error) {
      output.textContent = error.message;
    } finally {
      args.password = args.repeat = '';
      submit.disabled = !volume.value;
    }
  };
  return form;
}

function backupDate(name) {
  const date = /-(\d{4})(\d{2})(\d{2})-(\d{2})(\d{2})(\d{2})$/.exec(name);
  if (!date) return '—';
  const [, year, month, day, hour, minute, second] = date;
  const iso = `${year}-${month}-${day}T${hour}:${minute}:${second}.000Z`;
  const time = new Date(iso);
  if (Number.isNaN(time.valueOf()) || time.toISOString() !== iso) return '—';
  return time.toLocaleString(undefined, {dateStyle: 'medium', timeStyle: 'short'});
}

function backupRow({name, error}) {
  const row = document.createElement('tr');
  const folder = row.insertCell();
  folder.className = 'mono';
  folder.textContent = name;
  row.insertCell().textContent = backupDate(name);
  const status = row.insertCell();
  status.append(element('span', error ? 'CHECK FAILED' : 'VERIFIED', 'badge ' + (error ? 'danger' : 'ok')));
  if (error) status.append(element('p', error, 'muted'));
  return row;
}

function readFile(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onerror = () => reject(new Error('Could not read the selected file.'));
    reader.onload = () => resolve(reader.result.split(',')[1]);
    reader.readAsDataURL(file);
  });
}

// backupPicker lists verified backups holding an mtd0 file, plus a file input.
function backupPicker(id) {
  const field = element('div', null, 'field');
  const select = element('select');
  select.id = id + '-backup';
  select.append(new Option('Choose a verified backup…', ''));
  const label = element('label', 'Backup of this clock');
  label.htmlFor = select.id;
  const file = element('input');
  file.type = 'file';
  file.id = id + '-file';
  const fileLabel = element('label', 'Or choose mtd0-BOOT0.bin from another folder');
  fileLabel.htmlFor = file.id;
  field.append(label, select, fileLabel, file);
  select.onchange = () => { if (select.value) file.value = ''; };
  file.onchange = () => { if (file.files.length) select.value = ''; };
  return {
    field,
    fill(items) {
      select.replaceChildren(new Option(items.length ? 'Choose a verified backup…' : 'No verified backups on this computer', ''));
      for (const item of items) select.add(new Option(item.name + ' · ' + backupDate(item.name), item.name));
    },
    async choice() {
      if (select.value) return {backup: select.value};
      const chosen = file.files[0];
      if (!chosen) throw new Error('Choose a backup first.');
      if (chosen.size > 1 << 20) throw new Error('This file is too large to be an mtd0 backup.');
      return {upload: {name: chosen.name, data: await readFile(chosen)}};
    }
  };
}

function recoveryCard(ui, picker, title, description, label, action) {
  const node = card(title, description, label, async () => {
    const choice = await picker.choice();
    ui.lockCancel(true);
    ui.guard(true);
    const message = await ui.run(action, {addr: clock.addr, ...choice});
    try { setClock(clock.addr, await ui.run('device.status', {addr: clock.addr})); } catch { /* the recovery result stands */ }
    return [callout('tip', 'DONE', message)];
  }, {style: 'danger', extra: [picker.field]});
  return node;
}

function recovery(ui) {
  const details = element('details');
  const inner = element('div', null, 'in');
  const uninstallPicker = backupPicker('uninstall');
  const restorePicker = backupPicker('restore');
  const grid = element('div', null, 'grid2');
  grid.append(
    recoveryCard(ui, uninstallPicker, 'Remove dual-boot', 'Restore the original boot settings from the backup and remove /data/tc002/.', 'Remove dual-boot', 'device.uninstall'),
    recoveryCard(ui, restorePicker, 'Restore boot settings', 'Rewrite mtd0 block 4 from a verified backup after a failed install.', 'Restore boot settings', 'device.restoreBlock4'));
  const directory = element('p', null, 'mono');
  const table = element('div', null, 'table-wrap');
  table.innerHTML = '<table><thead><tr><th scope="col">Backup</th><th scope="col">Date</th><th scope="col">Status</th></tr></thead><tbody></tbody></table>';
  const note = element('p', 'Checking saved backups…', 'muted');
  const verify = button('Check saved backups again', () => load());
  async function load() {
    verify.disabled = true;
    note.textContent = 'Checking saved backups…';
    note.hidden = false;
    try {
      const {directory: dir, items} = await ui.run('device.backups', {});
      directory.replaceChildren(document.createTextNode(dir + ' '), openFolderButton(ui, ''));
      table.querySelector('tbody').replaceChildren(...items.map(backupRow));
      table.hidden = items.length === 0;
      note.hidden = items.length > 0;
      note.textContent = 'No backups on this computer yet. Back up the clock first.';
      const usable = items.filter(item => !item.error && item.mtd0);
      uninstallPicker.fill(usable);
      restorePicker.fill(usable);
    } catch (error) {
      note.textContent = error.message;
    } finally { verify.disabled = false; }
  }
  details.ontoggle = () => { if (details.open && !details.dataset.loaded) { details.dataset.loaded = '1'; load(); } };
  table.hidden = true;
  inner.append(callout('danger', 'ONLY WHEN SOMETHING WENT WRONG', 'These restore the clock from a backup made by this app. Use the backup of this exact clock. The list shows backups whose files match their SHA-256 manifest.'), grid, directory, table, note, verify);
  details.append(element('summary', 'Recovery'), inner);
  return details;
}
