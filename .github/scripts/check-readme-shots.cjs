// Contrôle : les captures du README ne doivent pas être plus anciennes que la
// dernière release. Une capture dont le dernier commit précède le commit du tag
// de la dernière release montre une interface antérieure : le contrôle échoue
// et liste les fichiers à refaire.
//
// Check: README screenshots must not be older than the latest release. A
// screenshot whose last commit predates the latest release tag shows an older
// interface: the check fails and lists the files to regenerate.

'use strict';

const { execFileSync } = require('node:child_process');
const { readdirSync } = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..', '..');
const imgDir = path.join(root, '.github', 'img');

function git(args) {
  return execFileSync('git', args, {
    cwd: root,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
}

function tryGit(args) {
  try {
    return git(args);
  } catch {
    return '';
  }
}

function latestReleaseTag() {
  // La dernière release définitive (jamais une pré-release encore en attente
  // de validation), comme le site / The latest final release (never a
  // pre-release still waiting for validation), like the website.
  try {
    const tag = execFileSync('gh', ['api', 'repos/{owner}/{repo}/releases/latest', '--jq', '.tag_name'], {
      cwd: root,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    if (tag) return tag;
  } catch {
    // gh absent ou non authentifié : repli sur le dernier tag de version.
    // gh missing or unauthenticated: fall back to the latest version tag.
  }
  const tags = tryGit(['tag', '--sort=-v:refname'])
    .split(/\r?\n/)
    .filter((tag) => /^v\d+\.\d+\.\d+$/.test(tag));
  return tags[0] || '';
}

function isoDate(seconds) {
  return new Date(seconds * 1000).toISOString().slice(0, 10);
}

const tag = latestReleaseTag();
if (!tag) {
  console.log('Aucune release ni tag de version : contrôle ignoré.');
  process.exit(0);
}

const releaseTs = Number(tryGit(['log', '-1', '--format=%ct', tag]));
if (!releaseTs) {
  console.log(`Tag ${tag} absent du clone (fetch-depth 0 et tags requis) : contrôle ignoré.`);
  process.exit(0);
}

let files;
try {
  files = readdirSync(imgDir)
    .filter((file) => file.endsWith('.png'))
    .sort();
} catch {
  console.error(`Dossier introuvable : ${path.relative(root, imgDir)}`);
  process.exit(1);
}

if (files.length === 0) {
  console.error('Aucune capture README dans .github/img.');
  process.exit(1);
}

const stale = [];
for (const file of files) {
  const rel = path.posix.join('.github', 'img', file);
  const ts = Number(tryGit(['log', '-1', '--format=%ct', '--', rel]));
  if (!ts || ts < releaseTs) {
    stale.push({ file, ts });
  }
}

if (stale.length === 0) {
  console.log(`Captures README à jour : ${files.length} fichiers, dernière release ${tag} (${isoDate(releaseTs)}).`);
  process.exit(0);
}

console.error(`Captures README plus anciennes que la dernière release ${tag} (${isoDate(releaseTs)}) :`);
for (const { file, ts } of stale) {
  const when = ts ? isoDate(ts) : 'date inconnue';
  console.error(`  .github/img/${file} (dernière modification : ${when})`);
  console.log(`::error file=.github/img/${file},line=1::Capture plus ancienne que la release ${tag} (${isoDate(releaseTs)}).`);
}
console.error("Régénérez-les avec l'outil shots du site (section Captures du README), puis commitez les images.");
process.exit(1);
