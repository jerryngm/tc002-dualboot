import {paintIcons} from '../display.js';

const benefits = [
  ['chip', 'Spares the built-in flash', 'The clock’s 32 MB flash chip is soldered to the board and wears with each write. In USB mode, app data, logs and settings go to the USB drive. The built-in system is mounted read-only.', 'Internal flash is read-only in USB mode'],
  ['usb', 'Much more space', 'Stock firmware has 8 MB for all your data. The USB system gives apps, icons, animations, sounds and files the rest of the drive.', '8 MB → remaining drive space (ext4)'],
  ['cog', 'More memory for apps', 'The USB system frees 16 MB of RAM that stock firmware reserves for media and adds 16 MB of compressed swap (zram).', '~33 MB → ~49 MB + 16 MB zram'],
  ['check', 'Keep the stock firmware', 'Unplug the USB drive to start Ulanzi’s original system and use its app.', 'Unplugged = stock boot'],
  ['warn', 'Safe to experiment', 'The clock tries a new app or update once and keeps it if it starts correctly. If the USB system fails to start twice, the clock falls back to stock.', 'Trial boot and automatic rollback'],
  ['wifi', 'Switch from your phone', 'The boot switcher lets you choose stock or a USB app from a browser on your network. The drive can stay plugged in.', 'http://&lt;clock-ip&gt;:8088'],
  ['info', 'Login and tools included', 'SSH login lets you manage the clock over Wi-Fi. The USB system supports ext4 and overlay file systems.', 'Dropbear SSH on port 22'],
  ['flask', 'Back to clean in one step', 'In the default Clean mode, changes to the system layer reset on every boot. App data and settings stay on the drive.', 'Clean mode resets the system layer on boot']
];

function benefitCards() {
  return `<div class="benefits">${benefits.map(([icon, title, description, fact]) => `
    <div class="benefit">
      <canvas width="8" height="8" data-icon="${icon}" aria-hidden="true"></canvas>
      <h3>${title}</h3><p>${description}</p><span class="fact">${fact}</span>
    </div>`).join('')}</div>`;
}

function heading(eyebrow, title, lede) {
  return `<header><p class="eyebrow">${eyebrow}</p><h1>${title}</h1><p class="lede">${lede}</p></header>`;
}

function callout(kind, title, content) {
  return `<div class="callout ${kind}"><span class="tag">${title}</span><div>${content}</div></div>`;
}

function home() {
  return `
    ${heading('Welcome', 'Set up your TC002 clock', 'Dual-boot lets your TC002 start a second system from a USB drive while keeping its original firmware. Plug the drive in and the clock runs your chosen app from USB; take it out and the clock starts exactly as before. This app sets it up and backs up everything it changes.')}
    <section class="section" aria-labelledby="why"><h2 id="why">Why dual-boot?</h2>
      ${benefitCards()}
      <p class="muted">Figures are for the TC002 (SigmaStar SSD210, dual Cortex-A7, 64 MB RAM, 32 MB flash). <a class="link" href="#how">How it works</a></p>
    </section>
    <h2>What do you want to do?</h2>
    <div class="journeys">
      <article class="card lead">
        <span class="badge info">Recommended</span>
        <h2>First-time setup</h2>
        <p class="muted">For a clock still on its stock firmware.</p>
        <ol><li>Install dual-boot on the clock over Wi-Fi</li><li>Prepare the USB drive</li><li>Choose USB apps</li></ol>
        <div class="foot"><a class="btn primary" href="#install">Start setup</a></div>
      </article>
      <article class="card">
        <h2>Change USB apps</h2>
        <p class="muted">Add AWTRIX NG or Atomicstack, change the default app, or stage Wi-Fi settings and an SSH key on a prepared drive.</p>
        <div class="foot"><a class="btn" href="#setup">Choose apps</a></div>
      </article>
      <article class="card">
        <h2>Maintenance</h2>
        <p class="muted">Back up the clock, toggle the extra 16 MB RAM, update the boot helper, set the switcher password, or recover.</p>
        <div class="foot"><a class="btn" href="#maintenance">Open maintenance</a></div>
      </article>
      ${usbCableCard()}
    </div>
    ${callout('info', 'Before you start', `<ul><li>Connect your clock to Wi-Fi and find its IP address.</li><li>Keep the clock on its powered dock throughout installation.</li><li>Have a USB drive you can erase. 8 GB or more is recommended.</li></ul>`)}
    <div class="row"><a class="link" href="#res">Experimental: install Atomicstack on the clock’s internal storage</a></div>`;
}

function usbCableCard() {
  return `<article class="card disabled" aria-disabled="true">
    <span class="badge mute">Future update</span>
    <h2>Connect by USB cable</h2>
    <p class="muted">Install without Wi-Fi by plugging the clock into this computer. Coming in a future update.</p>
  </article>`;
}

export function switcher() {
  return `<div class="sw-wrap">
    <div class="stack">
      <p class="prose">The boot switcher runs on the clock. Open it from a browser on your network at <code>http://&lt;clock-ip&gt;:8088</code> to choose what the clock starts next.</p>
      <ul class="flow">
        <li><span><b>Boot stock</b> restarts to Ulanzi’s original firmware. The drive stays plugged in, and the switcher stays reachable.</span></li>
        <li><span><b>Boot USB</b> restarts to the USB system with the selected app. The switcher offers only apps installed on the drive.</span></li>
        <li><span>The page shows the current mode, USB app, uptime and free memory. It also reports if an app update was rolled back.</span></li>
        <li><span>The first person to open the switcher sets a password under <b>Claim clock</b>. You can set it first from <a class="link" href="#maintenance">Maintenance</a>.</span></li>
      </ul>
      ${callout('tip', 'If you forget the password', 'Plug the USB drive into this computer and set a new password in <a class="link" href="#maintenance">Maintenance</a>. Anyone holding the drive can do this, so keep it somewhere safe.')}
    </div>
    <figure class="sw-phone" aria-label="Example boot switcher layout">
      <div class="url">http://&lt;clock-ip&gt;:8088</div>
      <div class="pg"><h4>TC002 boot switcher</h4>
        <dl><dt>Running</dt><dd>Current boot mode</dd><dt>USB app</dt><dd>Running app</dd><dt>Memory</dt><dd>Free memory</dd><dt>Uptime</dt><dd>Time since boot</dd></dl>
        <div class="b"><button type="button" disabled>Boot stock</button><button type="button" disabled>Boot USB · AWTRIX NG</button><button type="button" disabled>Boot USB · Atomicstack</button></div>
      </div>
    </figure>
  </div>`;
}

export function ram() {
  const stock = [['use', 33, 'apps ~33 MB'], ['res', 24, 'media buffer 24 MB'], ['res', 7, 'other']];
  const unlocked = [['use', 33, '~33 MB'], ['gain', 16, '+16 MB'], ['res', 8, '8 MB'], ['res', 7, 'other']];
  const row = (label, segments) => `<div class="ram-row"><span>${label}</span><div class="ram-bar">${segments.map(([kind, size, text]) => `<i class="${kind}" data-ram-size="${size}">${text}</i>`).join('')}</div></div>`;
  return `
    <div class="ram">
      ${row('Stock firmware', [...stock, ['pad', 16, '']])}
      ${row('Stock + unlock', [...unlocked, ['pad', 16, '']])}
      ${row('<b>USB system</b>', [...unlocked, ['zram', 16, 'zram 16 MB']])}
      <div class="ram-key"><span><i class="use"></i>Usable by apps</span><span><i class="gain"></i>Freed by the unlock</span><span><i class="res"></i>Reserved for the media buffer, kernel and display</span><span><i class="zram"></i>Compressed swap</span></div>
    </div>
    <div class="prose stack">
      <p>The TC002 has 64 MB of RAM. Stock firmware sets aside a 24 MB media buffer (<code>mma_heap</code>), leaving about 33 MB for apps. The unlock shrinks that buffer to 8 MB, so apps get about 49 MB.</p>
      <p>The size lives in one line of the boot settings stored in the first flash block. The USB system passes its own boot settings, so it always gets the extra memory with no write to the clock. For stock mode, this app edits only that value, keeps the rest of the line, backs up the block first and reads it back after writing.</p>
    </div>`;
}

function how() {
  return `
    ${heading('Guide', 'How dual-boot works', 'See what the clock starts, how to switch systems and where the extra memory comes from.')}
    <section class="section"><h2>What starts when</h2>
      <div class="table-wrap"><table><thead><tr><th scope="col">Situation</th><th scope="col">What the clock starts</th></tr></thead><tbody>
        <tr><td>No USB drive plugged in</td><td>Original Ulanzi firmware</td></tr>
        <tr><td>Prepared drive plugged in</td><td>The USB system with your default app (AWTRIX NG, Atomicstack or the stock interface)</td></tr>
        <tr><td>You chose Boot stock in the switcher</td><td>Original firmware, with the drive still plugged in</td></tr>
        <tr><td>The USB system fails to start twice</td><td>Original firmware, automatically. A watchdog restarts the clock if startup hangs for 45 seconds.</td></tr>
      </tbody></table></div>
      <p class="muted">Installing dual-boot updates the boot settings and adds a small boot helper. Ulanzi’s original kernel, system and interface stay in place.</p>
    </section>
    <section class="section"><h2>The boot switcher</h2>${switcher()}</section>
    <section class="section"><h2>Extra RAM</h2>${ram()}</section>
    <section class="section"><h2>Why use the USB system</h2>${benefitCards()}</section>
    <div class="actions"><a class="btn primary" href="#install">Start first-time setup</a></div>`;
}

const screens = {home, how};

export function renderJourney(section, route) {
  section.innerHTML = screens[route]();
  paintIcons(section);
}
