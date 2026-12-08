import {button, element, setupHeader} from '../prompts.js';

function debugLogButton(ui, status) {
  return button('Save debug log', async () => {
    try { status.textContent = 'Saved ' + await ui.run('setup.log', {}); }
    catch (error) { status.textContent = error.message; }
  });
}

export function renderSetupDone(root, steps, ui, volume) {
  const section = element('div', null, 'section');
  const list = element('ol', null, 'stack');
  for (const step of steps) list.append(element('li', step));
  section.append(element('h2', 'What happens next', 'label'), list);
  const status = element('p');
  status.setAttribute('role', 'status');
  const actions = element('div', null, 'actions');
  const eject = button('Eject drive', async () => {
    const manual = 'Use Eject beside TC002BOOT in Finder or Files, or Safely Remove Hardware in Windows, and wait for the drive to disappear before unplugging it.';
    if (!volume) { status.textContent = manual; return; }
    eject.disabled = true;
    try { status.textContent = await ui.run('drive.eject', {volume}); }
    catch (error) {
      eject.disabled = false;
      status.textContent = error.message + ' ' + manual;
    }
  }, 'primary');
  actions.append(eject, debugLogButton(ui, status), button('Start over', () => renderSetup(root, 'setup', ui)));
  root.replaceChildren(setupHeader('Your drive is ready', 'Eject the drive and move it to the clock. The clock applies your settings on its next USB boot.'), section, actions, status);
}

export async function renderSetup(root, route, ui) {
  const panel = element('div', null, 'stack');
  root.replaceChildren(panel);
  panel.append(setupHeader('Choose apps for the USB drive', 'Insert the drive with the current TC002 USB image and wait for TC002BOOT to mount.'));
  const volumeLabel = element('label', 'Mounted TC002BOOT drive');
  const select = element('select');
  select.id = 'setup-volume';
  volumeLabel.htmlFor = select.id;
  const field = element('div', null, 'field');
  field.append(volumeLabel, select);
  const status = element('p', null, 'muted');
  status.setAttribute('role', 'status');
  const experimental = element('input');
  experimental.type = 'checkbox';
  const toggle = element('label', null, 'switch');
  toggle.append(experimental, document.createTextNode('Show experimental options'));
  const web = element('select');
  web.id = 'setup-web-update';
  web.append(new Option('Keep current setting', ''), new Option('Disable web updates', 'off'));
  const webLabel = element('label', 'AWTRIX web updates');
  webLabel.htmlFor = web.id;
  const advanced = element('div', null, 'field');
  const danger = element('div', null, 'callout danger');
  danger.append(element('b', 'Unsigned updates', 'tag'), element('p', 'AWTRIX update files are unsigned and this project does not review them. With LAN login off, anyone on your network can install a release that runs as root.'));
  advanced.append(webLabel, web, danger);
  danger.hidden = true;
  web.onchange = () => { danger.hidden = web.value !== 'on'; };
  experimental.onchange = () => {
    if (experimental.checked) web.add(new Option('Enable unsigned web updates', 'on'));
    else web.querySelector('option[value="on"]')?.remove();
    web.onchange();
  };
  const links = element('div', null, 'actions');
  const showWriter = () => links.replaceChildren(button('Prepare a USB drive', () => ui.navigate('writer')));
  async function refresh() {
    const written = sessionStorage.getItem('tc002-setup-volume');
    sessionStorage.removeItem('tc002-setup-volume');
    const previous = written || select.value;
    status.textContent = 'Checking mounted drives…';
    start.disabled = refreshButton.disabled = true;
    select.replaceChildren();
    links.replaceChildren();
    try {
      const volumes = await ui.run('setup.volumes', {});
      const issues = [];
      for (const {path, problem} of volumes) {
        const option = new Option(path, path);
        option.disabled = Boolean(problem);
        select.append(option);
        if (problem) issues.push(path + ' — ' + problem);
      }
      const ready = volumes.find(v => !v.problem && v.path === previous) || volumes.find(v => !v.problem);
      if (ready) select.value = ready.path;
      start.disabled = !ready;
      status.textContent = issues.join('\n') || (ready ? '' : 'No mounted TC002BOOT drive found.');
      if (issues.length || !ready) showWriter();
    } catch (error) { status.textContent = error.message; }
    finally { refreshButton.disabled = false; }
  }
  const refreshButton = button('Refresh drives', refresh);
  async function run() {
    start.disabled = refreshButton.disabled = true;
    const args = {volume: select.value, experimental: experimental.checked, webUpdate: web.value};
    const staging = element('div', null, 'stack');
    staging.append(setupHeader('Setting up the USB drive', args.volume));
    root.replaceChildren(staging);
    try {
      const result = await ui.run('setup.run', args);
      renderSetupDone(root, result, ui, args.volume);
    } catch (error) {
      root.replaceChildren(panel);
      status.textContent = error.message;
      links.replaceChildren();
      if (error.message.includes('current USB image')) showWriter();
      links.append(debugLogButton(ui, status));
    } finally { start.disabled = refreshButton.disabled = false; }
  }
  const start = button('Choose apps and settings', run, 'primary');
  const actions = element('div', null, 'actions');
  actions.append(start, refreshButton);
  panel.append(field, toggle, advanced, actions, status, links);
  await refresh();
}
