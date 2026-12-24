// GNOME Shell extension: a top-bar indicator and toggle for the
// daemon (org.hopp.Daemon on the system bus). The daemon does
// all the input grabbing and USB work; this is only a front-end, so the
// hotkey keeps working even when the shell is locked, frozen or restarted.

import Clutter from 'gi://Clutter';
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

const HINT_OPACITY = 160; // of 255; dims the text in light and dark themes alike

function prettyHotkey(spec) {
    return (spec ?? '').split('+')
        .map(k => k.length <= 1 ? k.toUpperCase() : k[0].toUpperCase() + k.slice(1))
        .join('+');
}

// The connection to the daemon, shared by everything in this extension. Calls
// onChange whenever a property changes or the daemon comes or goes.
class Daemon {
    constructor(onChange) {
        this.proxy = null; // until connected
        this._cancellable = new Gio.Cancellable();
        new DaemonProxy(Gio.DBus.system, BUS_NAME, OBJECT_PATH, (proxy, error) => {
            if (error) {
                if (!error.matches(Gio.IOErrorEnum, Gio.IOErrorEnum.CANCELLED))
                    console.error(`hopp: cannot create D-Bus proxy: ${error.message}`);
                return;
            }
            this.proxy = proxy;
            this._propsId = proxy.connect('g-properties-changed', onChange);
            this._ownerId = proxy.connect('notify::g-name-owner', onChange);
            onChange();
        }, this._cancellable, Gio.DBusProxyFlags.NONE);
    }

    get running() {
        return this.proxy !== null && this.proxy.g_name_owner !== null;
    }

    // Without an owner the daemon is gone and this PC has its input back.
    get remote() {
        return this.running && this.proxy.Mode === 'remote';
    }

    destroy() {
        this._cancellable.cancel();
        if (this.proxy) {
            this.proxy.disconnect(this._propsId);
            this.proxy.disconnect(this._ownerId);
            this.proxy = null;
        }
    }
}

const Indicator = GObject.registerClass(
class KvmIndicator extends PanelMenu.Button {
    _init(extension, daemon) {
        super._init(0.0, 'hopp');
        this._extension = extension;
        this._daemon = daemon;

        this._icon = new St.Icon({icon_name: ICON_LOCAL, style_class: 'system-status-icon'});
        this.add_child(this._icon);

        this._switch = new PopupMenu.PopupSwitchMenuItem('Control other PC', false);
        this._switch.connect('toggled', (_item, state) => {
            if (!this._syncing)
                this._call(p => p.SetModeAsync(state ? 'remote' : 'local'));
        });
        this._hotkey = new St.Label({
            style_class: 'hopp-hint',
            opacity: HINT_OPACITY,
            y_expand: true,
            y_align: Clutter.ActorAlign.CENTER,
        });
        this._switch.insert_child_above(this._hotkey, this._switch.label);
        this.menu.addMenuItem(this._switch);

        // Only visible when something is wrong.
        this._statusItem = new PopupMenu.PopupMenuItem('', {reactive: false, can_focus: false});
        this._statusItem.label.add_style_class_name('hopp-hint');
        this.menu.addMenuItem(this._statusItem);

        this.menu.addMenuItem(new PopupMenu.PopupSeparatorMenuItem());
        this.menu.addAction('Settings', () => this._extension.openPreferences());

        this._lastMode = null;
        this.sync();
    }

    // What keeps the switch from working, or null if all is well.
    _problem() {
        const {proxy: p, running} = this._daemon;
        if (!running)
            return 'Hopp service is not running';
        if (!p.Connected)
            return 'Other PC is not connected';
        if (!p.Devices?.length)
            return 'No keyboard or mouse found';
        return null;
    }

    async _call(fn) {
        if (!this._daemon.proxy)
            return;
        try {
            await fn(this._daemon.proxy);
        } catch (e) {
            if (e instanceof GLib.Error)
                Gio.DBusError.strip_remote_error(e);
            Main.notifyError('hopp', e.message);
            this.sync(); // revert the switch
        }
    }

    sync() {
        const {proxy: p, running, remote} = this._daemon;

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
        // Nothing to switch to without the other PC, but always offer the way back.
        this._switch.visible = remote || (running && p.Connected === true);

        this._hotkey.text = running ? prettyHotkey(p.Hotkey) : '';
        const problem = this._problem();
        this._statusItem.label.text = problem ?? '';
        this._statusItem.visible = problem !== null;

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
});

// Turns the monitors off while the other PC has control, if `monitor-off` is
// set. Lives apart from the indicator because it must also work on the lock
// screen: this PC idles, and usually locks itself, while the other one is used.
class MonitorPower {
    constructor(daemon) {
        this._daemon = daemon;
        this._off = false;
    }

    sync() {
        this._setOff(this._daemon.remote && this._daemon.proxy.MonitorOff === true);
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
        this._setOff(false);
    }
}

export default class KvmExtension extends Extension {
    enable() {
        this._daemon = new Daemon(() => {
            this._monitorPower.sync();
            this._indicator?.sync();
        });
        this._monitorPower = new MonitorPower(this._daemon);
        this._sessionId = Main.sessionMode.connect('updated', () => this._syncIndicator());
        this._syncIndicator();
    }

    // The indicator is not shown on the lock screen.
    _syncIndicator() {
        const {currentMode, parentMode} = Main.sessionMode;
        const show = currentMode === 'user' || parentMode === 'user';
        if (show && !this._indicator) {
            this._indicator = new Indicator(this, this._daemon);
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
        this._daemon.destroy();
        this._indicator?.destroy();
        this._indicator = null;
        this._monitorPower.destroy();
        this._monitorPower = null;
        this._daemon = null;
    }
}
