// Hive desktop widget for GNOME Shell 45 and later.
//
// One source for all seven Hive extensions: config.js (written by the hive's
// export) names the widget, the hive, its key and the skin mode. GNOME Shell
// has no public desktop-widget surface, so each widget is a top-bar
// indicator: the bar shows a coloured dot and one headline, and the full
// widget card opens in its dropdown. This file only polls, lays out and
// draws. What to show (online or offline, colours, numbers, words) comes from
// the shared core in hive-widget-core.js, which the node tests check.
//
// Read-only: every request is a GET of one of the hive's read-only widget paths, and
// the key travels only in the X-Hive-Widget-Token header.
import GLib from 'gi://GLib';
import Gio from 'gi://Gio';
import St from 'gi://St';
import Clutter from 'gi://Clutter';
import Soup from 'gi://Soup?version=3.0';

import * as Main from 'resource:///org/gnome/shell/ui/main.js';
import * as PanelMenu from 'resource:///org/gnome/shell/ui/panelMenu.js';
import * as PopupMenu from 'resource:///org/gnome/shell/ui/popupMenu.js';
import {Extension} from 'resource:///org/gnome/shell/extensions/extension.js';

import HiveWidgetCore from './hive-widget-core.js';
import * as Cfg from './config.js';

const SPARK_H = 28;
const GAUGE_W = 44;
const GAUGE_H = 36;
const CARD_WIDTH = {'activity-detail': 340, 'activity': 300};

// Card opacity (#23885, the GNOME side of #23879). The card sits inside this
// indicator's own popup, whose content box carries the Shell theme's opaque
// background, border, shadow and padding: a translucent card shows the desktop
// only when that box is see-through too. These inline styles go on this
// indicator's menu box and its one item, never on any other Shell menu.
const MENU_TRANSLUCENT_STYLE = 'background-color: transparent; border: none; box-shadow: none; padding: 0;';
const ITEM_TRANSLUCENT_STYLE = 'padding: 0;';
// Below the core's shadow threshold the card's text (St inherits it into
// every label) gets a soft shadow so it stays readable on a busy wallpaper.
const TEXT_SHADOW_STYLE = ' text-shadow: 0 1px 2px rgba(0, 0, 0, 0.6);';

function px(n) {
    return `${Math.round(n)}px`;
}

// setName gives an actor an accessible name: the population qualifier a stats
// cell or sparkline carries (what and who the number counts). Accessibility
// is best-effort: a host without ATK support, or a name that is absent,
// simply leaves the actor as it was.
function setName(actor, name) {
    if (!name)
        return;
    try {
        const acc = actor.get_accessible();
        if (acc && typeof acc.set_name === 'function')
            acc.set_name(String(name));
    } catch (e) {
        // no accessible object on this host: the visible label still carries
        // the window suffix
    }
}

function label(text, color, size, extra) {
    return new St.Label({
        text: String(text ?? ''),
        style: `color: ${color}; font-size: ${px(size)};${extra || ''}`,
    });
}

function cairoColor(cr, css) {
    const c = HiveWidgetCore.parseColor(css) || {r: 128, g: 128, b: 128, a: 1};
    cr.setSourceRGBA(c.r / 255, c.g / 255, c.b / 255, c.a);
}

function row(children, extra) {
    const box = new St.BoxLayout({vertical: false, x_expand: true, style: extra || ''});
    for (const child of children)
        box.add_child(child);
    return box;
}

function spacer() {
    return new St.Widget({x_expand: true});
}

function sparkArea(points, color) {
    const area = new St.DrawingArea({x_expand: true, height: SPARK_H});
    area.connect('repaint', () => {
        const cr = area.get_context();
        const [w, h] = area.get_surface_size();
        if (points.length > 0) {
            cairoColor(cr, color);
            cr.setLineWidth(1.5);
            points.forEach(([x, y], i) => {
                const px_ = x * (w - 2) + 1;
                const py_ = y * (h - 2) + 1;
                if (i === 0)
                    cr.moveTo(px_, py_);
                else
                    cr.lineTo(px_, py_);
            });
            cr.stroke();
        }
        cr.$dispose();
    });
    return area;
}

function gaugeArea(g) {
    const area = new St.DrawingArea({width: GAUGE_W, height: GAUGE_H});
    area.connect('repaint', () => {
        const cr = area.get_context();
        const rad = Math.PI / 180;
        const cx = GAUGE_W / 2;
        const cy = 21;
        const r = 15;
        cr.setLineWidth(3);
        cairoColor(cr, g.track);
        cr.arc(cx, cy, r, g.startDeg * rad, (g.startDeg + g.sweepDeg) * rad);
        cr.stroke();
        if (g.valueDeg > 0) {
            cairoColor(cr, g.color);
            cr.arc(cx, cy, r, g.startDeg * rad, (g.startDeg + g.valueDeg) * rad);
            cr.stroke();
        }
        cr.$dispose();
    });
    const wrap = new St.Widget({layout_manager: new Clutter.BinLayout(), x_expand: true});
    wrap.add_child(area);
    const text = label(g.label, g.textColor, 10, ' text-align: center;');
    text.set_x_align(Clutter.ActorAlign.CENTER);
    text.set_y_align(Clutter.ActorAlign.CENTER);
    wrap.add_child(text);
    return wrap;
}

function barArea(pct, color, track, height) {
    const outer = new St.Widget({
        x_expand: true,
        style: `background-color: ${track}; border-radius: 2px; height: ${px(height)};`,
    });
    const fill = new St.Widget({style: `background-color: ${color}; border-radius: 2px; height: ${px(height)};`});
    outer.add_child(fill);
    outer.connect('notify::width', () => {
        fill.set_width(Math.max(0, Math.min(100, pct)) / 100 * outer.width);
    });
    return outer;
}

// renderBlock turns one card block from the core into St actors.
function renderBlock(b, C) {
    const font = `font-family: ${C.font};`;
    switch (b.type) {
    case 'note': {
        const l = label(b.text, b.color, 10, font);
        l.clutter_text.line_wrap = true;
        return l;
    }
    case 'heading':
        return label(String(b.text).toUpperCase(), b.color, 8, ` letter-spacing: 1px; ${font}`);
    case 'divider':
        return new St.Widget({x_expand: true, style: `background-color: ${b.color}; height: 1px; margin: 4px 0 2px 0;`});
    case 'status': {
        const dot = label('●', b.color, 11);
        const head = label(b.text, b.color, 14, ` font-weight: bold; ${font}`);
        return row([dot, head, spacer(), label(b.right, b.rightColor, 9, font)], 'spacing: 8px;');
    }
    case 'big': {
        const col = new St.BoxLayout({vertical: true});
        const top = row([label(b.text, b.color, 26, ` font-weight: bold; ${font}`)], 'spacing: 8px;');
        if (b.side)
            top.add_child(label(b.side, b.sideColor, 10, font));
        col.add_child(top);
        col.add_child(label(b.sub, b.subColor, 9, font));
        return col;
    }
    case 'stats':
    case 'summary': {
        const box = row([], 'spacing: 8px;');
        for (const it of b.items) {
            const cell = new St.BoxLayout({vertical: true, x_expand: true});
            const small = b.type === 'summary';
            cell.add_child(label(it.label, it.labelColor || b.labelColor, small ? 9 : 8, font));
            cell.add_child(label(it.value, it.color, small ? 11 : 18, ` font-weight: bold; ${font}`));
            setName(cell, it.title);
            box.add_child(cell);
        }
        return box;
    }
    case 'row':
        return row([label(b.label, b.color, 10, font), spacer(), label(b.value, b.valueColor, 10, font)]);
    case 'bar': {
        const col = new St.BoxLayout({vertical: true, x_expand: true, style: 'margin-top: 6px;'});
        col.add_child(barArea(b.pct, b.color, b.track, 4));
        const labels = row([], 'spacing: 6px;');
        b.labels.forEach((t, i) => {
            if (i > 0)
                labels.add_child(spacer());
            labels.add_child(label(t, b.labelColor, 8, font));
        });
        col.add_child(labels);
        return col;
    }
    case 'spark': {
        const area = sparkArea(b.points || [], b.color);
        setName(area, b.title);
        return area;
    }
    case 'gauges': {
        const box = row([], 'margin-top: 6px;');
        for (const g of b.items)
            box.add_child(gaugeArea(g));
        return box;
    }
    case 'item': {
        const col = new St.BoxLayout({vertical: true, x_expand: true});
        const parts = [];
        if (b.lead)
            parts.push(label(b.lead, b.leadColor, 9));
        if (b.chevrons > 0) {
            const chev = new St.BoxLayout({vertical: false});
            for (let i = 0; i < b.chevrons; i++)
                chev.add_child(label('›', i <= b.lane ? b.chevronColor : b.chevronTrack, 11));
            parts.push(chev);
        }
        const text = label(b.text, b.textColor, 9, font);
        text.x_expand = true;
        text.clutter_text.ellipsize = 3; // Pango.EllipsizeMode.END
        parts.push(text);
        if (b.chip)
            parts.push(label(b.chip, b.chipColor, 8, ` font-weight: bold; background-color: ${b.chipBackground}; border-radius: 6px; padding: 0 4px;`));
        if (b.right)
            parts.push(label(b.right, b.rightColor, 8, font));
        // claimant: subtle glyph at end of row (after right meta). Shape
        // distinguishes kind (hive/human/clanker), never colour. Tooltip
        // carries holder and claim age.
        if (b.claimant) {
            const glyph = b.claimant.kind === "human" ? "👤" : b.claimant.kind === "clanker" ? "🤖" : "⬢";
            const cl = label(glyph, b.rightColor || C.muted, 9, font);
            cl.set_tooltip_text(b.claimant.tooltip);
            parts.push(cl);
        }
        col.add_child(row(parts, 'spacing: 6px;'));
        if (b.barPct !== undefined)
            col.add_child(barArea(b.barPct, b.barColor, b.barTrack, 3));
        return col;
    }
    default:
        return null;
    }
}

export default class HiveWidgetExtension extends Extension {
    enable() {
        this._results = {};
        this._skinSpec = null;
        this._skinFetchedAt = 0;
        // The digest the last data response reported (X-Hive-Skin-Digest):
        // a change means the owner picked another skin, so the palette is
        // re-read on this poll instead of after the TTL.
        this._liveSkinDigest = '';
        this._session = new Soup.Session({timeout: 20});
        this._interface = new Gio.Settings({schema_id: 'org.gnome.desktop.interface'});
        this._schemeId = this._interface.connect('changed::color-scheme', () => this._render());
        // The card opacity the user picks in the extension's preferences.
        this._settings = this._openSettings();
        this._opacityId = this._settings
            ? this._settings.connect('changed::card-opacity', () => this._render())
            : 0;

        this._button = new PanelMenu.Button(0.0, Cfg.HIVE_LABEL ? `Hive ${Cfg.WIDGET_ID} (${Cfg.HIVE_LABEL})` : `Hive ${Cfg.WIDGET_ID}`, false);
        this._dot = label('●', '#8b949e', 11);
        this._dot.y_align = Clutter.ActorAlign.CENTER;
        this._headline = new St.Label({text: 'Hive', y_align: Clutter.ActorAlign.CENTER, style: 'margin-left: 4px;'});
        const bar = new St.BoxLayout({style_class: 'panel-status-menu-box'});
        bar.add_child(this._dot);
        bar.add_child(this._headline);
        this._button.add_child(bar);

        this._item = new PopupMenu.PopupBaseMenuItem({reactive: false, can_focus: false});
        this._cardBox = new St.BoxLayout({vertical: true, x_expand: true, style_class: 'hive-widget-card'});
        this._item.add_child(this._cardBox);
        this._button.menu.addMenuItem(this._item);

        Main.panel.addToStatusArea(this.uuid, this._button);
        this._render();
        this._poll();
        this._timer = GLib.timeout_add(GLib.PRIORITY_DEFAULT, Cfg.REFRESH_MS, () => {
            this._poll();
            return GLib.SOURCE_CONTINUE;
        });
    }

    disable() {
        if (this._timer) {
            GLib.source_remove(this._timer);
            this._timer = 0;
        }
        if (this._session) {
            this._session.abort();
            this._session = null;
        }
        if (this._interface && this._schemeId)
            this._interface.disconnect(this._schemeId);
        this._interface = null;
        this._schemeId = 0;
        if (this._settings && this._opacityId)
            this._settings.disconnect(this._opacityId);
        this._settings = null;
        this._opacityId = 0;
        if (this._button) {
            this._button.destroy();
            this._button = null;
        }
        this._item = null;
        this._cardBox = null;
        this._dot = null;
        this._headline = null;
    }

    // _request GETs one read-only widget path and hands back the HTTP status
    // (0 when the hive could not be reached) and the decoded body.
    _request(path, done) {
        const session = this._session;
        if (!session)
            return;
        const msg = Soup.Message.new('GET', Cfg.HIVE_URL + path);
        if (!msg) {
            done(0, null);
            return;
        }
        msg.request_headers.append('X-Hive-Widget-Token', Cfg.WIDGET_KEY);
        session.send_and_read_async(msg, GLib.PRIORITY_DEFAULT, null, (s, res) => {
            let code = 0;
            let body = null;
            try {
                const bytes = s.send_and_read_finish(res);
                code = msg.get_status();
                if (code === 200)
                    body = JSON.parse(new TextDecoder().decode(bytes.get_data()));
            } catch (e) {
                body = null;
            }
            const digest = msg.response_headers.get_one('x-hive-skin-digest');
            if (digest)
                this._liveSkinDigest = digest;
            done(code, body);
        });
    }

    _poll() {
        const paths = HiveWidgetCore.dataPaths(Cfg.WIDGET_ID);
        const next = {};
        let pending = paths.length;
        for (const p of paths) {
            this._request(p, (code, body) => {
                next[p] = {code, data: body};
                pending -= 1;
                if (pending === 0) {
                    this._results = next;
                    this._render();
                }
            });
        }
        const now = Date.now();
        if (HiveWidgetCore.skinDue(now, this._skinFetchedAt, this._liveSkinDigest, HiveWidgetCore.skinDigest(this._skinSpec), Cfg.SKIN_MODE)) {
            this._skinFetchedAt = now;
            this._request(HiveWidgetCore.skinPath(Cfg.TARGET, Cfg.SKIN_MODE), (code, body) => {
                // A refused or failed skin read drops back to the plain palette.
                this._skinSpec = code === 200 ? body : null;
                this._render();
            });
        }
    }

    // _openSettings reads this widget's GSettings schema (metadata.json
    // settings-schema). gnome-extensions compiles it on install; an extension
    // unpacked by hand without glib-compile-schemas has none, and then the
    // card stays fully opaque instead of the extension failing to enable.
    _openSettings() {
        try {
            return this.getSettings();
        } catch (e) {
            console.warn(`Hive ${Cfg.WIDGET_ID}: no settings schema, card opacity fixed at 100%: ${e.message}`);
            return null;
        }
    }

    _cardOpacity() {
        return this._settings ? this._settings.get_int('card-opacity') : 100;
    }

    // _applyPopupTranslucency makes this indicator's own popup see-through
    // while the card is translucent, and hands it back to the Shell theme
    // when the card is opaque again.
    _applyPopupTranslucency(translucent) {
        this._button.menu.box.set_style(translucent ? MENU_TRANSLUCENT_STYLE : null);
        this._item.set_style(translucent ? ITEM_TRANSLUCENT_STYLE : null);
    }

    _preferDark() {
        try {
            return this._interface.get_string('color-scheme') === 'prefer-dark';
        } catch (e) {
            return true;
        }
    }

    _render() {
        if (!this._cardBox)
            return;
        const card = HiveWidgetCore.card(Cfg.WIDGET_ID, this._results, this._skinSpec, this._preferDark(), 'css', Cfg.HIVE_LABEL, this._cardOpacity());
        const C = card.palette;
        this._applyPopupTranslucency(C.opacity < 100);
        this._dot.set_style(`color: ${card.online ? C.ok : C.error}; font-size: 11px;`);
        this._headline.text = card.compact.text;

        this._cardBox.destroy_all_children();
        const width = CARD_WIDTH[card.widget] || 260;
        const shadow = C.textShadow ? TEXT_SHADOW_STYLE : '';
        this._cardBox.set_style(`background-color: ${C.background}; border: 1px solid ${C.border}; border-radius: ${px(C.radius)}; padding: 14px; width: ${px(width)}; spacing: 3px;${shadow}`);

        const head = row([label(card.heading, C.text, 13, ` font-weight: bold; letter-spacing: 1px; font-family: ${C.font};`)], 'spacing: 6px; margin-bottom: 6px;');
        if (card.badge)
            head.add_child(label(card.badge.text, card.badge.color, 8, ` font-weight: bold; background-color: ${card.badge.background}; border-radius: 6px; padding: 1px 6px;`));
        head.add_child(spacer());
        head.add_child(label(card.live.text, card.live.color, 8));
        this._cardBox.add_child(head);

        for (const b of card.blocks) {
            const actor = renderBlock(b, C);
            if (actor)
                this._cardBox.add_child(actor);
        }
    }
}
