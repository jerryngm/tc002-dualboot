import {setLED} from '../display.js';
import {button, element} from '../prompts.js';

// Progress steps sent by drive.write (internal/gui/api_disk.go).
const meters = [['WRITE', 'Writing image'], ['VERIFY', 'Checking what was written'], ['OPEN', 'Opening TC002BOOT']];
const MAX_UPLOAD = 8 * 1024 * 1024;

const DEFAULT_IMAGE_URL = 'https://github.com/jerryngm/tc002-dualboot/releases/latest/download/tc002-usb-boot.img.xz';
const ETCHER_URL = 'https://etcher.balena.io/';

function extLink(href, text) {
  const a = element('a', text, 'link');
  a.href = href;
  a.target = '_blank';
  a.rel = 'noopener noreferrer';
  return a;
}

function header() {
  const head = element('header');
  const top = element('div', null, 'row eyebrow-row');
  top.append(element('p', 'Step 2 of first-time setup', 'eyebrow'), element('span', 'EXPERIMENTAL', 'badge warn'));
  head.append(top, element('h1', 'Prepare the USB drive'),
    element('p', 'This writes the TC002 USB system onto a USB drive. The clock starts this system when the drive is plugged in.', 'lede'));
  return head;
}

function experimentalNotice(downloadUrl) {
  const url = downloadUrl || DEFAULT_IMAGE_URL;
  const note = element('p');
  note.append(
    document.createTextNode('Built-in USB flashing is experimental and has not yet been tested on Linux or Windows. If it does not work on your system, use '),
    extLink(ETCHER_URL, 'balenaEtcher'),
    document.createTextNode(' to write '),
    extLink(url, 'tc002-usb-boot.img.xz'),
    document.createTextNode(' to the USB drive, then continue to Choose USB apps.')
  );
  return callout('warning', 'EXPERIMENTAL', note);
}

function callout(kind, title, ...content) {
  const box = element('div', null, 'callout ' + kind);
  const body = element('div');
  for (const c of content) body.append(typeof c === 'string' ? element('p', c) : c);
  box.append(element('span', title, 'tag'), body);
  return box;
}

function kv(rows) {
  const list = element('dl', null, 'kv');
  for (const [title, value, className] of rows) list.append(element('dt', title), element('dd', value, className));
  return list;
}

function section(label, ...content) {
  const box = element('div', null, 'section');
  box.append(element('span', label, 'label'), ...content);
  return box;
}

function shortDigest(sha) { return sha ? sha.slice(0, 4) + '…' + sha.slice(-4) : '—'; }

function mib(bytes) { return Math.round(bytes / 1048576); }

function toBase64(buffer) {
  const bytes = new Uint8Array(buffer);
  let text = '';
  for (let i = 0; i < bytes.length; i += 0x8000) text += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(text);
}

// Explains the hardware gate and offers the separate-imager fallback.
function fallback(ui, reason, downloadUrl) {
  const url = downloadUrl || DEFAULT_IMAGE_URL;
  const steps = element('ol', null, 'stack');
  const dlItem = element('li');
  dlItem.append(document.createTextNode('Download '), extLink(url, 'tc002-usb-boot.img.xz'), document.createTextNode(' from GitHub Releases.'));
  const etcherItem = element('li');
  etcherItem.append(document.createTextNode('Open '), extLink(ETCHER_URL, 'balenaEtcher'), document.createTextNode(' (or Raspberry Pi Imager → Use custom) and select '), element('code', 'tc002-usb-boot.img.xz'), document.createTextNode(' — no need to extract it first.'));
  steps.append(dlItem, etcherItem,
    element('li', 'Choose the USB drive you intend to erase and flash the image.'),
    element('li', 'Reconnect the drive if TC002BOOT does not appear, then continue to Choose USB apps.'));
  const box = callout('info', 'Flash with balenaEtcher instead', reason, steps);
  const actions = element('div', null, 'actions');
  actions.append(button('My drive already has the image · Choose apps', () => ui.navigate('setup'), 'primary'));
  return [box, actions];
}

// stopWrite is the only way to stop a drive write: the header Cancel is
// hidden and the server refuses a cancel without the typed stop word.
async function stopWrite(word) {
  const response = await fetch('/api/cancel', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({confirm: word})});
  if (!response.ok) throw new Error(await response.text() || response.statusText);
}

export async function renderWriter(root, route, ui) {
  let listing = null;
  let selected = null;
  let useCustom = false;

  function pickLED() { setLED({icon: 'usb', iconColor: 'amber', text: 'PICK', sub: 'DRIVE', color: 'amber', progress: null}); }

  async function load() {
    root.replaceChildren(header(), element('p', 'Looking for USB drives…', 'muted'));
    try {
      listing = await ui.run('drive.list', {});
    } catch (error) {
      root.replaceChildren(header(), callout('danger', 'Could not list drives', error.message), ...fallback(ui, 'You can still prepare the drive with a separate imager.'));
      return;
    }
    if (selected && !listing.disks.some(d => d.id === selected.id)) selected = null;
    if (selected) selected = listing.disks.find(d => d.id === selected.id);
    if (!listing.custom) useCustom = false;
    pick();
  }

  function image() { return useCustom && listing.custom ? listing.custom : listing.image; }

  function driveList() {
    const group = element('div', null, 'opts');
    group.setAttribute('role', 'radiogroup');
    group.setAttribute('aria-label', 'USB drives');
    if (!listing.disks.length) group.append(element('p', 'No USB drive found. Plug one in, wait a few seconds and choose Refresh drives.', 'muted'));
    for (const d of listing.disks) {
      const label = element('label', null, 'opt');
      const radio = element('input');
      radio.type = 'radio';
      radio.name = 'drive';
      radio.value = d.id;
      radio.checked = selected?.id === d.id;
      radio.onchange = () => { selected = d; pick(); };
      label.append(radio, element('span', d.name, 't'), element('span', d.sizeLabel, 'badge ' + (d.warning ? 'warn' : 'mute')),
        element('span', `${d.path} · ${d.bus} · now holds ${d.holds}`, 'd mono'));
      if (d.warning) label.append(element('span', d.warning, 'r'));
      group.append(label);
    }
    const hidden = element('details');
    const count = listing.hidden.length;
    hidden.append(element('summary', count === 1 ? '1 disk is hidden' : `${count} disks are hidden`));
    const inner = element('div', null, 'in');
    inner.append(element('p', 'Disks inside this computer, holding the running system, your home folder or this app are never shown, so they cannot be erased by mistake.', 'muted'));
    if (count) {
      const wrap = element('div', null, 'table-wrap');
      const table = element('table');
      const head = table.createTHead().insertRow();
      for (const title of ['DISK', 'SIZE', 'WHY HIDDEN']) head.append(element('th', title));
      const body = table.createTBody();
      for (const h of listing.hidden) {
        const row = body.insertRow();
        for (const value of [`${h.name} (${h.path})`, h.sizeLabel, h.reason]) row.append(element('td', value));
      }
      wrap.append(table);
      inner.append(wrap);
    }
    inner.append(element('p', 'Drive missing? Unplug it, plug it in again, wait a few seconds and choose Refresh drives. Memory-card readers are not supported yet.', 'muted'));
    hidden.append(inner);
    return [group, hidden];
  }

  function imageCard() {
    const card = element('div', null, 'card');
    const img = image();
    card.append(element('h3', 'Image to write'));
    if (img.available) {
      card.append(kv([
        ['Image', img.custom ? img.name + ' (your file)' : 'TC002 USB boot (built into this app)'],
        ['Size', '512 MiB boot partition TC002BOOT'],
        ['SHA-256', shortDigest(img.sha256), 'mono']]));
      if (!img.custom && !img.pinned) card.append(element('p', 'Development image: it does not match the pinned release.', 'callout warning'));
    } else {
      card.append(element('p', 'This build does not include the TC002 USB image.', 'muted'));
    }
    card.append(element('p', 'On first boot the clock creates the TC002DATA partition on the rest of the drive.', 'muted'));
    const advanced = element('details');
    advanced.open = useCustom;
    advanced.append(element('summary', 'Advanced: use another image file'));
    const inner = element('div', null, 'in');
    inner.append(element('p', 'The file must be a .img.xz of at most 8 MiB with a TC002BOOT boot partition. Its SHA-256 is shown in the final confirmation and checked again just before writing.', 'muted'));
    const input = element('input');
    input.type = 'file';
    input.accept = '.xz';
    input.hidden = true;
    const status = element('p', null, 'muted');
    status.setAttribute('role', 'status');
    input.onchange = async () => {
      const file = input.files[0];
      if (!file) return;
      if (file.size > MAX_UPLOAD) { status.textContent = 'Choose an image of at most 8 MiB.'; return; }
      status.textContent = 'Checking ' + file.name + '…';
      try {
        listing.custom = await ui.run('drive.image', {name: file.name, data: toBase64(await file.arrayBuffer())});
        useCustom = true;
        pick();
      } catch (error) { status.textContent = error.message; pickLED(); }
    };
    const actions = element('div', null, 'row');
    actions.append(button('Choose image file…', () => input.click()));
    if (useCustom) actions.append(button('Use the built-in image', async () => {
      try { await ui.run('drive.image', {}); } catch (error) { status.textContent = error.message; }
      listing.custom = null;
      useCustom = false;
      pick();
    }));
    inner.append(input, actions, status);
    advanced.append(inner);
    card.append(advanced);
    return card;
  }

  function pick() {
    pickLED();
    const checklist = element('ul', null, 'checklist');
    checklist.append(element('li', 'Plug in a USB drive you can erase. 8 GB or more is recommended.'),
      element('li', 'Copy anything you want to keep off the drive. Everything on it will be erased.'));
    const parts = [header(), experimentalNotice(listing.downloadUrl), section('BEFORE YOU START', checklist), section('USB DRIVES', ...driveList()), imageCard()];
    const actions = element('div', null, 'actions');
    const erase = button('Erase and write drive', confirmErase, 'danger');
    const img = image();
    erase.disabled = !listing.gate.open || !img.available || !selected;
    actions.append(erase, button('Refresh drives', load));
    if (listing.gate.open && img.available) {
      actions.append(button('My drive already has the image · Choose apps', () => ui.navigate('setup')));
    }
    parts.push(actions);
    if (!listing.gate.open) parts.push(...fallback(ui, listing.gateNote, listing.downloadUrl));
    else if (!img.available) parts.push(...fallback(ui, img.problem, listing.downloadUrl));
    else parts.push(element('p', 'Only whole USB disks are listed. The writer checks the drive, its size (1 GB to 2 TiB) and the system-disk rules again itself before writing.', 'muted'));
    root.replaceChildren(...parts);
  }

  async function confirmErase() {
    const d = selected;
    const img = image();
    const detail = `Drive: ${d.name} · Size: ${d.sizeLabel} · Device: ${d.path} · Now holds: ${d.holds}. ` +
      `Image SHA-256: ${img.sha256}. ALL DATA ON THIS DRIVE WILL BE ERASED.`;
    if (!await ui.confirm(`Erase ${d.name}?`, detail, listing.confirmWord)) return;
    auth(d, listing.confirmWord, img.sha256);
  }

  function auth(d, word, sha256) {
    setLED({icon: 'info', iconColor: 'cyan', text: 'ADMIN', sub: 'PASSWORD', color: 'cyan', progress: null});
    const actions = element('div', null, 'actions');
    actions.append(button('Continue', () => write(d, word, sha256), 'primary'), button('Cancel', pick));
    root.replaceChildren(header(),
      callout('info', 'YOUR COMPUTER WILL ASK FOR YOUR PASSWORD', 'Writing a whole drive needs administrator permission. ' + listing.elevation), actions);
  }

  async function write(d, word, sha256) {
    const bars = new Map();
    const stack = element('div', null, 'stack');
    for (const [step, title] of meters) {
      const meter = element('div', null, 'meter');
      const row = element('div', null, 'row');
      const value = element('span', step === 'WRITE' ? '0 / 512 MiB' : '0%');
      row.append(element('span', title), value);
      const bar = element('div', null, 'bar');
      const fill = element('i');
      bar.append(fill);
      meter.append(row, bar);
      stack.append(meter);
      bars.set(step, {value, bar, fill});
    }
    const note = element('p', 'Waiting for administrator permission…', 'muted');
    note.setAttribute('role', 'status');
    const stopWord = listing.stopWord;
    const cancel = button('Cancel', async () => {
      if (!await ui.confirm('Stop writing?', 'Stopping now leaves the drive unusable until it is written again.', stopWord)) return;
      cancel.disabled = true;
      try {
        await stopWrite(stopWord);
      } catch (error) {
        note.textContent = error.message;
        cancel.disabled = false;
      }
    });
    const actions = element('div', null, 'actions');
    actions.append(cancel);
    root.replaceChildren(header(), note, stack,
      callout('danger', 'DO NOT UNPLUG THE DRIVE', 'Removing it now leaves it unusable until it is written again.'), actions);

    // Progress for this screen's meters. Events replayed before 'ready'
    // belong to earlier operations and are ignored.
    const events = new EventSource('/api/events');
    await new Promise(resolve => events.addEventListener('ready', resolve, {once: true}));
    events.onmessage = ({data: raw}) => {
      const {type, data} = JSON.parse(raw);
      if (type !== 'progress') return;
      if (data.Message) note.textContent = data.Message;
      const meter = bars.get(data.Step);
      if (!meter || !(data.Total > 0)) return;
      const share = Math.min(1, data.Current / data.Total);
      meter.fill.style.width = share * 100 + '%';
      meter.bar.classList.toggle('ok', share >= 1);
      meter.value.textContent = data.Step === 'WRITE' ? `${mib(data.Current)} / ${mib(data.Total)} MiB` : Math.round(share * 100) + '%';
    };
    // Only the typed stop word above may stop the write, and closing the
    // window asks first. Both reset when the operation ends.
    ui.lockCancel(true);
    ui.guard(true);
    try {
      const result = await ui.run('drive.write', {disk: d.id, path: d.path, size: d.size, model: d.model, serial: d.serial, confirm: word, custom: useCustom, imageSha256: sha256});
      done(d, result);
    } catch (error) {
      failed(error);
    } finally {
      events.close();
    }
  }

  function done(d, result) {
    setLED({icon: 'check', iconColor: 'green', text: 'DRIVE', sub: 'READY', color: 'green', progress: null});
    const status = element('p');
    status.setAttribute('role', 'status');
    const parts = [header()];
    if (result.volume && !result.problem) {
      const message = element('p');
      message.append(document.createTextNode(`${result.name} was written and checked. It is open on this computer as `), element('code', result.volume), document.createTextNode('.'));
      parts.push(callout('tip', 'DRIVE READY', message));
    } else {
      parts.push(callout('warning', 'WRITTEN AND CHECKED', `${result.name} was written and checked, but it could not be opened for app setup: ${result.problem}`));
    }
    const support = element('dd');
    support.append(element('span', result.problem ? 'NO' : 'YES', 'badge ' + (result.problem ? 'warn' : 'ok')));
    const details = kv([['Written', `${mib(result.written)} MiB, SHA-256 matches`], ['SHA-256', shortDigest(result.sha256), 'mono'], ['Volume', result.volume || 'Not mounted', 'mono']]);
    details.append(element('dt', 'Supports app setup'), support);
    parts.push(details);
    const actions = element('div', null, 'actions');
    actions.append(button('Next: choose apps for this drive', () => {
      // The setup screen can preselect this volume.
      if (result.volume) sessionStorage.setItem('tc002-setup-volume', result.volume);
      ui.navigate('setup');
    }, 'primary'), button('Eject without apps', async () => {
      try {
        status.textContent = await ui.run('drive.eject', {disk: result.disk});
        status.append(element('br'), document.createTextNode('Move the drive to the clock and restart it from USB.'));
      } catch (error) { status.textContent = error.message; }
    }));
    parts.push(actions, status);
    root.replaceChildren(...parts);
  }

  function failed(error) {
    setLED({icon: 'warn', iconColor: 'red', text: 'STOPPED', color: 'red', progress: null});
    const actions = element('div', null, 'actions');
    actions.append(button('Back to drive list', load, 'primary'), button('My drive already has the image · Choose apps', () => ui.navigate('setup')));
    root.replaceChildren(header(), callout('danger', 'THE DRIVE WAS NOT PREPARED', error.message), experimentalNotice(listing?.downloadUrl), actions);
  }

  await load();
}
