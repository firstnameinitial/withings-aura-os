# Withings Aura (WSD01) — auraOS

**Beta. Initial installation requires root access or opening the case for UART/TFTP
flashing; this can damage or brick your device. No warranty.**
Independent project, not affiliated with or endorsed by Withings.

Mainline **Linux 6.12 LTS** kernel, clean-room board drivers, Buildroot userland
and Go daemon (`aurad`) for the end-of-support Withings Aura bedside lamp
(WSD01B, i.MX28 ARM926EJ-S). Only the Broadcom BCM4330 Wi-Fi/Bluetooth radio
firmware and ALSA mixer state are extracted from your own device.

Provides local Home Assistant MQTT discovery (gamma-corrected 4-channel RGBW/CCT
lamp, configurable reading light, blue-free warm sunrise, alarms, sleep/nap
programmes using the on-device `/media` sound library, touch gestures,
light/temperature/sound sensors and level-only room sound activity), an MPD
speaker, a Classic AirPlay receiver (`shairport-sync`, with `AIrP` display flash
and blinking clock colon while streaming), an ESPHome-compatible passive BLE
proxy and an optional unprivileged chroot for Withings room-data upload and
Health Mate app control.

## Hardware support (Linux 6.12 LTS)

- **Mainline drivers:** `gpmi-nand` (1.8 V Spansion S34MS02G1, legacy 8-bit BCH),
  UBI/UBIFS, `brcmfmac` (BCM4330 SDIO Wi-Fi), `hci_uart` BCM (1.8 V AUART0
  Bluetooth), `tlv320aic31xx` codec, `lm75` (`atmel,at30ts74` temperature),
  `leds-pwm` (RGBW), `stmp3xxx-rtc` + hardware watchdog, `usb1` host.
- **Clean-room board drivers (`kernel/drivers/`):**
  - `wsd_slider.c` — AT42QT2120 top pad (`KEY_UP`) and side slider (`KEY_SPACE` + `ABS_Y`), GPIO 17 IRQ, clears IRQ on probe/remove/shutdown.
  - `bh1730.c` — ROHM BH1730FVC ambient light sensor (`/sys/bus/i2c/devices/0-0029/lux`).
  - `mxs-tlv320aic3100.c` — MXS SAIF0/SAIF1 machine driver (`MCLK = 64 * rate`) + active-high external amp enable GPIO (`gpio2_7`). At boot `S45audio` inverts TLV320AIC3100 Right DAC Biquad A (Page 8, `N0 = -1.0`) for the differentially wired `HPL - HPR` mono speaker amp and enables the ADC `PRB_R4` 1st-order IIR DC-blocker (Page 4, ~20 Hz HPF).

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
the inactive slot) to extract the Broadcom radio firmware and ALSA mixer state:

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

Build the Buildroot toolchain/userland, compile Linux 6.12 LTS into the overlay,
and pack `output/images/rootfs.tar`:

```sh
docker build -t aura-build image/
docker volume create aura-br
docker run --rm -v aura-br:/work -v "$PWD/image:/cfg:ro" aura-build /cfg/brbuild.sh
docker run --rm -v aura-br:/work -v "$PWD/kernel:/kernel:ro" -v "$PWD/image:/cfg" aura-build /kernel/build-kernel.sh
docker run --rm -v aura-br:/work -v "$PWD/image:/cfg" aura-build sh -c 'cd /work/buildroot-2026.11 && make rootfs-tar && cp output/images/rootfs.tar /cfg/rootfs.tar'
```

## Install

On a rooted Aura running stock firmware (or an earlier auraOS) in `ubi0:firmware`:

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
   ssh root@<aura-ip> 'sh /tmp/write-slot.sh --switch' < image/rootfs.tar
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
- SSH is key-only (`DROPBEAR_ARGS="-s"`). AirPlay runs in Classic mode (integer
  44.1 kHz ALAC; AirPlay 2 buffered AAC requires soft-float decoding that
  exceeds the FPU-less 454 MHz ARM926 CPU). Set an AirPlay password in
  `/data/airplay.pass` (first line) or disable AirPlay with `/data/airplay.off`.
- `aurad` runs as root; MQTT, MPD and the ESPHome BLE proxy (adverts only) are
  plaintext on the LAN. Keep the device on a trusted network.
- Only the Broadcom Wi-Fi/BT firmware is reused from stock; Bluetooth pairing
  (`bluetoothd`) stays off unless `/data/enable-bt-audio` exists.

Source is licensed under GPL-3.0-only (kernel drivers GPL-2.0-only, DTS
GPL-2.0-or-later); see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
Run `tests/run.sh` for host checks.
