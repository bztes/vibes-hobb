VERSION  ?= 0.2.0
PREFIX   ?= /usr
DESTDIR  ?=
GOFLAGS  ?= -trimpath
EXT_UUID := hopp@hopp.local

.PHONY: all build test install install-daemon install-extension clean relay-arm64

all: build

build:
	go build $(GOFLAGS) -ldflags "-X main.version=$(VERSION) $(EXTRA_LDFLAGS)" -o hopp ./cmd/hopp

# Static binary for a Raspberry Pi relay (64-bit Raspberry Pi OS).
relay-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o hopp-arm64 ./cmd/hopp

test:
	go vet ./...
	go test ./...

install: install-daemon install-extension

install-daemon:
	install -Dm755 hopp                               $(DESTDIR)$(PREFIX)/bin/hopp
	install -Dm755 dist/setup-gadget.sh                 $(DESTDIR)$(PREFIX)/lib/hopp/setup-gadget.sh
	install -Dm644 dist/hopp.service                  $(DESTDIR)$(PREFIX)/lib/systemd/system/hopp.service
	install -Dm644 dist/hopp-relay.service            $(DESTDIR)$(PREFIX)/lib/systemd/system/hopp-relay.service
	install -Dm644 dist/org.hopp.Daemon.conf          $(DESTDIR)$(PREFIX)/share/dbus-1/system.d/org.hopp.Daemon.conf
	install -Dm644 dist/org.hopp.daemon.policy        $(DESTDIR)$(PREFIX)/share/polkit-1/actions/org.hopp.daemon.policy
	install -Dm600 dist/hopp.conf                     $(DESTDIR)/etc/hopp.conf
	install -Dm644 README.md                            $(DESTDIR)$(PREFIX)/share/doc/hopp/README.md

install-extension:
	install -Dm644 -t $(DESTDIR)$(PREFIX)/share/gnome-shell/extensions/$(EXT_UUID) \
		gnome-extension/metadata.json gnome-extension/extension.js gnome-extension/prefs.js \
		gnome-extension/stylesheet.css

clean:
	rm -f hopp hopp-arm64
