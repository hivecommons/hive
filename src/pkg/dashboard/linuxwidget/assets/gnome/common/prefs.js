// Preferences for one Hive GNOME Shell widget (GNOME 45 and later): how
// see-through the widget card is (#23885). The steps come from the shared
// core, so the GNOME and KDE widgets offer the same ones, and the running
// extension re-renders as soon as the value changes.
import Adw from 'gi://Adw';
import Gtk from 'gi://Gtk';
import {ExtensionPreferences} from 'resource:///org/gnome/Shell/Extensions/js/extensions/prefs.js';

import HiveWidgetCore from './hive-widget-core.js';

const KEY = 'card-opacity';

export default class HiveWidgetPreferences extends ExtensionPreferences {
    fillPreferencesWindow(window) {
        const settings = this.getSettings();
        const steps = HiveWidgetCore.OPACITY_STEPS;

        const row = new Adw.ComboRow({
            title: 'Card opacity',
            subtitle: 'Lower values let the desktop show through. Text gets a shadow below 80%.',
            model: Gtk.StringList.new(steps.map(v => (v === 100 ? '100% (opaque)' : `${v}%`))),
        });
        const sync = () => {
            row.selected = steps.indexOf(HiveWidgetCore.normalizeOpacity(settings.get_int(KEY)));
        };
        sync();
        row.connect('notify::selected', () => {
            const value = steps[row.selected];
            if (value !== undefined && value !== settings.get_int(KEY))
                settings.set_int(KEY, value);
        });
        const changedId = settings.connect(`changed::${KEY}`, sync);
        window.connect('close-request', () => {
            settings.disconnect(changedId);
            return false;
        });

        const group = new Adw.PreferencesGroup({title: 'Appearance'});
        group.add(row);
        const page = new Adw.PreferencesPage();
        page.add(group);
        window.add(page);
    }
}
