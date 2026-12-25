// Preferences: edits /etc/hopp.conf through the daemon's
// GetConfig/SetConfig D-Bus methods. The daemon validates every value,
// writes the file and reloads itself. Every change is saved on its own:
// switches and lists at once, text when confirmed (check mark or Enter).
// polkit asks for an admin password first and remembers it for a while.

import Adw from 'gi://Adw';
import Gio from 'gi://Gio';
import GLib from 'gi://GLib';
import Gtk from 'gi://Gtk';

import {ExtensionPreferences} from 'resource:///org/gnome/Shell/Extensions/js/extensions/prefs.js';

const BUS_NAME = 'org.hopp.Daemon';
const OBJECT_PATH = '/org/hopp/Daemon';
const IFACE = 'org.hopp.Daemon1';

const BACKENDS = [
    ['ch9329', 'CH9329 cable'],
    ['gadget', 'USB gadget (this machine)'],
    ['net', 'Network relay'],
];
const BAUDS = ['9600', '19200', '38400', '57600', '115200'];

const AUTH_TIMEOUT = 5 * 60 * 1000; // ms; leaves time to type the password

function call(method, params, replyType) {
    return new Promise((resolve, reject) => {
        Gio.DBus.system.call(BUS_NAME, OBJECT_PATH, IFACE, method, params,
            replyType ? new GLib.VariantType(replyType) : null,
            Gio.DBusCallFlags.ALLOW_INTERACTIVE_AUTHORIZATION, AUTH_TIMEOUT, null, (conn, res) => {
                try {
                    resolve(conn.call_finish(res).recursiveUnpack());
                } catch (e) {
                    if (e instanceof GLib.Error)
                        Gio.DBusError.strip_remote_error(e);
                    reject(e);
                }
            });
    });
}

function entry(title, group) {
    const row = new Adw.EntryRow({title, show_apply_button: true});
    group.add(row);
    return row;
}

function combo(title, labels, group) {
    const row = new Adw.ComboRow({title, model: Gtk.StringList.new(labels)});
    group.add(row);
    return row;
}

export default class KvmPreferences extends ExtensionPreferences {
    fillPreferencesWindow(window) {
        window.set_default_size(620, 760);
        const page = new Adw.PreferencesPage({title: 'Settings', icon_name: 'preferences-system-symbolic'});
        window.add(page);

        // Shown instead of the form when the daemon can't be reached.
        const errorGroup = new Adw.PreferencesGroup();
        const errorRow = new Adw.ActionRow({title: 'Cannot read the hopp settings'});
        errorRow.add_prefix(new Gtk.Image({icon_name: 'dialog-warning-symbolic'}));
        const retry = new Gtk.Button({label: 'Retry', valign: Gtk.Align.CENTER});
        errorRow.add_suffix(retry);
        errorGroup.add(errorRow);
        errorGroup.visible = false;
        page.add(errorGroup);

        const general = new Adw.PreferencesGroup({title: 'General'});
        page.add(general);
        const backend = combo('Backend', BACKENDS.map(b => b[1]), general);
        const hotkey = entry('Hotkey', general);
        const monitorOff = new Adw.SwitchRow({
            title: 'Turn off monitors',
            subtitle: 'While the other PC has control',
        });
        general.add(monitorOff);
        const monitorInput = entry('Monitor input of the other PC (e.g. hdmi1, empty: don’t switch)', general);

        const ch9329 = new Adw.PreferencesGroup({title: 'CH9329 cable'});
        page.add(ch9329);
        const serial = entry('Serial port', ch9329);
        const baud = combo('Baud rate', BAUDS, ch9329);
        baud.subtitle = 'Must match the chip (factory default 9600)';

        const gadget = new Adw.PreferencesGroup({title: 'USB gadget'});
        page.add(gadget);
        const hidgKbd = entry('Keyboard node', gadget);
        const hidgMouse = entry('Mouse node', gadget);

        const net = new Adw.PreferencesGroup({
            title: 'Network relay',
            description: 'The link is not encrypted; use it only on a trusted network.',
        });
        page.add(net);
        const target = entry('Relay address (host:port)', net);
        const token = new Adw.PasswordEntryRow({title: 'Token', show_apply_button: true});
        net.add(token);

        const devices = new Adw.PreferencesGroup({title: 'Devices'});
        page.add(devices);
        const auto = new Adw.SwitchRow({title: 'All keyboards and mice'});
        devices.add(auto);
        let deviceRows = []; // [path, Adw.SwitchRow]

        const form = [general, ch9329, gadget, net, devices];
        const showBackend = () => {
            const b = BACKENDS[backend.selected]?.[0];
            ch9329.visible = b === 'ch9329';
            gadget.visible = b === 'gadget';
            net.visible = b === 'net';
        };
        backend.connect('notify::selected', showBackend);
        auto.connect('notify::active', () => {
            for (const [, row] of deviceRows)
                row.sensitive = !auto.active;
        });

        let loaded = null; // values as last read from the daemon

        const collect = () => {
            const one = s => (s.trim() ? [s.trim()] : []);
            const devs = auto.active ? [] : deviceRows.filter(([, r]) => r.active).map(([p]) => p);
            return {
                'backend': [BACKENDS[backend.selected][0]],
                'hotkey': one(hotkey.text),
                'monitor-off': [String(monitorOff.active)],
                'monitor-input': one(monitorInput.text),
                'serial': one(serial.text),
                'baud': [BAUDS[baud.selected]],
                'hidg-kbd': one(hidgKbd.text),
                'hidg-mouse': one(hidgMouse.text),
                'target': one(target.text),
                'token': one(token.text),
                'device': devs,
            };
        };

        const fillDevices = (list, configured) => {
            for (const [, row] of deviceRows)
                devices.remove(row);
            deviceRows = [];
            const seen = new Set();
            const add = (path, title, subtitle, active) => {
                const row = new Adw.SwitchRow({title, subtitle, active, sensitive: !auto.active});
                devices.add(row);
                deviceRows.push([path, row]);
                row.connect('notify::active', () => {
                    // No device chosen means all of them, so show it that way.
                    if (!auto.active && !deviceRows.some(([, d]) => d.active))
                        auto.active = true;
                    save('device');
                });
                seen.add(path);
            };
            for (const [path, name, kind] of list) {
                if (kind !== '-' || configured.includes(path))
                    add(path, GLib.markup_escape_text(name, -1), `${kind} · ${path}`, configured.includes(path));
            }
            for (const path of configured.filter(p => !seen.has(p)))
                add(path, GLib.markup_escape_text(path, -1), 'not connected', true);
        };

        const load = async () => {
            try {
                const [[cfg], [list]] = await Promise.all([
                    call('GetConfig', null, '(a{sas})'),
                    call('ListInputDevices', null, '(a(sssb))'),
                ]);
                const first = k => cfg[k]?.[0] ?? '';
                backend.selected = Math.max(0, BACKENDS.findIndex(b => b[0] === first('backend')));
                hotkey.text = first('hotkey');
                monitorOff.active = first('monitor-off') === 'true';
                monitorInput.text = first('monitor-input');
                serial.text = first('serial');
                baud.selected = Math.max(0, BAUDS.indexOf(first('baud')));
                hidgKbd.text = first('hidg-kbd');
                hidgMouse.text = first('hidg-mouse');
                target.text = first('target');
                token.text = first('token');
                const configured = cfg['device'] ?? [];
                auto.active = configured.length === 0;
                fillDevices(list, configured);
                showBackend();
                loaded = collect();
                errorGroup.visible = false;
                form.forEach(g => (g.visible = true));
                showBackend();
            } catch (e) {
                errorRow.subtitle = GLib.markup_escape_text(e.message, -1);
                errorGroup.visible = true;
                form.forEach(g => (g.visible = false));
            }
        };

        const entries = {
            'hotkey': hotkey, 'monitor-input': monitorInput, 'serial': serial, 'hidg-kbd': hidgKbd,
            'hidg-mouse': hidgMouse, 'target': target, 'token': token,
        };

        // Puts back the saved value of a switch or list after a failed save.
        const revert = key => {
            const value = loaded[key];
            if (key === 'backend') {
                backend.selected = BACKENDS.findIndex(b => b[0] === value[0]);
            } else if (key === 'baud') {
                baud.selected = BAUDS.indexOf(value[0]);
            } else if (key === 'monitor-off') {
                monitorOff.active = value[0] === 'true';
            } else if (key === 'device') {
                auto.active = value.length === 0;
                for (const [path, row] of deviceRows)
                    row.active = value.includes(path);
            }
        };

        const saveNow = async keys => {
            if (!loaded)
                return;
            const now = collect();
            const changed = {};
            for (const k of keys) {
                if (JSON.stringify(now[k]) !== JSON.stringify(loaded[k]))
                    changed[k] = now[k];
            }
            if (Object.keys(changed).length === 0)
                return;
            if (changed['backend']?.[0] === 'net' && now['target'].length === 0) {
                // The daemon can't use this backend yet; saved with the address.
                window.add_toast(new Adw.Toast({title: 'Enter the relay address to use the network relay'}));
                return;
            }
            try {
                await call('SetConfig', new GLib.Variant('(a{sas})', [changed]), null);
                Object.assign(loaded, changed);
                // An emptied field goes back to its default: show it.
                const emptied = Object.keys(changed).filter(k => entries[k] && changed[k].length === 0);
                if (emptied.length > 0) {
                    const [cfg] = await call('GetConfig', null, '(a{sas})');
                    for (const k of emptied) {
                        entries[k].text = cfg[k]?.[0] ?? '';
                        loaded[k] = collect()[k];
                    }
                }
            } catch (e) {
                for (const k of Object.keys(changed)) {
                    if (entries[k])
                        entries[k].add_css_class('error'); // keep the text to correct it
                    else
                        revert(k);
                }
                window.add_toast(new Adw.Toast({title: GLib.markup_escape_text(e.message, -1), timeout: 8}));
            }
        };
        // One save at a time, in order.
        let queue = Promise.resolve();
        const save = (...keys) => {
            queue = queue.then(() => saveNow(keys)).catch(logError);
        };

        backend.connect('notify::selected', () => save('backend'));
        baud.connect('notify::selected', () => save('baud'));
        monitorOff.connect('notify::active', () => save('monitor-off'));
        auto.connect('notify::active', () => save('device'));
        for (const [key, row] of Object.entries(entries)) {
            row.connect('changed', () => row.remove_css_class('error'));
            row.connect('apply', () => (key === 'target' ? save('target', 'backend') : save(key)));
        }
        retry.connect('clicked', () => load());

        form.forEach(g => (g.visible = false));
        load();
    }
}
