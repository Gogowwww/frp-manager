// Contrôle : les 15 captures des README (5 pages × 3 langues) doivent exister
// et être référencées dans le README de leur langue, sans référence
// inattendue. Une capture absente, oubliée ou mal rattachée fait échouer le
// contrôle.
//
// Check: the 15 README screenshots (5 pages × 3 languages) must exist and be
// referenced in the README of their language, with no unexpected reference.
// A missing, forgotten or misattached screenshot fails the check.

'use strict';

const { existsSync, readFileSync, readdirSync } = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..', '..');
const imgDir = path.join(root, '.github', 'img');

const readmes = {
  en: 'README.md',
  fr: 'README.fr.md',
  zh: 'README.zh.md',
};
// Garder en phase avec readmeShots (website/shots.go du dépôt du site).
// Keep in sync with readmeShots (website/shots.go in the site repository).
const pages = ['dashboard', 'ports', 'port-editor', 'logs', 'settings'];
const expected = new Set(
  Object.keys(readmes).flatMap((lang) => pages.map((page) => `${page}-${lang}.png`)),
);

const errors = [];

for (const lang of Object.keys(readmes)) {
  for (const page of pages) {
    const file = `${page}-${lang}.png`;
    if (!existsSync(path.join(imgDir, file))) {
      errors.push(`Capture absente : .github/img/${file}`);
    }
  }
}

// Liens Markdown ![...](...) ; les chemins sont relatifs au README.
// Markdown links ![...](...) ; paths are relative to the README.
const imageLink = /!\[[^\]]*\]\(\s*(?:<([^>]+)>|([^)\s]+))(?:\s+["'][^"']*["'])?\s*\)/g;

for (const [lang, readme] of Object.entries(readmes)) {
  let content;
  try {
    content = readFileSync(path.join(root, readme), 'utf8');
  } catch {
    errors.push(`README introuvable : ${readme}`);
    continue;
  }

  const refs = new Set();
  for (const match of content.matchAll(imageLink)) {
    const target = (match[1] || match[2])
      .trim()
      .split(/[?#]/)[0]
      .replace(/^\.\//, '');
    if (target.startsWith('.github/img/') && target.endsWith('.png')) {
      refs.add(target.slice('.github/img/'.length));
    }
  }

  for (const page of pages) {
    const file = `${page}-${lang}.png`;
    if (!refs.has(file)) {
      errors.push(`${readme} ne référence pas .github/img/${file}`);
    }
  }

  for (const file of refs) {
    if (!expected.has(file)) {
      errors.push(`${readme} référence une capture inattendue : .github/img/${file}`);
    } else if (!file.endsWith(`-${lang}.png`)) {
      errors.push(`${readme} référence une capture d'une autre langue : .github/img/${file}`);
    }
  }
}

let files = [];
try {
  files = readdirSync(imgDir)
    .filter((file) => file.endsWith('.png'))
    .sort();
} catch {
  errors.push(`Dossier introuvable : ${path.relative(root, imgDir)}`);
}

for (const file of files) {
  if (!expected.has(file)) {
    errors.push(`Capture sans README : .github/img/${file}`);
  }
}

if (errors.length === 0) {
  console.log(`Captures README : ${expected.size} fichiers présents et référencés dans les trois README.`);
  process.exit(0);
}

console.error('Captures README : références incomplètes ou inattendues.');
for (const error of errors) {
  console.error(`  ${error}`);
}
for (const error of errors) {
  const file = error.startsWith('README')
    ? error.split(' ')[0]
    : error.match(/\.github\/img\/[^\s]+/)?.[0] || '.github/img';
  console.log(`::error file=${file},line=1::${error}`);
}
process.exit(1);
