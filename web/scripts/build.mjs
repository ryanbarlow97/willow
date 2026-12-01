// Builds the reference documentation's web assets into Documentation/assets,
// which the Go binaries embed. Run with `npm run build` after changing
// anything under web/, the docs templates, or the topic icons in
// Documentation/docs.go.
//
// The reference is plain server-rendered HTML with system fonts. Its front
// end is:
//   docs.js     a few kilobytes of behaviour (search, menus, copy, keys)
//   theme.js    applies the saved light/dark choice before first paint
//   tokens.css  Material 3 colour roles generated from the willow seed
//   fonts.css   the Material Symbols icon font, subset to the icons used
// docs.css, beside them, is written by hand. `willow-docs build` writes a
// static site, so the assets must work with no server behind them.
import {build} from 'esbuild';
import {mkdir, writeFile, unlink, readFile, readdir} from 'node:fs/promises';
import {fileURLToPath} from 'node:url';
import path from 'node:path';
import {createHash} from 'node:crypto';
import subsetFont from 'subset-font';

const here = path.dirname(fileURLToPath(import.meta.url));
const web = path.resolve(here, '..');
const nm = path.join(web, 'node_modules');
const docs = path.resolve(web, '../Documentation');
const out = path.join(docs, 'assets');

await mkdir(path.join(out, 'fonts'), {recursive: true});

// 1. Behaviour and theme bootstrap.
const script = (entry, outfile, target) => build({
  entryPoints: [path.join(web, 'src', entry)],
  bundle: true, minify: true, format: 'iife', target,
  outfile, logLevel: 'warning',
});
await script('docs.js', path.join(out, 'docs.js'), 'es2021');
await script('docs-theme.js', path.join(out, 'theme.js'), 'es2019');

// 2. Colour tokens from the seed (bundled first: the colour library uses
// extensionless ESM imports that only a bundler resolves).
const tmp = path.join(web, 'node_modules/.cache/willow-tokens.mjs');
await build({
  entryPoints: [path.join(here, 'tokens.mjs')], bundle: true, platform: 'node',
  format: 'esm', outfile: tmp, logLevel: 'warning',
});
const {tokensCSS} = await import(tmp + '?t=' + Date.now());
await writeFile(path.join(out, 'tokens.css'), tokensCSS());
await unlink(tmp);

// 3. Material Symbols, cut down to the icons the reference uses. Names are
// collected from every <i class="icon"> in the templates, every "icon"
// argument passed to a template, and the icon names in docs.go (topic icons
// and generated markup). EXTRA_ICONS are for servers built on Willow, which
// add topics and a header link of their own (docs.Extra) but are served this
// font.
const EXTRA_ICONS = ['forest', 'home', 'login', 'key', 'shield_person', 'science'];
const word = /[a-z][a-z0-9_]+/g;
const names = new Set(EXTRA_ICONS);
for (const f of await readdir(path.join(docs, 'templates'))) {
  const html = await readFile(path.join(docs, 'templates', f), 'utf8');
  for (const m of html.matchAll(/<i class="icon[^"]*"[^>]*>([\s\S]*?)<\/i>/g)) {
    for (const w of m[1].matchAll(word)) names.add(w[0]);
  }
  for (const m of html.matchAll(/(?:"icon" |\{\{icon |\(item "[^"]*" )"([a-z0-9_]+)"/g)) names.add(m[1]);
}
const docsGo = await readFile(path.join(docs, 'docs.go'), 'utf8');
for (const m of docsGo.matchAll(/\{"[^"]+", "([a-z][a-z0-9_]+)", \[\]string/g)) names.add(m[1]);
for (const m of docsGo.matchAll(/<i class="icon[^"]*"[^>]*>([a-z][a-z0-9_]+)<\/i>/g)) names.add(m[1]);

// Icon ligatures are built from the letters a-z, so subsetting by text would
// keep every ligature. Instead each name is mapped to the private-use
// codepoint of the same glyph (shaping the name with HarfBuzz finds the
// glyph; the font's character map gives its codepoint) and only those
// codepoints are kept. Pages render icons by codepoint (docs.go).
const full = await readFile(path.join(nm, 'material-symbols/material-symbols-outlined.woff2'));
const hb = await import('harfbuzzjs');
const fontverter = (await import('fontverter')).default;
const sfnt = await fontverter.convert(full, 'sfnt'); // HarfBuzz reads TrueType/OpenType, not WOFF2
const face = new hb.Face(new hb.Blob(sfnt));
const font = new hb.Font(face);
const byGlyph = new Map();
for (const u of face.collectUnicodes()) {
  if (u < 0xe000) continue;
  const g = font.nominalGlyph(u);
  if (g && !byGlyph.has(g)) byGlyph.set(g, u);
}

// Words that are not icon names (template keywords caught by the scan) do not
// shape to a single icon glyph and are skipped; a Go test checks that every
// icon on every rendered page has a codepoint.
const icons = {};
for (const name of [...names].sort()) {
  const buf = new hb.Buffer();
  buf.addText(name);
  buf.guessSegmentProperties();
  hb.shape(font, buf);
  const glyphs = buf.getGlyphInfos();
  const cp = glyphs.length === 1 ? byGlyph.get(glyphs[0].codepoint) : undefined;
  if (cp) icons[name] = cp.toString(16);
}
const codepoints = Object.values(icons).map((h) => String.fromCodePoint(parseInt(h, 16))).join('');
const subset = await subsetFont(full, codepoints, {targetFormat: 'woff2'});
await writeFile(path.join(out, 'fonts', 'material-symbols-outlined.woff2'), subset);
await writeFile(path.join(out, 'icons.json'), JSON.stringify(icons, null, 1) + '\n');
console.log(`Material Symbols: ${Object.keys(icons).length} icons, ${(full.length / 1024).toFixed(0)} KB -> ${(subset.length / 1024).toFixed(1)} KB`);

// The font URL carries a hash of the file, so a new subset is never served
// from a stale cache.
const v = createHash('sha256').update(subset).digest('hex').slice(0, 12);
await writeFile(path.join(out, 'fonts.css'), `/* Generated by web/scripts/build.mjs. Do not edit. */
@font-face {
  font-family: 'Material Symbols Outlined';
  font-style: normal;
  font-weight: 100 700;
  font-display: block;
  src: url(fonts/material-symbols-outlined.woff2?v=${v}) format('woff2');
}
`);
console.log('Docs assets written to', path.relative(process.cwd(), out));
