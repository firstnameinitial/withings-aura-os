# Withings Aura (WSD01) — auraOS

**Beta. Initial installation requires root access or opening the case for UART/TFTP
flashing; this can damage or brick your device. No warranty.**
Independent project, not affiliated with or endorsed by Withings.

Replacement Buildroot userland and Go daemon (`aurad`) for the end-of-support
Withings Aura bedside lamp (i.MX28, ARM926EJ-S), reusing the stock 3.14.36 kernel
and radio firmware extracted from your own device.

Provides local Home Assistant MQTT discovery (gamma-corrected 4-channel RGBW/CCT
lamp, blue-free warm sunrise, alarms, sleep/nap programmes using the on-device
`/media` sound library, touch gestures, light/temperature/sound sensors and
level-only room sound activity), an MPD speaker, an AirPlay 1 receiver
(`shairport-sync`), an ESPHome-compatible passive BLE proxy and an optional
unprivileged chroot for Withings room-data upload and Health Mate app control.

## Obtaining access

Back up your stock flash and U-Boot environment (`fw_printenv`) before modifying
any UBI volume.

- **Stock 905 software path (tested):** units on factory 905-era firmware are
  vulnerable to the publicly documented 2017 `seqmand` CSV path traversal over
  plain HTTP. Stop the stock `updated` service immediately after gaining shell
  access (`sv stop updated`), or it will OTA the spare slot to 1301 within
  minutes. `extract-stock.sh` expects a stock **1301** rootfs dump (if 1301 is
  already in the inactive `rescue_firmware` slot, mount it read-only to dump).
- **Stock 1301:** patches the 905 `seqmand` traversal and enforces signed OTA
  packages, though parts of its cloud/update channel still communicate over
  plaintext HTTP (left as an exercise; no exploit is bundled here).
- **UART + U-Boot (3.3 V, 115200 8N1; untested end-to-end):** open the case,
  locate a working 3.3 V TX+RX console header (the obvious 3-pad header only
  exposes TX/GND; full RX pinout is not mapped here) and interrupt U-Boot during
  `bootdelay=3`. Boot stock into a root shell with:
  ```text
  setenv extra_boot_args init=/bin/sh
  run boot_internal
  ```
  From that shell, dump stock 1301 and start SSH (or copy via USB), then follow
  the Install steps below. U-Boot also supports direct `rootfs.ubifs` flashing
  over TFTP using an ASIX USB-Ethernet adapter (`asx0`): `run factory_network_start`
  (Aura `10.4.10.2`, TFTP server `10.4.10.1`), `tftpboot 0x42000000 rootfs.ubifs`,
  `ubi part fs && ubi write 0x42000000 rescue_firmware ${filesize}`,
  `ubi rename rescue_firmware next_firmware`, `reset` (`/data` must still be
  seeded).

## Build

No vendor binaries or firmware blobs are shipped in this repository. Dump your
own stock 1301 rootfs first (substitute `ubi0:rescue_firmware` if 1301 sits in
the inactive slot):

```sh
mkdir -p stock-1301-rootfs
ssh root@<aura-ip> 'mkdir -p /tmp/ro && mount -t ubifs -o ro ubi0:firmware /tmp/ro && tar cf - -C /tmp/ro .' \
  | tar xf - -C stock-1301-rootfs
./image/extract-stock.sh ./stock-1301-rootfs
```

Cross-compile `aurad` (Go 1.22+, zero external dependencies) and place it in
the overlay (`dropchroot` is compiled automatically in `post-build.sh` using
Buildroot's musl toolchain):

```sh
docker run --rm -v "$PWD/agent:/src" -w /src golang:1.23 \
  env GOOS=linux GOARCH=arm GOARM=5 CGO_ENABLED=0 go build -ldflags="-s -w" -o aurad .
install -m 755 agent/aurad image/overlay/usr/bin/aurad
```

Build the Buildroot rootfs (`output/images/rootfs.tar`):

```sh
docker build -t aura-build image/
docker volume create aura-br
docker run --rm -v aura-br:/work -v "$PWD/image:/cfg:ro" aura-build /cfg/brbuild.sh
```

## Install

On a rooted Aura running stock firmware in `ubi0:firmware`:

1. Seed `/data` (Wi-Fi networks from stock config, SSH key, trial timer):
   ```sh
   scp install/prepare-data.sh root@<aura-ip>:/tmp/
   ssh root@<aura-ip> 'sh /tmp/prepare-data.sh' < ~/.ssh/id_ed25519.pub
   ```
2. Copy `install/aurad.example.json` to `/etc/userfs/aurad.json` on the device and
   fill in your MQTT/MPD credentials and timezone.
3. Write `rootfs.tar` to the inactive `rescue_firmware` slot and switch slots:
   ```sh
   scp install/write-slot.sh root@<aura-ip>:/tmp/
   ssh root@<aura-ip> 'sh /tmp/write-slot.sh --switch' < rootfs.tar
   ```
4. Reboot. Confirm over SSH within the trial window (`touch /tmp/keep`, then
   `rm /data/trial`) or `S00trial` automatically reverts to the fallback slot.
   Holding the top pad for 20 s triggers the same fallback without SSH.

## Gestures

| Gesture | Action |
|---|---|
| Top or side tap | Default light; during sunrise or ringing alarm, stops alarm and keeps light on |
| Top or side double tap | Everything off (lamp, Aura audio/programmes, AirPlay, alarm/sunrise) |
| Top hold (1 s) | Emits `top_long` (example HA automation turns off all lights) |
| Top hold (20 s) | Recovery: switch back to fallback firmware slot |
| Side slide | Brighter / dimmer (or volume when lamp is off and audio is playing) |
| Side hold | Configurable (default: Alarm 1 on/off) |

## Optional Withings legacy chroot

`legacy/build-legacy.sh` extracts a minimal chroot from your stock 1301 rootfs
for room temperature/light uploads (`sessiond`, `logevent`). `legacy/legacy.sh`
runs those daemons unprivileged via `dropchroot` (uid 1100) with a restricted
`/dev` and read-only `/sys`. Optional Health Mate XMPP control requires
`legacy/bindlocal/bindlocal.c` compiled as `bindlocal.so` (`LD_PRELOAD`) to pin
`wppBridged` port 7685 to `127.0.0.1`; `aurad` answers the bridge socket itself:

```sh
arm-linux-gnueabi-gcc -shared -fPIC -nostdlib -marm -mfloat-abi=soft \
  -Wl,--hash-style=sysv -o legacy/bindlocal/bindlocal.so legacy/bindlocal/bindlocal.c
```

## Notes

- Root filesystem is mounted read-only; persistent state lives on `/data`.
- SSH is key-only (`DROPBEAR_ARGS="-s"`). Set an AirPlay password in
  `/data/airplay.pass` (first line) or disable AirPlay with `/data/airplay.off`.
- `aurad` runs as root; MQTT, MPD and the ESPHome BLE proxy (adverts only) are
  plaintext on the LAN. Keep the device on a trusted network.
- Kernel 3.14.36 and the Broadcom Wi-Fi/BT firmware are reused unchanged from
  stock; Bluetooth pairing (`bluetoothd`) stays off unless `/data/enable-bt-audio`
  exists.

Source is licensed under GPL-3.0-only; see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
Run `tests/run.sh` for host checks.
