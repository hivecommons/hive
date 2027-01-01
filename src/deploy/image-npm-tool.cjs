// The Dockerfiles install each CLI in a separate locked prefix. Keep the
// existing global module and executable paths without sharing a dependency tree.
const fs = require('node:fs');
const path = require('node:path');
const [action, prefix, value] = process.argv.slice(2);
const lock = require(path.join(prefix, 'package-lock.json'));
const [name] = Object.keys(lock.packages[''].dependencies);
const entry = lock.packages[`node_modules/${name}`];

if (action === 'check') {
  if (entry.version !== process.env[value]) {
    throw new Error(`${prefix} pins ${name}@${entry.version}, but ${value}=${process.env[value]}; bump them together`);
  }
} else if (action === 'link') {
  const modules = path.join(value, name);
  fs.mkdirSync(path.dirname(modules), { recursive: true });
  fs.symlinkSync(path.join(prefix, 'node_modules', name), modules);
  for (const bin of Object.keys(entry.bin || {})) {
    fs.symlinkSync(path.join(prefix, 'node_modules', '.bin', bin), path.join('/usr/local/bin', bin));
  }
} else {
  throw new Error(`Unknown image npm tool action: ${action}`);
}
