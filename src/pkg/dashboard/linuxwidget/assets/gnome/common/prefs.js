// Settings page for the Hive GNOME Shell widgets: the card opacity (#23885).
import Adw from 'gi://Adw';
import Gtk from 'gi://Gtk';

import {ExtensionPreferences} from 'resource:///org/gnome/Shell/Extensions/js/extensions/prefs.js';

import {OPACITY_STEPS, normalizeOpacity} from './opacity.mjs';

export default class HiveWidgetPreferences extends ExtensionPreferences {
    fillPreferencesWindow(window) {
        const settings = this.getSettings('org.gnome.shell.extensions.hive-widget');
        const page = new Adw.PreferencesPage();
        const group = new Adw.PreferencesGroup({title: 'Appearance'});
        page.add(group);

        const model = new Gtk.StringList();
        for (const step of OPACITY_STEPS)
            model.append(`${step}%`);
        const row = new Adw.ComboRow({
            title: 'Card opacity',
            subtitle: 'Lower values let the desktop show through. Below 80% the text gets a shadow.',
            model,
            selected: OPACITY_STEPS.indexOf(normalizeOpacity(settings.get_int('card-opacity'))),
        });
        row.connect('notify::selected', () => {
            settings.set_int('card-opacity', OPACITY_STEPS[row.selected]);
        });
        group.add(row);
        window.add(page);
    }
}
