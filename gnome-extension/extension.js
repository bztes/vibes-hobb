// GNOME Shell extension: a top-bar indicator and toggle for the
// daemon (org.hopp.Daemon on the system bus). The daemon does
// all the input grabbing and USB work; this is only a front-end, so the
// hotkey keeps working even when the shell is locked, frozen or restarted.

import Gio from 'gi://Gio';
import GLib from 'gi://GLib';
import GObject from 'gi://GObject';
import St from 'gi://St';

import {Extension} from 'resource:///org/gnome/shell/extensions/extension.js';
import * as Main from 'resource:///org/gnome/shell/ui/main.js';
import * as PanelMenu from 'resource:///org/gnome/shell/ui/panelMenu.js';
import * as PopupMenu from 'resource:///org/gnome/shell/ui/popupMenu.js';

const BUS_NAME = 'org.hopp.Daemon';
const OBJECT_PATH = '/org/hopp/Daemon';
const IFACE_XML = `
<node>
  <interface name="org.hopp.Daemon1">
    <method name="Toggle"/>
    <method name="SetMode"><arg type="s" name="mode" direction="in"/></method>
    <property name="Mode" type="s" access="read"/>
    <property name="Connected" type="b" access="read"/>
    <property name="Backend" type="s" access="read"/>
    <property name="Hotkey" type="s" access="read"/>
    <property name="Devices" type="as" access="read"/>
    <property name="MonitorOff" type="b" access="read"/>
  </interface>
</node>`;
const DaemonProxy = Gio.DBusProxy.makeProxyWrapper(IFACE_XML);

// org.gnome.Mutter.DisplayConfig PowerSaveMode values
const POWER_SAVE_ON = 0;
const POWER_SAVE_OFF = 3;

const ICON_LOCAL = 'input-keyboard-symbolic';
const ICON_REMOTE = 'video-display-symbolic';

function prettyHotkey(spec) {
    return (spec ?? '').split('+')
        .map(k => k.length <= 1 ? k.toUpperCase() : k[0].toUpperCase() + k.slice(1))
        .join('+');
}

const Indicator = GObject.registerClass(
class KvmIndicator extends PanelMenu.Button {
    _init(extension) {
        super._init(0.0, 'hopp');
        this._extension = extension;

        this._icon = new St.Icon({icon_name: ICON_LOCAL, style_class: 'system-status-icon'});
        this.add_child(this._icon);

        this._switch = new PopupMenu.PopupSwitchMenuItem('Control other PC', false);
        this._switch.connect('toggled', (_item, state) => {
            if (!this._syncing)
                this._call(p => p.SetModeAsync(state ? 'remote' : 'local'));
        });
        this.menu.addMenuItem(this._switch);
        this.menu.addMenuItem(new PopupMenu.PopupSeparatorMenuItem());

        this._statusItem = this._infoItem();
        this._hotkeyItem = this._infoItem();
        this._devicesItem = this._infoItem();
        this.menu.addMenuItem(new PopupMenu.PopupSeparatorMenuItem());
        this.menu.addAction('Settings…', () => this._extension.openPreferences());

        this._lastMode = null;
        this._proxy = null;
        this._cancellable = new Gio.Cancellable();
        new DaemonProxy(Gio.DBus.system, BUS_NAME, OBJECT_PATH, (proxy, error) => {
            if (error) {
                if (!error.matches(Gio.IOErrorEnum, Gio.IOErrorEnum.CANCELLED))
                    console.error(`hopp: cannot create D-Bus proxy: ${error.message}`);
                return;
            }
            this._proxy = proxy;
            this._propsId = proxy.connect('g-properties-changed', () => this._sync());
            this._ownerId = proxy.connect('notify::g-name-owner', () => this._sync());
            this._sync();
        }, this._cancellable, Gio.DBusProxyFlags.NONE);

        this._sync();
    }

    _infoItem() {
        const item = new PopupMenu.PopupMenuItem('', {reactive: false, can_focus: false});
        item.label.add_style_class_name('hopp-status');
        this.menu.addMenuItem(item);
        return item;
    }

    async _call(fn) {
        if (!this._proxy)
            return;
        try {
            await fn(this._proxy);
        } catch (e) {
            if (e instanceof GLib.Error)
                Gio.DBusError.strip_remote_error(e);
            Main.notifyError('hopp', e.message);
            this._sync(); // revert the switch
        }
    }

    _sync() {
        const p = this._proxy;
        const running = p !== null && p.g_name_owner !== null;
        const remote = running && p.Mode === 'remote';

        this._icon.icon_name = remote ? ICON_REMOTE : ICON_LOCAL;
        this._icon.remove_style_class_name('hopp-remote');
        this._icon.remove_style_class_name('hopp-offline');
        if (remote)
            this._icon.add_style_class_name('hopp-remote');
        else if (!running || !p.Connected)
            this._icon.add_style_class_name('hopp-offline');

        this._syncing = true;
        this._switch.setToggleState(remote);
        this._syncing = false;
        this._switch.setSensitive(running);

        if (!running) {
            this._statusItem.label.text = 'hopp service is not running';
            this._hotkeyItem.label.text = 'sudo systemctl enable --now hopp';
            this._devicesItem.visible = false;
        } else {
            this._statusItem.label.text = p.Connected
                ? `Target connected (${p.Backend})`
                : `Target not connected (${p.Backend})`;
            this._hotkeyItem.label.text = `Hotkey: ${prettyHotkey(p.Hotkey)}`;
            const devs = p.Devices ?? [];
            this._devicesItem.label.text = devs.length
                ? `Devices: ${devs.join(', ')}`
                : 'No keyboards or mice grabbed';
            this._devicesItem.visible = true;
        }

        const mode = running ? p.Mode : null;
        if (this._lastMode !== null && mode !== null && mode !== this._lastMode)
            this._showOsd(mode === 'remote');
        this._lastMode = mode;
    }

    _showOsd(remote) {
        const icon = new Gio.ThemedIcon({name: remote ? ICON_REMOTE : ICON_LOCAL});
        const label = remote ? 'Keyboard & mouse → other PC' : 'Keyboard & mouse → this PC';
        Main.osdWindowManager.showAll(icon, label, null, null);
    }

    destroy() {
        this._cancellable.cancel();
        if (this._proxy) {
            this._proxy.disconnect(this._propsId);
            this._proxy.disconnect(this._ownerId);
            this._proxy = null;
        }
        super.destroy();
    }
});

// Turns the monitors off while the other PC has control, if `monitor-off` is
// set. Lives apart from the indicator because it must also work on the lock
// screen: this PC idles, and usually locks itself, while the other one is used.
class MonitorPower {
    constructor() {
        this._off = false;
        this._cancellable = new Gio.Cancellable();
        new DaemonProxy(Gio.DBus.system, BUS_NAME, OBJECT_PATH, (proxy, error) => {
            if (error) {
                if (!error.matches(Gio.IOErrorEnum, Gio.IOErrorEnum.CANCELLED))
                    console.error(`hopp: cannot create D-Bus proxy: ${error.message}`);
                return;
            }
            this._proxy = proxy;
            this._propsId = proxy.connect('g-properties-changed', () => this._sync());
            this._ownerId = proxy.connect('notify::g-name-owner', () => this._sync());
            this._sync();
        }, this._cancellable, Gio.DBusProxyFlags.NONE);
    }

    _sync() {
        const p = this._proxy;
        // Without an owner the daemon is gone and this PC has its input back.
        this._setOff(p.g_name_owner !== null && p.Mode === 'remote' && p.MonitorOff === true);
    }

    _setOff(off) {
        if (off === this._off)
            return; // in particular, never wake monitors we didn't turn off
        this._off = off;
        Gio.DBus.session.call(
            'org.gnome.Mutter.DisplayConfig', '/org/gnome/Mutter/DisplayConfig',
            'org.freedesktop.DBus.Properties', 'Set',
            new GLib.Variant('(ssv)', ['org.gnome.Mutter.DisplayConfig', 'PowerSaveMode',
                new GLib.Variant('i', off ? POWER_SAVE_OFF : POWER_SAVE_ON)]),
            null, Gio.DBusCallFlags.NONE, -1, null, (conn, res) => {
                try {
                    conn.call_finish(res);
                } catch (e) {
                    console.error(`hopp: cannot turn monitors ${off ? 'off' : 'on'}: ${e.message}`);
                }
            });
    }

    destroy() {
        this._cancellable.cancel();
        if (this._proxy) {
            this._proxy.disconnect(this._propsId);
            this._proxy.disconnect(this._ownerId);
            this._proxy = null;
        }
        this._setOff(false);
    }
}

export default class KvmExtension extends Extension {
    enable() {
        this._monitorPower = new MonitorPower();
        this._sessionId = Main.sessionMode.connect('updated', () => this._syncIndicator());
        this._syncIndicator();
    }

    // The indicator is not shown on the lock screen.
    _syncIndicator() {
        const {currentMode, parentMode} = Main.sessionMode;
        const show = currentMode === 'user' || parentMode === 'user';
        if (show && !this._indicator) {
            this._indicator = new Indicator(this);
            Main.panel.addToStatusArea(this.uuid, this._indicator);
        } else if (!show) {
            this._indicator?.destroy();
            this._indicator = null;
        }
    }

    // unlock-dialog is in session-modes so that the monitors stay off when this
    // PC locks itself while the other one has control (see MonitorPower).
    disable() {
        Main.sessionMode.disconnect(this._sessionId);
        this._sessionId = null;
        this._indicator?.destroy();
        this._indicator = null;
        this._monitorPower.destroy();
        this._monitorPower = null;
    }
}
