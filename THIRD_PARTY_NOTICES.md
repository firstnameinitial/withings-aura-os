# Source and third-party notices

Project source is licensed under GPL-3.0-only unless noted below.

Linux kernel drivers (`kernel/drivers/*.c`) are licensed under GPL-2.0-only and
the device tree (`kernel/imx28-withings-wsd01b.dts`) under GPL-2.0-or-later to
match the upstream Linux kernel.

Linux 6.12 LTS, Buildroot, BusyBox, Dropbear, wpa_supplicant, BlueZ, BlueALSA,
ALSA, mpg123, Avahi, OpenSSL, libsodium, libplist, libgcrypt, nqptp,
shairport-sync and FFmpeg are fetched from upstream during the image build and
retain their own licences.

No vendor firmware, kernel binary, device tree, radio firmware blob, audio
sequence or flash dump is distributed in this repository. Users extract the
Broadcom BCM4330 radio firmware, ALSA mixer state and optional legacy chroot
binaries from their own device backup using `image/extract-stock.sh` and
`legacy/build-legacy.sh`.

LED calibration tables, touch input keycodes, GPIO numbers and WPP TLV tags
retained in source are hardware and protocol interoperability parameters, not
vendor firmware payloads.
