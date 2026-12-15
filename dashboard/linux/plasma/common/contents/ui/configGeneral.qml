// Appearance page: how see-through the widget card is. The steps come from
// the shared core, so the KDE and GNOME widgets offer the same ones.
import QtQuick
import QtQuick.Controls as QQC2
import QtQuick.Layouts
import org.kde.kirigami as Kirigami
import "../code/hive-widget-core.js" as Core

Kirigami.FormLayout {
    id: page

    property int cfg_cardOpacity
    property int cfg_cardOpacityDefault: 0

    QQC2.ComboBox {
        id: opacityBox
        Kirigami.FormData.label: i18n("Card opacity:")
        // First entry follows the exported default (0), then each core step.
        readonly property var steps: [0].concat(Core.HiveWidgetCore.OPACITY_STEPS)
        model: steps.map(function (v) { return v === 0 ? i18n("Exported default") : v + "%"; })
        currentIndex: Math.max(0, steps.indexOf(page.cfg_cardOpacity))
        onActivated: page.cfg_cardOpacity = steps[currentIndex]
    }
    QQC2.Label {
        Layout.maximumWidth: Kirigami.Units.gridUnit * 20
        wrapMode: Text.Wrap
        text: i18n("Lower values let the desktop show through. Text gets a shadow below 80% so it stays readable.")
        font: Kirigami.Theme.smallFont
    }
}
