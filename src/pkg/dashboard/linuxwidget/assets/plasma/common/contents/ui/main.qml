// Hive desktop widget for KDE Plasma 6.
//
// One source for all seven Hive plasmoids: contents/code/config.js (written
// by the hive's export) names the widget, the hive, its key and the skin
// mode. This file only polls, lays out and draws. What to show (online or
// offline, colours, numbers, words) comes from the shared core in
// contents/code/hive-widget-core.js, which the node tests check.
//
// Read-only: every request is a GET of one of the hive's read-only widget paths, and
// the key travels only in the X-Hive-Widget-Token header.
import QtQuick
import QtQuick.Layouts
import QtQuick.Effects
import org.kde.plasma.plasmoid
import org.kde.plasma.core as PlasmaCore
import org.kde.kirigami as Kirigami
import "../code/hive-widget-core.js" as Core
import "../code/config.js" as Cfg

PlasmoidItem {
    id: root

    readonly property var core: Core.HiveWidgetCore
    property var results: ({})
    property var skinSpec: null
    property real skinFetchedAt: 0
    // The digest the last data response reported (X-Hive-Skin-Digest): a
    // change means the owner picked another skin, so the palette is re-read
    // on this poll instead of after the TTL.
    property string liveSkinDigest: ""
    // Plasma's colour scheme decides light or dark: a dark window background
    // picks the skin's dark palette.
    readonly property bool preferDark: Kirigami.Theme.backgroundColor.hslLightness < 0.5
    // Card opacity in percent: the widget's own setting (Appearance page),
    // else the default written by the export. The core snaps it to a step and
    // keeps it above the readability floor (#23879).
    readonly property int cardOpacity: Plasmoid.configuration.cardOpacity > 0
        ? Plasmoid.configuration.cardOpacity
        : (typeof Cfg.OPACITY === "number" ? Cfg.OPACITY : 100)
    readonly property var card: core.card(Cfg.WIDGET_ID, results, skinSpec, preferDark, "qml", Cfg.HIVE_LABEL, cardOpacity)
    readonly property var pal: card.palette

    Plasmoid.title: card.heading
    // The desktop's own frame can be switched off from the widget's
    // toolbar, which is what makes a translucent card see-through.
    Plasmoid.backgroundHints: PlasmaCore.Types.DefaultBackground | PlasmaCore.Types.ConfigurableBackground
    toolTipMainText: "Hive · " + card.heading
    toolTipSubText: card.compact.text
    // On the desktop always show the full card; only a panel gets the compact
    // line with its popup. Plasma's default size for a new desktop applet can
    // fall below the size switch, which left the desktop widget showing only
    // its compact line (#23878).
    preferredRepresentation: Plasmoid.formFactor === PlasmaCore.Types.Planar ? fullRepresentation : compactRepresentation
    // The full card's real minimum (Layout.minimumWidth/Height below), so a
    // small desktop widget is not forced back to compact.
    switchWidth: 220
    switchHeight: 80

    // request GETs one read-only widget path and hands back the HTTP status
    // (0 when the hive could not be reached) and the decoded body.
    function request(path, done) {
        var xhr = new XMLHttpRequest();
        xhr.onreadystatechange = function () {
            if (xhr.readyState !== XMLHttpRequest.DONE) {
                return;
            }
            var body = null;
            if (xhr.status === 200) {
                try {
                    body = JSON.parse(xhr.responseText);
                } catch (e) {
                    body = null;
                }
            }
            var digest = xhr.getResponseHeader("X-Hive-Skin-Digest");
            if (digest) {
                root.liveSkinDigest = digest;
            }
            done(xhr.status, body);
        };
        xhr.open("GET", Cfg.HIVE_URL + path);
        xhr.setRequestHeader("X-Hive-Widget-Token", Cfg.WIDGET_KEY);
        xhr.send();
    }

    function poll() {
        var paths = core.dataPaths(Cfg.WIDGET_ID);
        var next = {};
        var pending = paths.length;
        paths.forEach(function (p) {
            request(p, function (code, body) {
                next[p] = { code: code, data: body };
                pending -= 1;
                if (pending === 0) {
                    root.results = next;
                }
            });
        });
        var now = Date.now();
        if (core.skinDue(now, skinFetchedAt, liveSkinDigest, core.skinDigest(skinSpec), Cfg.SKIN_MODE)) {
            skinFetchedAt = now;
            request(core.skinPath(Cfg.TARGET, Cfg.SKIN_MODE), function (code, body) {
                // A refused or failed skin read drops back to the plain palette.
                root.skinSpec = code === 200 ? body : null;
            });
        }
    }

    Timer {
        interval: Cfg.REFRESH_MS
        running: true
        repeat: true
        triggeredOnStart: true
        onTriggered: root.poll()
    }

    compactRepresentation: MouseArea {
        Layout.minimumWidth: compactRow.implicitWidth
        onClicked: root.expanded = !root.expanded
        RowLayout {
            id: compactRow
            anchors.centerIn: parent
            spacing: 4
            Text {
                text: "●"
                color: root.card.online ? root.pal.ok : root.pal.error
                font.pixelSize: 10
            }
            Text {
                text: root.card.compact.text
                color: Kirigami.Theme.textColor
                font.family: root.pal.font
                font.bold: true
            }
        }
    }

    fullRepresentation: Rectangle {
        id: cardRect
        Layout.preferredWidth: root.card.widget === "activity-detail" ? 340 : root.card.widget === "activity" ? 300 : 260
        Layout.preferredHeight: body.implicitHeight + 28
        Layout.minimumWidth: 220
        Layout.minimumHeight: 80
        color: root.pal.background
        radius: root.pal.radius
        border.color: root.pal.border
        border.width: 1

        ColumnLayout {
            id: body
            anchors.fill: parent
            anchors.margins: 14
            spacing: 3
            // A translucent card gets a soft shadow so text stays readable.
            layer.enabled: root.pal.textShadow
            layer.effect: MultiEffect {
                shadowEnabled: true
                shadowColor: "#99000000"
                shadowBlur: 0.4
                shadowHorizontalOffset: 0
                shadowVerticalOffset: 1
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 6
                Text {
                    text: root.card.heading
                    color: root.pal.text
                    font.family: root.pal.font
                    font.pixelSize: 13
                    font.bold: true
                    font.letterSpacing: 1
                }
                Rectangle {
                    visible: !!root.card.badge
                    color: root.card.badge ? root.card.badge.background : "transparent"
                    radius: 6
                    implicitWidth: badgeText.implicitWidth + 10
                    implicitHeight: badgeText.implicitHeight + 2
                    Text {
                        id: badgeText
                        anchors.centerIn: parent
                        text: root.card.badge ? root.card.badge.text : ""
                        color: root.card.badge ? root.card.badge.color : root.pal.text
                        font.pixelSize: 8
                        font.bold: true
                    }
                }
                Item { Layout.fillWidth: true }
                Text {
                    text: root.card.live.text
                    color: root.card.live.color
                    font.family: root.pal.font
                    font.pixelSize: 8
                }
            }

            Repeater {
                model: root.card.blocks
                delegate: ColumnLayout {
                    id: blockItem
                    required property var modelData
                    readonly property var b: modelData
                    Layout.fillWidth: true
                    spacing: 2

                    // note: one line of muted or error text
                    Text {
                        visible: blockItem.b.type === "note"
                        Layout.fillWidth: true
                        text: blockItem.b.text || ""
                        color: blockItem.b.color || root.pal.muted
                        wrapMode: Text.Wrap
                        font.family: root.pal.font
                        font.pixelSize: 10
                    }

                    // heading: a small uppercase label
                    Text {
                        visible: blockItem.b.type === "heading"
                        text: blockItem.b.text || ""
                        color: blockItem.b.color || root.pal.muted
                        font.family: root.pal.font
                        font.pixelSize: 8
                        font.capitalization: Font.AllUppercase
                        font.letterSpacing: 0.6
                    }

                    // divider: a hairline between sections
                    Rectangle {
                        visible: blockItem.b.type === "divider"
                        Layout.fillWidth: true
                        Layout.topMargin: 4
                        Layout.bottomMargin: 2
                        implicitHeight: 1
                        color: blockItem.b.color || root.pal.border
                    }

                    // status: dot, headline and a right-hand word
                    RowLayout {
                        visible: blockItem.b.type === "status"
                        Layout.fillWidth: true
                        spacing: 8
                        Rectangle {
                            implicitWidth: 9
                            implicitHeight: 9
                            radius: 4.5
                            color: blockItem.b.color || root.pal.muted
                        }
                        Text {
                            text: blockItem.b.text || ""
                            color: blockItem.b.color || root.pal.text
                            font.family: root.pal.font
                            font.pixelSize: 14
                            font.bold: true
                        }
                        Item { Layout.fillWidth: true }
                        Text {
                            text: blockItem.b.right || ""
                            color: blockItem.b.rightColor || root.pal.muted
                            font.family: root.pal.font
                            font.pixelSize: 9
                        }
                    }

                    // big: one large number with a side note and a caption
                    ColumnLayout {
                        visible: blockItem.b.type === "big"
                        spacing: 0
                        RowLayout {
                            spacing: 8
                            Text {
                                text: blockItem.b.text || ""
                                color: blockItem.b.color || root.pal.text
                                font.family: root.pal.font
                                font.pixelSize: 26
                                font.bold: true
                            }
                            Text {
                                visible: !!blockItem.b.side
                                text: blockItem.b.side || ""
                                color: blockItem.b.sideColor || root.pal.muted
                                font.family: root.pal.font
                                font.pixelSize: 10
                            }
                        }
                        Text {
                            text: blockItem.b.sub || ""
                            color: blockItem.b.subColor || root.pal.muted
                            font.family: root.pal.font
                            font.pixelSize: 9
                        }
                    }

                    // stats and summary: a row of labelled numbers
                    RowLayout {
                        visible: blockItem.b.type === "stats" || blockItem.b.type === "summary"
                        Layout.fillWidth: true
                        spacing: 8
                        Repeater {
                            model: (blockItem.b.type === "stats" || blockItem.b.type === "summary") ? blockItem.b.items : []
                            delegate: ColumnLayout {
                                required property var modelData
                                Layout.fillWidth: true
                                spacing: 1
                                // The stat's population qualifier (what and
                                // who the number counts) travels as an
                                // accessible name: no layout, screen readers
                                // only.
                                Accessible.name: modelData.title || ""
                                Text {
                                    text: modelData.label
                                    color: modelData.labelColor || blockItem.b.labelColor || root.pal.muted
                                    font.family: root.pal.font
                                    font.pixelSize: blockItem.b.type === "summary" ? 9 : 8
                                }
                                Text {
                                    text: modelData.value
                                    color: modelData.color || root.pal.text
                                    font.family: root.pal.font
                                    font.pixelSize: blockItem.b.type === "summary" ? 11 : 18
                                    font.bold: true
                                }
                            }
                        }
                    }

                    // row: label on the left, value on the right
                    RowLayout {
                        visible: blockItem.b.type === "row"
                        Layout.fillWidth: true
                        Text {
                            text: blockItem.b.label || ""
                            color: blockItem.b.color || root.pal.muted
                            font.family: root.pal.font
                            font.pixelSize: 10
                        }
                        Item { Layout.fillWidth: true }
                        Text {
                            text: blockItem.b.value || ""
                            color: blockItem.b.valueColor || root.pal.text
                            font.family: root.pal.font
                            font.pixelSize: 10
                        }
                    }

                    // bar: the budget bar and its three labels
                    ColumnLayout {
                        visible: blockItem.b.type === "bar"
                        Layout.fillWidth: true
                        Layout.topMargin: 6
                        spacing: 2
                        Rectangle {
                            Layout.fillWidth: true
                            implicitHeight: 4
                            radius: 2
                            color: blockItem.b.track || root.pal.track
                            clip: true
                            Rectangle {
                                height: parent.height
                                width: parent.width * Math.max(0, Math.min(100, blockItem.b.pct || 0)) / 100
                                color: blockItem.b.color || root.pal.ok
                            }
                        }
                        RowLayout {
                            Layout.fillWidth: true
                            Repeater {
                                model: blockItem.b.type === "bar" ? blockItem.b.labels : []
                                delegate: Text {
                                    required property var modelData
                                    Layout.fillWidth: true
                                    text: modelData
                                    color: blockItem.b.labelColor || root.pal.muted
                                    font.family: root.pal.font
                                    font.pixelSize: 8
                                }
                            }
                        }
                    }

                    // spark: a polyline over a unit box
                    Canvas {
                        id: spark
                        visible: blockItem.b.type === "spark"
                        Layout.fillWidth: true
                        implicitHeight: visible ? 28 : 0
                        // The series and window the line draws (the core's
                        // title field), as an accessible name.
                        Accessible.name: blockItem.b.type === "spark" ? (blockItem.b.title || "") : ""
                        property var pts: blockItem.b.type === "spark" ? blockItem.b.points : []
                        onPtsChanged: requestPaint()
                        onWidthChanged: requestPaint()
                        onPaint: {
                            var ctx = getContext("2d");
                            ctx.reset();
                            if (!pts || pts.length === 0) {
                                return;
                            }
                            ctx.strokeStyle = blockItem.b.color || root.pal.info;
                            ctx.lineWidth = 1.5;
                            ctx.beginPath();
                            for (var i = 0; i < pts.length; i++) {
                                var x = pts[i][0] * (width - 2) + 1;
                                var y = pts[i][1] * (height - 2) + 1;
                                if (i === 0) {
                                    ctx.moveTo(x, y);
                                } else {
                                    ctx.lineTo(x, y);
                                }
                            }
                            ctx.stroke();
                        }
                    }

                    // gauges: the remaining-usage horseshoes
                    RowLayout {
                        visible: blockItem.b.type === "gauges"
                        Layout.fillWidth: true
                        Layout.topMargin: 6
                        Repeater {
                            model: blockItem.b.type === "gauges" ? blockItem.b.items : []
                            delegate: Canvas {
                                id: gauge
                                required property var modelData
                                Layout.fillWidth: true
                                implicitWidth: 44
                                implicitHeight: 36
                                onPaint: {
                                    var ctx = getContext("2d");
                                    ctx.reset();
                                    var cx = width / 2;
                                    var cy = 21;
                                    var r = 15;
                                    var rad = Math.PI / 180;
                                    var g = gauge.modelData;
                                    ctx.lineWidth = 3;
                                    ctx.strokeStyle = g.track;
                                    ctx.beginPath();
                                    ctx.arc(cx, cy, r, g.startDeg * rad, (g.startDeg + g.sweepDeg) * rad, false);
                                    ctx.stroke();
                                    if (g.valueDeg > 0) {
                                        ctx.strokeStyle = g.color;
                                        ctx.beginPath();
                                        ctx.arc(cx, cy, r, g.startDeg * rad, (g.startDeg + g.valueDeg) * rad, false);
                                        ctx.stroke();
                                    }
                                    ctx.fillStyle = g.textColor;
                                    ctx.font = "10px sans-serif";
                                    ctx.textAlign = "center";
                                    ctx.fillText(g.label, cx, cy + 4);
                                }
                                Component.onCompleted: requestPaint()
                            }
                        }
                    }

                    // item: one list row with an optional lead mark, chevrons,
                    // chip, right-hand note and progress bar
                    ColumnLayout {
                        visible: blockItem.b.type === "item"
                        Layout.fillWidth: true
                        spacing: 1
                        RowLayout {
                            Layout.fillWidth: true
                            spacing: 6
                            Text {
                                visible: !!blockItem.b.lead
                                text: blockItem.b.lead || ""
                                color: blockItem.b.leadColor || root.pal.muted
                                font.pixelSize: 9
                            }
                            Row {
                                visible: (blockItem.b.chevrons || 0) > 0
                                Repeater {
                                    model: blockItem.b.type === "item" ? (blockItem.b.chevrons || 0) : 0
                                    delegate: Text {
                                        required property int index
                                        text: "›"
                                        color: index <= blockItem.b.lane ? blockItem.b.chevronColor : blockItem.b.chevronTrack
                                        font.pixelSize: 11
                                    }
                                }
                            }
                            Text {
                                Layout.fillWidth: true
                                text: blockItem.b.text || ""
                                color: blockItem.b.textColor || root.pal.text
                                elide: Text.ElideRight
                                font.family: root.pal.font
                                font.pixelSize: 9
                            }
                            Rectangle {
                                visible: !!blockItem.b.chip
                                color: blockItem.b.chipBackground || root.pal.warn
                                radius: 6
                                implicitWidth: chipText.implicitWidth + 8
                                implicitHeight: chipText.implicitHeight
                                Text {
                                    id: chipText
                                    anchors.centerIn: parent
                                    text: blockItem.b.chip || ""
                                    color: blockItem.b.chipColor || root.pal.background
                                    font.pixelSize: 8
                                    font.bold: true
                                }
                            }
                            Text {
                                visible: !!blockItem.b.right
                                text: blockItem.b.right || ""
                                color: blockItem.b.rightColor || root.pal.muted
                                font.family: root.pal.font
                                font.pixelSize: 8
                            }
                        }
                        Rectangle {
                            visible: blockItem.b.barPct !== undefined
                            Layout.fillWidth: true
                            implicitHeight: 3
                            radius: 2
                            color: blockItem.b.barTrack || root.pal.track
                            clip: true
                            Rectangle {
                                height: parent.height
                                width: parent.width * Math.max(0, Math.min(100, blockItem.b.barPct || 0)) / 100
                                color: blockItem.b.barColor || root.pal.ok
                            }
                        }
                    }
                }
            }

            Item { Layout.fillHeight: true }
        }
    }
}
