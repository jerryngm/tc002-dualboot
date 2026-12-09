const dialog = document.getElementById('prompt');
const page = document.getElementById('wizard-question');
const view = document.getElementById('view');
let dismissModal;
let activeQuestion;

export function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text != null) node.textContent = text;
  if (className) node.className = className;
  return node;
}

export function button(label, action, style = 'ghost') {
  const node = element('button', label, 'btn ' + style);
  node.type = 'button';
  node.onclick = action;
  return node;
}

export function setupHeader(title, detail) {
  const header = element('header');
  header.append(element('p', 'Step 3 of first-time setup', 'eyebrow'), element('h1', title));
  if (detail) header.append(element('p', detail, 'lede'));
  return header;
}

export function closePrompt({waiting = false} = {}) {
  activeQuestion = null;
  if (dismissModal) dismissModal();
  if (waiting && !page.hidden) {
    page.replaceChildren(setupHeader('Preparing the next step'));
  } else {
    page.replaceChildren();
    page.hidden = true;
    view.hidden = false;
  }
}

const HOLD_MS = 3000;

function toNode(part) {
  return typeof part === 'string' ? element('p', part) : part;
}

// openModal shows a Danger or Warning confirmation. It resolves true only after
// a deliberate gesture: typing the word, or holding the button for three
// seconds (pointer or Space key). Enter alone and Escape never confirm, and
// Cancel has focus when the modal opens.
export function openModal({level = 'danger', title, body = [], mode = 'type', word = 'YES', action = 'Confirm', checks = []}) {
  if (dismissModal) dismissModal();
  const hold = mode === 'hold';
  const head = element('div', null, 'modal-head');
  const heading = element('h2', title);
  heading.id = 'question-title';
  head.append(element('span', level === 'danger' ? 'DANGER' : 'WARNING', 'tag'), heading);
  const content = element('div', null, 'modal-body');
  content.append(...body.filter(Boolean).map(toNode));
  const boxes = checks.map(text => {
    const label = element('label', null, 'req');
    const box = element('input');
    box.type = 'checkbox';
    label.append(box, element('span', text));
    content.append(label);
    return box;
  });
  let input;
  if (hold) {
    content.append(element('p', 'Hold the button for 3 seconds to continue. With the keyboard, hold Space.', 'muted'));
  } else {
    const field = element('div', null, 'field');
    input = element('input');
    input.type = 'text';
    input.id = 'confirm-word';
    input.autocomplete = 'off';
    input.spellcheck = false;
    const label = element('label', 'Type ' + word + ' to continue');
    label.htmlFor = input.id;
    field.append(label, input);
    content.append(field);
  }
  const foot = element('div', null, 'modal-foot');
  dialog.className = 'modal ' + (level === 'danger' ? 'danger' : 'warning');
  dialog.setAttribute('aria-labelledby', heading.id);
  dialog.replaceChildren(head, content, foot);
  return new Promise(resolve => {
    let settled = false;
    const cancel = button('Cancel', () => finish(false));
    const accept = element('button', null, 'btn ' + (level === 'danger' ? 'danger' : 'primary') + (hold ? ' hold' : ''));
    accept.type = 'button';
    const fill = element('i', null, 'fill');
    if (hold) accept.append(fill);
    accept.append(element('span', action));
    const ready = () => boxes.every(box => box.checked) && (hold || input.value.trim() === word);
    const update = () => { accept.disabled = !ready(); if (accept.disabled) stopHold(); };
    let started = 0, frame = 0;
    function stopHold() {
      cancelAnimationFrame(frame);
      started = 0;
      fill.style.width = '0';
    }
    function tick() {
      const progress = Math.min(1, (performance.now() - started) / HOLD_MS);
      fill.style.width = (progress * 100) + '%';
      if (progress >= 1 && ready()) finish(true);
      else frame = requestAnimationFrame(tick);
    }
    function startHold() {
      if (accept.disabled || started || settled) return;
      started = performance.now();
      frame = requestAnimationFrame(tick);
    }
    function finish(approved) {
      if (settled) return;
      settled = true;
      stopHold();
      dismissModal = null;
      dialog.oncancel = null;
      dialog.close();
      dialog.replaceChildren();
      resolve(approved);
    }
    boxes.forEach(box => { box.onchange = update; });
    if (input) {
      input.oninput = update;
      input.onkeydown = event => { if (event.key === 'Enter') event.preventDefault(); };
    }
    accept.addEventListener('keydown', event => {
      if (event.key === 'Enter') event.preventDefault();
      if (hold && event.key === ' ') { event.preventDefault(); if (!event.repeat) startHold(); }
    });
    if (hold) {
      accept.addEventListener('pointerdown', event => { if (event.button === 0) startHold(); });
      for (const name of ['pointerup', 'pointerleave', 'pointercancel', 'blur']) accept.addEventListener(name, stopHold);
      accept.addEventListener('keyup', event => { if (event.key === ' ') stopHold(); });
      accept.addEventListener('click', event => event.preventDefault());
    } else {
      accept.addEventListener('click', () => { if (ready()) finish(true); });
    }
    foot.append(cancel, accept);
    update();
    dialog.oncancel = event => { event.preventDefault(); finish(false); };
    dismissModal = () => finish(false);
    dialog.showModal();
    cancel.focus();
  });
}

// confirmAction is the simple typed Danger confirmation used by other screens.
export function confirmAction(title, detail, word = 'YES') {
  return openModal({level:'danger', title, body:[detail], mode:'type', word, action:'Confirm'});
}

function facts(entries) {
  const list = element('dl', null, 'kv');
  for (const [term, value, className] of entries) {
    if (value == null || value === '') continue;
    list.append(element('dt', term), element('dd', value, className));
  }
  return list;
}

// confirmRequest renders an engine confirmation with the copy the server sent.
export function confirmRequest(q) {
  const copy = q.Copy;
  const message = q.Message || q.message;
  if (!copy) return confirmAction(q.Title || q.title, message);
  const body = [copy.risk];
  const plan = q.Plan;
  const entries = [['Backed up', copy.backedUp], ['If it goes wrong', copy.recovery]];
  if (plan) {
    entries.push(['Extra RAM (stock mode)', (plan.ram_unlocked_current ? 'On' : 'Off') + ' → ' + (plan.ram_unlocked_target ? 'On' : 'Off')]);
    entries.push(['Safety check', plan.uboot_tail_invariant ? 'Passes: U-Boot code is untouched' : 'FAILS']);
    entries.push(['Expected SHA-256', plan.expected_mtd0_sha256, 'mono']);
  }
  body.push(facts(entries));
  if (message) body.push(element('p', 'Installer: ' + message, 'muted'));
  return openModal({level:copy.level, title:copy.title, body, mode:copy.mode, word:copy.word, action:copy.action, checks:copy.checks || []});
}

// errorBlock shows a failure in plain words with the technical detail folded away.
export function errorBlock(error, tag = 'STOPPED') {
  const box = element('div', null, 'callout danger');
  box.setAttribute('role', 'alert');
  box.append(element('span', tag, 'tag'), element('p', error.message || String(error)));
  if (error.detail && error.detail !== error.message) {
    const more = element('details');
    const pre = element('pre', error.detail, 'log');
    more.append(element('summary', 'Technical detail'), pre);
    box.append(more);
  }
  return box;
}

export function toast(message) {
  const note = element('div', message, 'toast');
  note.setAttribute('role', 'status');
  document.body.append(note);
  setTimeout(() => note.remove(), 3200);
}

function preview(data) {
  const section = element('div', null, 'section');
  const packages = data.packages || [];
  if (packages.length) {
    const wrap = element('div', null, 'table-wrap');
    const table = element('table');
    const row = table.createTHead().insertRow();
    for (const title of ['Package', 'Version', 'Download', 'SHA-256']) row.append(element('th', title));
    const body = table.createTBody();
    for (const p of packages) {
      const row = body.insertRow();
      for (const value of [p.assetName, p.tag, p.size.toLocaleString() + ' bytes', p.sha256]) row.append(element('td', value));
    }
    wrap.append(table);
    section.append(wrap);
  } else {
    section.append(element('p', 'No packages to download.', 'muted'));
  }
  const details = element('dl', null, 'kv');
  const entry = (title, value) => details.append(element('dt', title), element('dd', value));
  entry('Starts on USB boot', data.usbBoot);
  entry('Starts without USB', data.unpluggedBoot);
  for (const d of data.destinations || []) entry(d.what, [d.path, d.note].filter(Boolean).join(' · '));
  if (data.sshKey) entry('SSH key', data.sshKey.type + ' · ' + data.sshKey.fingerprint);
  if (data.requiredMedia?.length) entry('Required media', data.requiredMedia.join(', '));
  section.append(details);
  for (const warning of data.warnings || []) section.append(element('p', warning, 'callout warning'));
  return section;
}

const stages = [
  ['Apps', ['usbApps']],
  ['Boot', ['usbDefault', 'atomicstackTimezone']],
  ['Wi-Fi', ['wifi']],
  ['System', ['mcuUpdate', 'mcuConfirm', 'toolbox', 'rootfs']],
  ['SSH key', ['sshKey']],
  ['Review', ['confirm']],
];

function stepper(id) {
  const list = element('ol', null, 'stepper');
  list.setAttribute('aria-label', 'Setup stages');
  const at = stages.findIndex(([, ids]) => ids.includes(id));
  stages.forEach(([name], index) => {
    const item = element('li');
    if (index === at) {
      item.className = 'now';
      item.setAttribute('aria-current', 'step');
    }
    item.append(element('b', index + 1), document.createTextNode(name));
    list.append(item);
  });
  return list;
}

export async function presentQuestion(data, answer, cancel, reportError) {
  const {id, kind, question: q} = data;
  activeQuestion = id;
  let sending = false;
  async function submit(body) {
    if (activeQuestion !== id || sending) return;
    sending = true;
    try {
      await answer({id, ...body});
    } catch (error) {
      if (activeQuestion !== id) return;
      sending = false;
      reportError(error);
      if (kind === 'confirm') await presentQuestion(data, answer, cancel, reportError);
    }
  }
  if (kind === 'confirm') {
    const ok = await confirmRequest(q);
    if (activeQuestion === id) await submit({value: ok ? 'YES' : ''});
    return;
  }
  view.hidden = true;
  page.hidden = false;
  const heading = element('h2', q.title);
  heading.id = 'wizard-question-title';
  heading.tabIndex = -1;
  page.replaceChildren(setupHeader('Choose apps for the USB drive'), stepper(q.id), heading);
  if (q.help) page.append(element('p', q.help, 'prose muted'));
  // Navigation is held while setup runs, so this is a pointer, not a link.
  if (q.id === 'toolbox') {
    const note = element('div', null, 'callout info');
    note.append(element('span', 'ON THE CLOCK ITSELF', 'tag'), element('p', 'To put the tools on the clock’s internal storage, finish or cancel this setup, then open Software on the clock under Manage. It installs over Wi-Fi and works without the USB drive.'));
    page.append(note);
  }
  if (q.error) page.append(element('p', q.error, 'callout warning'));
  let value;
  const next = button(q.preview ? 'Write to drive' : 'Next', () => submit({value:value()}), 'primary');
  if (q.preview) {
    page.append(preview(q.preview));
    value = () => q.default;
  } else if (kind === 'choice') {
    const group = element('div', null, 'opts');
    group.setAttribute('role', 'radiogroup');
    group.setAttribute('aria-labelledby', heading.id);
    for (const opt of q.options) {
      const label = element('label', null, opt.disabled ? 'opt dis' : 'opt');
      const radio = element('input');
      radio.type = 'radio';
      radio.name = 'choice';
      radio.value = opt.value;
      radio.disabled = Boolean(opt.disabled);
      radio.checked = !opt.disabled && opt.value === q.default;
      radio.onchange = () => { next.disabled = false; };
      label.append(radio, element('span', opt.label, 't'));
      if (opt.description) label.append(element('span', opt.description, 'd'));
      if (opt.reason) label.append(element('span', opt.reason, 'r'));
      group.append(label);
    }
    value = () => group.querySelector('input:checked')?.value;
    next.disabled = value() == null;
    page.append(group);
  } else {
    const field = element('div', null, 'field');
    const label = element('label', q.prompt || q.title);
    const input = element('input');
    input.id = 'wizard-input';
    label.htmlFor = input.id;
    input.type = q.secret ? 'password' : 'text';
    input.autocomplete = 'off';
    input.spellcheck = false;
    input.value = q.secret ? '' : (q.default || '');
    value = () => input.value;
    field.append(label, input);
    if (q.secret) {
      const show = element('input');
      show.type = 'checkbox';
      show.onchange = () => { input.type = show.checked ? 'text' : 'password'; };
      const toggle = element('label', null, 'switch');
      toggle.append(show, document.createTextNode('Show password'));
      field.append(toggle);
    }
    page.append(field);
  }
  const actions = element('div', null, 'actions');
  actions.append(next);
  if (q.id !== 'usbApps') actions.append(button('Back', () => submit({back:true})));
  actions.append(button('Cancel setup', cancel));
  page.append(actions);
  heading.focus();
}
