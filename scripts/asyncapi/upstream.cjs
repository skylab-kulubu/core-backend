'use strict';
// The producers' AsyncAPI documents core keeps a copy of (contracts/producers.json) are byte for
// byte the upstream file at the pinned ref (ADR-0071, 2026-12-04 addendum: consumer-driven
// contract). Usage: node upstream.cjs <contracts/producers.json>
const fs = require('node:fs');
const path = require('node:path');

(async () => {
  const manifest = process.argv[2];
  if (!manifest) {
    console.error('usage: node upstream.cjs <producers.json>');
    process.exit(2);
  }
  const dir = path.dirname(manifest);
  const { producers } = JSON.parse(fs.readFileSync(manifest, 'utf8'));
  let failed = false;
  for (const p of producers) {
    if (!/^[0-9a-f]{40}$/.test(p.ref)) {
      console.error(`ERROR ${p.file}: ref ${p.ref} is not a full commit SHA`);
      failed = true;
      continue;
    }
    const url = `https://raw.githubusercontent.com/${p.repo}/${p.ref}/${p.path}`;
    const res = await fetch(url);
    if (!res.ok) {
      console.error(`ERROR ${p.file}: ${url} answered ${res.status}`);
      failed = true;
      continue;
    }
    const upstream = Buffer.from(await res.arrayBuffer());
    const copy = fs.readFileSync(path.join(dir, p.file));
    if (!upstream.equals(copy)) {
      console.error(`ERROR ${p.file} is not ${p.repo}@${p.ref}:${p.path}`);
      failed = true;
    } else {
      console.log(`${p.file} = ${p.repo}@${p.ref.slice(0, 12)}:${p.path}`);
    }
  }
  if (failed) process.exit(1);
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
