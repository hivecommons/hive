// Every dialog draws its title, close control and type sizes from one recipe
// (static/components.css, "dialogs"). A dialog that brings its own title size
// or close button is a new look, and fails here.
// Run: node --test src/pkg/dashboard/dialog_style.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const src = path.join(__dirname, 'static-src');
const read = dir => fs.readdirSync(path.join(src, dir)).map(name => [dir + '/' + name, fs.readFileSync(path.join(src, dir, name), 'utf8')]);
const markup = [...read('js'), ...read('html')];
const css = read('css');
const recipe = fs.readFileSync(path.join(__dirname, 'static/components.css'), 'utf8').split('/* ===== dialogs =====')[1];

test('the recipe holds the one title and the one close control', () => {
  assert.match(recipe, /:is\(\.config-title, \.hive-dialog-title\)[^{]*\{[^}]*font-size: var\(--fs-lg\)/);
  assert.match(recipe, /\.config-close \{[^}]*font-size: var\(--fs-2xl\)/);
  // Tokens only: no colour or size of its own.
  assert.doesNotMatch(recipe.split('\n.fs-2xs')[0], /#[0-9a-f]{3,8}\b|rgba?\(|font-size:\s*[\d.]/i);
});

test('no stylesheet part sets the title or close size again', () => {
  for (const [name, text] of css) {
    for (const [rule, selector, body] of text.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      if (!/\.(config-title|hive-dialog-title|config-close)\s*(,|$)/.test(selector.trim())) continue;
      assert.doesNotMatch(body, /font-size|font-weight/, name + ': ' + rule.trim().slice(0, 120));
    }
  }
});

test('every dialog names itself with a shared title', () => {
  // The id a dialog is labelled by must belong to a shared title class.
  for (const [name, text] of markup) {
    for (const [, id] of text.matchAll(/class="(?:config-modal|hive-dialog|nous-config-dialog|acmm-dialog)[^"]*"[^>]*aria-labelledby="([\w-]+)"/g)) {
      const at = text.search(new RegExp('<h?\\w+[^>]*\\bid="' + id + '"'));
      assert.ok(at >= 0, name + ': nothing has the id ' + id);
      assert.match(text.slice(at, at + 200), /config-title|hive-dialog-title/, name + ': #' + id);
    }
  }
});

test('no dialog heading carries its own size or colour', () => {
  for (const [name, text] of markup) {
    for (const [, panel] of text.matchAll(/class="(?:nous-config-dialog|acmm-dialog|gh-auth-modal|gh-setup-modal)[^"]*"([\s\S]{0,400})/g)) {
      assert.doesNotMatch(panel, /<h[23][^>]*style="[^"]*(font-size|color)/, name);
    }
  }
});

test('a close control in a dialog is the shared one, with a name', () => {
  for (const [name, text] of markup) {
    for (const [tag] of text.matchAll(/<button[^>]*class="[^"]*\bconfig-close\b[^>]*>/g)) assert.match(tag, /aria-label="/, name + ': ' + tag);
  }
  const shell = file => fs.readFileSync(path.join(src, 'js', file), 'utf8');
  for (const [file, action] of [['knowledge.js', 'kbCloseModal'], ['plan-agent-controls.js', 'planCloseModal'], ['acmm.js', 'acmmCloseDialog'], ['nous.js', 'closeNousConfig']]) {
    assert.match(shell(file), new RegExp('class="config-close" data-action="' + action + '"'), file);
  }
});

test('Cancel is never dressed as the main button', () => {
  for (const [name, text] of markup) {
    for (const [tag] of text.matchAll(/<button[^>]*class="[^"]*"[^>]*>Cancel</g)) assert.doesNotMatch(tag, /btn-primary/, name + ': ' + tag);
  }
});

test('Escape closes the widget, sign-in, key and skin-coach dialogs like every other dialog', () => {
  const dismiss = fs.readFileSync(path.join(src, 'js/config-dialog.js'), 'utf8').split('function hiveDismissTopOverlay()')[1].split('\n    }\n')[0];
  for (const id of ['iphone-widget-overlay', 'linux-widgets-overlay', 'feedback-overlay', 'skin-coach-overlay']) assert.ok(dismiss.includes("'" + id + "'"), id);
  assert.ok(dismiss.includes("'.cred-dialog-overlay'"));
});
