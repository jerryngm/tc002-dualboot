const FONT = {
  A:'010101111101101',B:'110101110101110',C:'011100100100011',D:'110101101101110',E:'111100110100111',
  F:'111100110100100',G:'011100101101011',H:'101101111101101',I:'111010010010111',J:'001001001101010',
  K:'101101110101101',L:'100100100100111',M:'101111111101101',N:'110101101101101',O:'010101101101010',
  P:'110101110100100',Q:'010101101110011',R:'110101110101101',S:'011100010001110',T:'111010010010010',
  U:'101101101101111',V:'101101101101010',W:'101101111111101',X:'101101010101101',Y:'101101010010010',
  Z:'111001010100111','0':'111101101101111','1':'010110010010111','2':'110001010100111','3':'110001010001110',
  '4':'101101111001001','5':'111100110001110','6':'011100111101111','7':'111001010010010','8':'111101111101111',
  '9':'111101111001110',' ':'000000000000000','.':'000000000000010',':':'000010000010000','-':'000000111000000',
  '%':'101001010100101','!':'010010010000010','>':'100010001010100','/':'001001010100100'
};
const ICONS = {
  clock:['..####..','.#....#.','#..#...#','#..#...#','#..###.#','#......#','.#....#.','..####..'],
  check:['........','.......#','......##','#....##.','##..##..','.####...','..##....','........'],
  warn:['...##...','...##...','..#..#..','..#..#..','.#.##.#.','.#....#.','#..##..#','########'],
  usb:['..####..','..#..#..','..####..','.######.','.#....#.','.#....#.','.#....#.','.######.'],
  wifi:['........','.######.','#......#','..####..','.#....#.','...##...','...##...','........'],
  cog:['...##...','.#.##.#.','..####..','###..###','###..###','..####..','.#.##.#.','...##...'],
  chip:['.#.#.#..','########','#......#','##.##.##','#......#','##.##.##','########','.#.#.#..'],
  flask:['..####..','...##...','...##...','..#..#..','.#....#.','#.####.#','#.####.#','.######.'],
  info:['...##...','........','..###...','...##...','...##...','...##...','..####..','........']
};
const ICONS16 = {
  // Matches the TC002 Dual-boot Setup app icon: amber USB body + cyan plug with two pin dots.
  dualboot: [
    '................',
    '................',
    '................',
    '................',
    '..aaaaaaaa......',
    '.aaaaaaaaaccccc.',
    '.aaaaaaaaac...c.',
    '.aaaaaaaaac.c.c.',
    '.aaaaaaaaac...c.',
    '.aaaaaaaaac.c.c.',
    '.aaaaaaaaac...c.',
    '.aaaaaaaaaccccc.',
    '..aaaaaaaa......',
    '................',
    '................',
    '................'
  ]
};
const PIXEL_COLORS = { a: 'amber', c: 'cyan', g: 'green', r: 'red' };
/* Panel is 52 × 16 like the TC002: a 16×16 icon (8×8 art at 2×, or native 16×16) on the left,
   two 5-px text lines in the 34 columns to its right, a progress bar on the bottom row. */
const W = 52, H = 16, X0 = 18, AREA = W - X0, LINE_Y = [2, 9];
const cv = document.getElementById('led');
const cx = cv.getContext('2d');
const css = getComputedStyle(document.documentElement);
const C = {
  off: css.getPropertyValue('--led-off').trim(), amber: css.getPropertyValue('--led-amber').trim(),
  green: css.getPropertyValue('--led-green').trim(), red: css.getPropertyValue('--led-red').trim(),
  cyan: css.getPropertyValue('--led-cyan').trim()
};
const reduce = matchMedia('(prefers-reduced-motion: reduce)').matches;
const led = { icon: 'dualboot', iconColor: 'amber', text: 'TC002', sub: 'DUAL-BOOT SETUP', color: 'amber', progress: null, lines: [], hold: 10 };

function textCols(str) {
  const cols = [];
  for (const ch of String(str).toUpperCase()) {
    const g = FONT[ch] || FONT[' '];
    for (let c = 0; c < 3; c++) cols.push([0,1,2,3,4].map(r => g[r * 3 + c] === '1'));
    cols.push([false,false,false,false,false]);
  }
  cols.pop();
  return cols;
}
export function setLED(o) {
  if (!('sub' in o)) o.sub = '';
  Object.assign(led, o);
  const sub = led.sub || (led.progress != null ? Math.round(led.progress * 100) + '%' : '');
  led.lines = [led.text, sub].map(t => ({ cols: textCols(t), off: 0 }));
  led.hold = 10;
  drawLED();
}
function drawLED() {
  const cell = cv.width / W, gap = Math.max(1, Math.round(cell * 0.14));
  cx.fillStyle = '#07090c'; cx.fillRect(0, 0, cv.width, cv.height);
  const lit = new Map();
  const ic16 = ICONS16[led.icon];
  if (ic16) {
    for (let y = 0; y < 16; y++) for (let x = 0; x < 16; x++) {
      const key = PIXEL_COLORS[ic16[y][x]];
      if (key) lit.set(x + ',' + y, C[key]);
    }
  } else {
    const ic = ICONS[led.icon];
    if (ic) for (let y = 0; y < 8; y++) for (let x = 0; x < 8; x++) if (ic[y][x] === '#')
      for (let dy = 0; dy < 2; dy++) for (let dx = 0; dx < 2; dx++) lit.set((x * 2 + dx) + ',' + (y * 2 + dy), C[led.iconColor]);
  }
  led.lines.forEach((ln, li) => {
    const cols = ln.cols, scroll = cols.length > AREA, span = cols.length + 8;
    const start = scroll ? 0 : Math.floor((AREA - cols.length) / 2);
    const color = C[led.color];
    for (let i = 0; i < AREA; i++) {
      const col = scroll ? cols[(ln.off + i) % span] : cols[i - start];
      if (!col) continue;
      for (let r = 0; r < 5; r++) if (col[r]) lit.set((X0 + i) + ',' + (LINE_Y[li] + r), color);
    }
  });
  if (led.progress != null) {
    const n = Math.round(AREA * Math.max(0, Math.min(1, led.progress)));
    for (let i = 0; i < n; i++) lit.set((X0 + i) + ',15', C[led.color]);
  }
  for (let y = 0; y < H; y++) for (let x = 0; x < W; x++) {
    const col = lit.get(x + ',' + y);
    cx.shadowBlur = col ? cell * 0.6 : 0;
    cx.shadowColor = col || 'transparent';
    cx.fillStyle = col || C.off;
    cx.fillRect(x * cell + gap, y * cell + gap, cell - gap * 2, cell - gap * 2);
  }
  cx.shadowBlur = 0;
}
setInterval(() => {
  if (reduce || !led.lines.some(l => l.cols.length > AREA)) return;
  if (led.hold > 0) { led.hold--; return; }
  let wrapped = false;
  led.lines.forEach(l => { if (l.cols.length > AREA) { l.off = (l.off + 1) % (l.cols.length + 8); if (l.off === 0) wrapped = true; } });
  if (wrapped) led.hold = 10;
  drawLED();
}, 95);


export function paintIcons() {
  document.querySelectorAll('canvas[data-icon]').forEach(c => {
    const g = c.getContext('2d'), ic = ICONS[c.dataset.icon];
    g.clearRect(0, 0, 8, 8); g.fillStyle = C.amber;
    for (let y = 0; y < 8; y++) for (let x = 0; x < 8; x++) if (ic[y][x] === '#') g.fillRect(x, y, 1, 1);
  });
}
