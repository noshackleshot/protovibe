// Сборка карты версий: один JS и один CSS в internal/server/static плюс тексты лицензий вошедших пакетов.
// Кроме этих трёх файлов в static/ ничего писать нельзя: go:embed static/* заберёт в бинарь всё.
import { build } from 'esbuild';
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const out = join(here, '..', '..', 'internal', 'server', 'static');
const banner = '/* Карта версий proto. Сторонние пакеты и их лицензии: /static/map.licenses.txt */';

const result = await build({
  absWorkingDir: here,
  entryPoints: ['src/main.jsx'],
  outfile: join(out, 'map.js'),
  bundle: true,
  minify: true,
  format: 'iife',
  target: 'es2020',
  jsx: 'automatic',
  define: { 'process.env.NODE_ENV': '"production"' },
  legalComments: 'none',
  banner: { js: banner, css: banner },
  metafile: true,
  logLevel: 'warning',
});

const MARK = 'node_modules/';
const packages = new Map();
for (const input of Object.keys(result.metafile.inputs)) {
  const at = input.lastIndexOf(MARK);
  if (at < 0) continue;
  const parts = input.slice(at + MARK.length).split('/');
  const name = parts[0].startsWith('@') ? parts[0] + '/' + parts[1] : parts[0];
  packages.set(name, join(here, input.slice(0, at + MARK.length), name));
}

const LICENSE_FILES = ['LICENSE', 'LICENSE.md', 'LICENSE.txt', 'license', 'license.md'];
const blocks = [...packages.keys()].sort().map((name) => {
  const dir = packages.get(name);
  const pkg = JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'));
  const file = LICENSE_FILES.map((f) => join(dir, f)).find((f) => existsSync(f));
  const text = file ? readFileSync(file, 'utf8').replace(/\r\n/g, '\n').trim() : 'Текст лицензии в пакете не приложен.';
  return `${name}@${pkg.version}\nЛицензия: ${pkg.license || 'не указана'}\n\n${text}\n`;
});
const head = 'Сторонние пакеты, вошедшие в static/map.js и static/map.css.\n' +
  'Файл собирается командой npm run build в каталоге web/map, руками не правится.\n';
writeFileSync(join(out, 'map.licenses.txt'), [head, ...blocks].join('\n' + '-'.repeat(72) + '\n\n'));
