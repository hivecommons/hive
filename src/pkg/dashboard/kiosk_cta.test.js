// Kiosk call-to-action badge (hivecommons/hive#16236): boot.js turns the
// badge on for `?kiosk=1` only, `&cta=off` opts out, and the stylesheet keeps
// #kiosk-cta hidden without body.kiosk-cta-on so the operator dashboard never
// shows it. Runs against the shipped index.html.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

test('hiveKioskCTAOn: kiosk=1 only, cta=off opts out', () => {
  const m = html.match(/window\.hiveKioskCTAOn=function\(href\)\{[\s\S]*?\n  \};\n/);
  assert.ok(m, 'hiveKioskCTAOn not found in index.html');
  const window = {};
  new Function('window', m[0])(window);
  const on = window.hiveKioskCTAOn;
  assert.strictEqual(on('https://hive.example/?kiosk=1#section-activity-monitor-section'), true);
  assert.strictEqual(on('https://hive.example/?kiosk=1&view=reader&sound=off'), true);
  assert.strictEqual(on('https://hive.example/?kiosk=1&cta=off'), false);
  assert.strictEqual(on('https://hive.example/'), false);
  assert.strictEqual(on('https://hive.example/?display=1'), false);
  assert.strictEqual(on('https://hive.example/?popout=1'), false);
  assert.strictEqual(on('not a url'), false);
});

test('badge wiring: placeholder outside the root, hidden without the body class, lifted and dimmed in Code activity', () => {
  assert.ok(html.includes("if(window.hiveKioskCTAOn(window.location.href)) document.body.classList.add('kiosk-cta-on');"));
  const root = html.indexOf('<!-- /#hive-dashboard-root -->');
  const ph = html.indexOf('<!-- hive-kiosk-cta -->');
  assert.ok(root > 0 && ph > root, 'placeholder must follow the dashboard root');
  assert.ok(html.includes('#kiosk-cta { display: none; }'));
  assert.ok(html.includes('body.kiosk-cta-on #kiosk-cta {'));
  assert.ok(html.includes('body.reader-mode #kiosk-cta { position: fixed; right: var(--sp-6); bottom: var(--sp-6); z-index: 100001; opacity: .85; }'));
});

// The broadcast layout: where the shipped rules put the card and the merge
// toasts, worked out from the stylesheet's own values.
test('the card and the merge toasts never share a pixel at the stream sizes', () => {
  const REM_PX = 16;
  const SIZES = [[1920, 1080], [1280, 720]];
  // The card as measured in Chrome with the default words.
  const CARD_WIDTH_PX = 549;
  const rule = selector => {
    const at = html.indexOf(selector + ' {');
    assert.ok(at >= 0, selector);
    return html.slice(at, html.indexOf('}', at));
  };
  const decl = (body, name) => {
    const found = body.match(new RegExp('[\\s;{]' + name + ':\\s*([^;]+);'));
    assert.ok(found, name);
    return found[1];
  };
  const card = rule('body.kiosk-cta-on #kiosk-cta');
  const toasts = rule('.merge-banners');
  const vars = {
    '--sp-6': html.match(/--sp-6:\s*(\d+px)/)[1],
    '--merge-banners-w': html.match(/--merge-banners-w:\s*([\d.]+rem);/)[1],
    '--kiosk-cta-right': decl(card, '--kiosk-cta-right'),
  };
  const px = (value, width) => {
    let v = value;
    while (/var\(/.test(v)) v = v.replace(/var\((--[\w-]+)\)/g, (_, name) => { assert.ok(vars[name], name); return vars[name]; });
    v = v.replace(/([\d.]+)rem/g, (_, n) => String(n * REM_PX)).replace(/([\d.]+)vw/g, (_, n) => String(n * width / 100)).replace(/px/g, '').replace(/calc/g, '').replace(/min\(/g, 'Math.min(');
    assert.match(v, /^[\d\s.+*(),\-Mathmin]+$/);
    return new Function('return ' + v)();
  };
  for (const [width] of SIZES) {
    const cardRight = width - px(decl(card, 'right'), width);
    const toastRight = width - px(decl(toasts, 'right'), width);
    const toastLeft = toastRight - px(decl(toasts, 'max-width'), width);
    assert.ok(cardRight < toastLeft, `${width}: card ends at ${cardRight}, toasts start at ${toastLeft}`);
    assert.ok(cardRight - CARD_WIDTH_PX > 0, `${width}: the whole card is on screen`);
    assert.strictEqual(toastRight, width - px('var(--sp-6)', width), 'the toasts keep the bottom-right corner');
  }
});
