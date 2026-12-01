// The BothyBox mark (the Cube) lives in two SVGs, a React component and four PNGs. This is what stops them becoming
// different logos.
//
//   1. SAME PATHS. favicon.svg, icon-maskable.svg and components/Brand.tsx carry the same four paths, character for
//      character, and Brand.tsx paints them from the theme.
//   2. RASTERS. Each committed PNG is decoded and the bounding boxes of its lid and its lit face are compared with
//      what its source SVG predicts, which catches a hand-edited or stale raster without a browser or a build.
//   3. SINGULAR. No other file under the app's source or scripts may carry the mark's paths. A generator holding its
//      own copy of an older mark once offered to write it over three shipped icons.
//
// Everything here reads the source tree. No build, no browser, no network.
import { readFileSync, existsSync, readdirSync, statSync } from 'node:fs';
import { join, dirname, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import { inflateSync } from 'node:zlib';

const HERE = dirname(fileURLToPath(import.meta.url));
const WEB = join(HERE, '..', 'web');
const PUBLIC = join(WEB, 'public');
const SRC = join(WEB, 'src');
const REPO = join(HERE, '..', '..', '..');

let fails = 0;
const check = (label, ok, detail = '') => {
  if (!ok) fails++;
  console.log(`${ok ? 'PASS' : 'FAIL'}  ${label.padEnd(54)} ${detail}`);
};
// ── reading the three files ──────────────────────────────────────────────────
//
// COMMENTS ARE STRIPPED FIRST, in every language here. A check that can be
// satisfied by a comment is a check that reads the prose about the code instead
// of the code, and this repo has shipped that mistake twice. It also means a
// mutation planted in a comment is a NO-OP rather than a false positive in
// scripts/checks/mutants.sh - so the rows there are anchored on markup and on
// executable lines, never on prose.
const stripXml = (s) => s.replace(/<!--[\s\S]*?-->/g, '');
const stripJs = (s) => s.replace(/\/\*[\s\S]*?\*\//g, '').replace(/^[ \t]*\/\/.*$/gm, '');

const favicon = stripXml(readFileSync(join(PUBLIC, 'favicon.svg'), 'utf8'));
const maskable = stripXml(readFileSync(join(PUBLIC, 'icon-maskable.svg'), 'utf8'));
const brand = stripJs(readFileSync(join(SRC, 'components', 'Brand.tsx'), 'utf8'));
const indexCss = readFileSync(join(SRC, 'index.css'), 'utf8');

const attr = (tag, name) => (tag.match(new RegExp(`\\b${name}\\s*=\\s*"([^"]*)"`)) || [])[1];
const ds = (s) => [...s.matchAll(/<path\b[^>]*>/g)].map((m) => attr(m[0], 'd'));
const constant = (name) => (brand.match(new RegExp(`const ${name} = '([^']+)'`)) || [])[1];

// ── 1. one set of paths ──────────────────────────────────────────────────────
console.log('── one mark: the same paths everywhere ──────────────────');
const [letterL, letterR, left, right, lid] = ds(favicon);
check('the favicon draws two letters, two faces and a lid', ds(favicon).length === 5 && letterL === letterR);
check('the maskable holds favicon.svg\'s paths, character for character', ds(maskable).join('|') === ds(favicon).join('|'));
for (const [name, d] of [['LID', lid], ['LEFT', left], ['RIGHT', right], ['LETTER', letterL]]) {
  check(`Brand.tsx's ${name} is the favicon's`, !!d && constant(name) === d);
}
check('the canvas is the 64-unit box everywhere',
  [favicon, maskable, brand].every((s) => s.includes('viewBox="0 0 64 64"')));
check('the component accents exactly the lid', (brand.match(/className="brand-lid"/g) || []).length === 1
  && /className="brand-lid" d=\{LID\}/.test(brand));
check('the accent comes from the token', /\.brand-lid\s*\{\s*fill:\s*var\(--brand\)\s*;?\s*\}/.test(indexCss));
check('the component takes its colour from the theme, never a literal',
  !/#[0-9a-f]{3,8}\b/i.test(brand), 'currentColor + var(--brand)');

// The brand's three colours (BothyBox/.github brand/README.md). Literals on purpose: a static asset has no theme.
console.log();
for (const [what, v] of [['ink tile', '#09090c'], ['paper faces', '#f3f2ee'], ['amber lid', '#ffd58a']]) {
  check(`both SVGs use the ${what}`, favicon.includes(v) && maskable.includes(v), v);
}

const tf = attr((maskable.match(/<g\b[^>]*transform[^>]*>/) || [''])[0], 'transform') || '';
const m = tf.match(/^translate\(([\d.]+) ([\d.]+)\) scale\(([\d.]+)\)$/);
check('the maskable is one centred scale', !!m && Math.abs(32 * (1 - +m?.[3]) - +m?.[1]) < 1e-9 && m[1] === m[2], tf);
const SCALE = m ? +m[3] : NaN;
// Android crops to the centred circle of 80% diameter: radius 25.6 on this grid. The cube's furthest corner is (56, 18).
check('the scaled mark fits Android\'s 80% safe circle', Math.hypot(24, 14) * SCALE <= 25.6,
  `${(Math.hypot(24, 14) * SCALE).toFixed(2)} of 25.6`);
check('the favicon tile is rounded and the maskable is full bleed',
  /<rect[^>]*class="rim"[^>]*rx="13\.25"/.test(favicon) && !/<rect[^>]*\brx=/.test(maskable));

// ── the committed rasters ────────────────────────────────────────────────────
//
// Decoded, not trusted. A PNG is the one artefact here that no reviewer can read
// and no diff can show, so it is the one most worth measuring - and "re-run the
// generator and compare bytes" cannot be the answer, because the generator needs
// a browser and a minute, so nobody runs it and the claim rots. Measuring the
// mark inside the file needs neither.
function decodePng(buf) {
  if (buf.readUInt32BE(0) !== 0x89504e47) throw new Error('not a PNG');
  let i = 8, idat = [], hdr = null;
  while (i < buf.length) {
    const len = buf.readUInt32BE(i), tag = buf.toString('latin1', i + 4, i + 8);
    if (tag === 'IHDR') hdr = { w: buf.readUInt32BE(i + 8), h: buf.readUInt32BE(i + 12), depth: buf[i + 16], ctype: buf[i + 17], interlace: buf[i + 20] };
    if (tag === 'IDAT') idat.push(buf.subarray(i + 8, i + 8 + len));
    i += 12 + len;
  }
  if (hdr.depth !== 8 || hdr.interlace !== 0) throw new Error(`unsupported PNG: depth ${hdr.depth}, interlace ${hdr.interlace}`);
  const nch = { 0: 1, 2: 3, 4: 2, 6: 4 }[hdr.ctype];
  if (!nch) throw new Error(`unsupported colour type ${hdr.ctype}`);
  const raw = inflateSync(Buffer.concat(idat));
  const stride = hdr.w * nch, px = Buffer.alloc(hdr.h * stride);
  let p = 0, prev = Buffer.alloc(stride);
  for (let y = 0; y < hdr.h; y++) {
    const ft = raw[p++];
    const line = Buffer.from(raw.subarray(p, p + stride)); p += stride;
    for (let x = 0; x < stride; x++) {
      const a = x >= nch ? line[x - nch] : 0, b = prev[x], c = x >= nch ? prev[x - nch] : 0;
      if (ft === 1) line[x] = (line[x] + a) & 255;
      else if (ft === 2) line[x] = (line[x] + b) & 255;
      else if (ft === 3) line[x] = (line[x] + ((a + b) >> 1)) & 255;
      else if (ft === 4) {
        const pa = Math.abs(b - c), pb = Math.abs(a - c), pc = Math.abs(a + b - 2 * c);
        line[x] = (line[x] + (pa <= pb && pa <= pc ? a : pb <= pc ? b : c)) & 255;
      } else if (ft !== 0) throw new Error(`unknown filter ${ft}`);
    }
    line.copy(px, y * stride); prev = line;
  }
  return { ...hdr, nch, px, stride };
}

// A box around every pixel the predicate accepts. The predicates are deliberately
// loose - "clearly white", "clearly blue" - because an antialiased edge is a
// gradient, and a tight predicate would measure the threshold rather than the art.
function bbox(img, want) {
  let x0 = 1e9, y0 = 1e9, x1 = -1, y1 = -1;
  for (let y = 0; y < img.h; y++) {
    for (let x = 0; x < img.w; x++) {
      const i = y * img.stride + x * img.nch;
      const a = img.nch === 4 ? img.px[i + 3] : 255;
      if (a < 128) continue;
      if (!want(img.px[i], img.px[i + 1], img.px[i + 2])) continue;
      if (x < x0) x0 = x; if (x > x1) x1 = x;
      if (y < y0) y0 = y; if (y > y1) y1 = y;
    }
  }
  return { x0, y0, x1, y1 };
}
const FACE = (r, g, b) => r > 225 && g > 225 && b > 220;
const LIDC = (r, g, b) => r > 225 && g > 180 && b < 175;

// (file, source, pixel size). The same table as scripts/gen-icons.py's JOBS and
// as the one in logo-and-app-icons.md - which is itself a thing worth checking,
// so it is checked below rather than just written down three times.
const RASTERS = [
  ['icon-192.png', 'favicon.svg', 192],
  ['icon-512.png', 'favicon.svg', 512],
  ['icon-maskable-512.png', 'icon-maskable.svg', 512],
  ['apple-touch-icon.png', 'icon-maskable.svg', 180],
];

// What each source predicts, in 64-unit space: the lid's box and the lit face's box.
const map = (e, k) => ({ x0: 32 + (e.x0 - 32) * k, x1: 32 + (e.x1 - 32) * k, y0: 32 + (e.y0 - 32) * k, y1: 32 + (e.y1 - 32) * k });
const LID_BOX = { x0: 8, x1: 56, y0: 6, y1: 30 };
const FACE_BOX = { x0: 8, x1: 32, y0: 18, y1: 58 };
const PREDICT = {
  'favicon.svg': { face: FACE_BOX, lid: LID_BOX, rounded: true },
  'icon-maskable.svg': { face: map(FACE_BOX, SCALE), lid: map(LID_BOX, SCALE), rounded: false },
};

console.log('\n── every committed PNG still is that SVG ────────────────');
for (const [name, src, size] of RASTERS) {
  const f = join(PUBLIC, name);
  if (!existsSync(f)) { check(`${name} exists`, false, 'missing'); continue; }
  let img;
  try { img = decodePng(readFileSync(f)); }
  catch (e) { check(`${name} decodes`, false, e.message); continue; }
  const p = PREDICT[src];
  console.log(`\n  ${name}  <- ${src}   ${img.w}x${img.h}, colour type ${img.ctype}`);
  check('    the declared pixel size', img.w === size && img.h === size, `${img.w}x${img.h} of ${size}`);

  // A rounded source must leave its corner see-through, a full-bleed source must
  // paint it. apple-touch-icon.png is the one that got this wrong: it was the
  // rounded tile, so iOS rounded it a second time and the mark sat visibly inset.
  const corner = (() => { const i = 0; return { a: img.nch === 4 ? img.px[i + 3] : 255, rgb: [img.px[i], img.px[i + 1], img.px[i + 2]] }; })();
  check(p.rounded ? '    the tile\'s corner is see-through' : '    the art is full bleed to the corner',
    p.rounded ? corner.a < 128 : corner.a === 255, `alpha ${corner.a}`);

  // Bounding boxes, in device pixels, against what the SVG says they should be.
  // TOLERANCE IS 2px, and it is about the measurement rather than about the art:
  // an antialiased edge reaches the predicate a fraction of a pixel inside the
  // geometry, and at 180px one 64-grid unit is 2.8px - so 2px is under a unit,
  // nowhere near enough to hide a moved coordinate and more than enough for a
  // renderer's edge rule.
  const TOL = 2;
  for (const [what, want, pred] of [['lit face', p.face, FACE], ['lid', p.lid, LIDC]]) {
    const got = bbox(img, pred);
    const px = (u) => (u * size) / 64;
    const d = [Math.abs(got.x0 - px(want.x0)), Math.abs(got.x1 + 1 - px(want.x1)),
               Math.abs(got.y0 - px(want.y0)), Math.abs(got.y1 + 1 - px(want.y1))];
    check(`    the ${what} sits where ${src} puts it`, Math.max(...d) <= TOL,
      `off by ${Math.max(...d).toFixed(2)}px of ${TOL} (box ${got.x0},${got.y0}..${got.x1},${got.y1})`);
  }
}

// The manifest and index.html must point at what exists, and the generator's job
// table must be this one. Three lists of the same four files is three chances to
// disagree.
console.log('\n── the manifest, the page and the generator agree ───────');
const manifest = JSON.parse(readFileSync(join(PUBLIC, 'site.webmanifest'), 'utf8'));
for (const icon of manifest.icons) {
  const f = icon.src.replace(/^\//, '');
  const there = existsSync(join(PUBLIC, f));
  check(`the manifest's ${f} exists`, there);
  // And is the size it says it is. A manifest that declares 512x512 over a
  // 256px file is not a broken build - the installer takes the declaration, not
  // the pixels, and the icon is simply upscaled on somebody's home screen.
  if (there && f.endsWith('.png')) {
    const img = decodePng(readFileSync(join(PUBLIC, f)));
    check(`  ...and really is ${icon.sizes}`, icon.sizes === `${img.w}x${img.h}`, `${img.w}x${img.h}`);
  }
}
check('the manifest\'s colours are the app\'s dark background',
  manifest.background_color === '#09090c' && manifest.theme_color === '#09090c',
  `${manifest.background_color} / ${manifest.theme_color}`);
const html = readFileSync(join(WEB, 'index.html'), 'utf8');
for (const m of html.matchAll(/(?:href)="\/([\w.-]+\.(?:svg|png|webmanifest))"/g)) {
  check(`index.html's ${m[1]} exists`, existsSync(join(PUBLIC, m[1])));
}
const gen = readFileSync(join(REPO, 'scripts', 'gen-icons.py'), 'utf8');
for (const [name, src] of RASTERS) {
  check(`the generator makes ${name} from ${src}`,
    new RegExp(`\\("${src}",\\s*"${name}"`).test(gen));
}

// ── 4. nobody else holds a copy of the coordinates ───────────────────────────
//
// THE ONE THAT WOULD HAVE CAUGHT THE DELETED GENERATOR. It is not enough to make
// the three files agree: the failure here was a FOURTH file that nothing in the
// repo mentioned, quietly holding a mark of its own and offering to write it over
// three live icons. A rule phrased as "these three must match" has nothing to say
// about a file it has never heard of; this one is phrased the other way round.
console.log('\n── no fourth copy of the mark ───────────────────────────');
// The check itself reads the paths from favicon.svg, so only the mutation harness, which must quote one to plant a
// change, is allowed a copy besides the three files that draw the mark.
const ALLOWED = new Set(['apps/bothy-web/web/public/favicon.svg',
  'apps/bothy-web/web/public/icon-maskable.svg',
  'apps/bothy-web/web/src/components/Brand.tsx',
  'scripts/checks/mutants.sh']);
const SCAN = [join(SRC), join(WEB, 'scripts'), join(WEB, 'public'), join(REPO, 'scripts')];
const EXT = /\.(tsx?|mjs|js|py|svg|sh)$/;
const walk = (d, out = []) => {
  if (!existsSync(d)) return out;
  for (const e of readdirSync(d)) {
    const f = join(d, e);
    if (e === 'node_modules' || e.startsWith('.')) continue;
    if (statSync(f).isDirectory()) walk(f, out);
    else if (EXT.test(e)) out.push(f);
  }
  return out;
};
const culprits = [];
for (const f of new Set(SCAN.flatMap((d) => walk(d)))) {
  const rel = relative(REPO, f).split('\\').join('/');
  if (ALLOWED.has(rel)) continue;
  const text = /\.(tsx?|mjs|js)$/.test(f) ? stripJs(readFileSync(f, 'utf8'))
    : /\.svg$/.test(f) ? stripXml(readFileSync(f, 'utf8'))
      : readFileSync(f, 'utf8').replace(/^\s*#.*$/gm, '').replace(/"""[\s\S]*?"""/g, '');
  // The lid, a face, or the letter: any one of them verbatim is a copy of the mark.
  const hit = [lid, left, right, letterL].filter((d) => d && text.includes(d));
  if (hit.length) culprits.push(rel);
}
check('only the two SVGs and Brand.tsx carry the mark\'s paths',
  culprits.length === 0, culprits.join('; ') || 'nothing else does');

console.log();
console.log(fails ? `${fails} check(s) FAILED` : 'all pass');
process.exit(fails ? 1 : 0);
