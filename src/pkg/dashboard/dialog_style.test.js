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
const recipe = fs.readFileSync(path.join(__dirname, 'static/components.css'), 'utf8').split('/* ===== dialogs =====')[1].split('/* ===== utilities =====')[0];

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

test('the recipe holds the one field label, badge shape and table sizes', () => {
  assert.match(recipe, /:is\(\.config-field label,[^{]*\)[^{]*\{[^}]*font-size: var\(--fs-xs\)[^}]*text-transform: uppercase/s);
  assert.match(recipe, /:is\(\.skills-badge,[^{]*\)[^{]*\{[^}]*border-radius: var\(--r-pill\)/s);
  assert.match(recipe, /:is\(\.qa-table,[^{]*\) th \{[^}]*font-size: var\(--fs-xs\)/s);
  assert.match(recipe, /:is\(\.qa-table,[^{]*\) \{[^}]*font-size: var\(--fs-sm\)/s);
});

test('the field-label recipe leaves layout to the family rules', () => {
  // :is() takes the specificity of its most specific argument: an unwrapped
  // `.nous-config-section label:not(.nous-config-check)` makes the whole
  // recipe (0,2,1), which out-ranks the per-family layout rules that load
  // after it — `.skin-coach-tweak label { display: grid }` (experience.css)
  // stacks a tweak label above its select, and `.smart-classifier-decisions
  // label` keeps its checkbox row. The section class rides in a :where() so
  // the recipe stays at one class and one element, the specificity the
  // per-family rules it replaced had.
  const rule = recipe.match(/:is\(\.config-field label,[^{]*\)\s*\{/s);
  assert.ok(rule, 'field-label recipe not found');
  assert.match(rule[0], /:where\(\.nous-config-section\) label:not\(\.nous-config-check\)/);
  assert.doesNotMatch(rule[0].replace(/:where\(\.nous-config-section\) label:not\(\.nous-config-check\)/, ''), /label:not\(|[.#][\w-]+ [.#][\w-]+ label/);
  const experience = fs.readFileSync(path.join(src, 'css/experience.css'), 'utf8');
  assert.match(experience, /\.skin-coach-tweak label \{[^}]*display: grid/s);
});

test('the what/why callout on a Settings tab is the shared recipe', () => {
  // The Settings templates reference the class; without a rule in the
  // dialogs recipe the tinted box renders as plain body text.
  assert.match(recipe, /\.config-callout \{[^}]*font-size: var\(--fs-sm\)/s);
  assert.match(recipe, /\.config-callout \{[^}]*background:[^}]*var\(--accent\)/s);
  assert.match(recipe, /\.config-callout-plain \{[^}]*background: var\(--surface\)/s);
  let used = 0;
  for (const [, text] of markup) used += (text.match(/class="[^"]*\bconfig-callout\b/g) || []).length;
  assert.ok(used > 0, 'no Settings tab uses the callout any more');
});

test('no stylesheet part re-declares the callout box', () => {
  for (const [name, text] of css) {
    for (const [rule, selector] of text.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      assert.ok(!/\.config-callout(-plain)?\s*(,|$)/.test(selector.trim()), name + ': ' + rule.trim().slice(0, 120));
    }
  }
});

test('no stylesheet part sizes a field label, badge or dialog table again', () => {
  const labelSel = /\.(config-field label|hive-dialog-label|nous-config-section label|nous-new-exp label|advisor-set-label|qa-schedule-label|faq-filter-label)\s*(,|$)/;
  const badgeSel = /\.(skills-badge|role-badge|hub-exc-badge|clanker-grant-chip|ev-repo-chip|acmm-hive-use|acmm-recommend|tag-chip)\s*[,{]/;
  const tableSel = /\.(qa-table|cmp-table|ev-grant-table|advisor-set-table)\s*(th|td)?\s*[,{]/;
  for (const [name, text] of css) {
    for (const [rule, selector, body] of text.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      const sel = selector.trim();
      if (labelSel.test(sel)) assert.doesNotMatch(body, /font-size|color|text-transform|letter-spacing/, name + ': ' + rule.trim().slice(0, 120));
      if (badgeSel.test(sel) && !/-(ok|warn|owner|read|read-write|merger|active|yes|skip|used|x)/.test(sel)) assert.doesNotMatch(body, /font-size|border-radius|padding/, name + ': ' + rule.trim().slice(0, 120));
      if (tableSel.test(sel)) assert.doesNotMatch(body, /font-size/, name + ': ' + rule.trim().slice(0, 120));
    }
  }
});

test('dialog table cells never render below --fs-xs', () => {
  // The 9.6px cells measured in Features and Security came from table-level
  // font-size steps; the recipe sets --fs-sm cells and --fs-xs headers.
  for (const [name, text] of css) {
    for (const [rule, selector, body] of text.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      if (!/(qa-table|cmp-table|ev-grant-table|advisor-set-table)/.test(selector)) continue;
      for (const [, size] of body.matchAll(/font-size:\s*([^;]+)/g)) {
        const v = size.trim();
        if (v.startsWith('var(')) continue;
        assert.ok(parseFloat(v) >= 10.8, name + ': ' + rule.trim().slice(0, 80) + ' has ' + v);
      }
    }
  }
});

test('help text under a field uses tokens, not a size of its own', () => {
  for (const [name, text] of css) {
    for (const [rule, selector, body] of text.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      if (!/\.(muted-xs|muted-note|dialog-note|qa-note|config-help)\b/.test(selector.trim())) continue;
      assert.doesNotMatch(body, /font-size:\s*[\d.]/, name + ': ' + rule.trim().slice(0, 120));
    }
  }
});

test('a long YAML key wraps inside its label instead of overflowing', () => {
  const shell = fs.readFileSync(path.join(src, 'css/config-dialog.css'), 'utf8');
  assert.match(shell, /\.settings-yaml-hint code \{[^}]*overflow-wrap: anywhere/);
});
