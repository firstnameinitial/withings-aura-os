# Source and third-party notices

Project source is licensed under GPL-3.0-only unless noted below.

Buildroot, BusyBox, Dropbear, wpa_supplicant, BlueZ, BlueALSA, ALSA, mpg123,
Avahi, mbedTLS, shairport-sync and FFmpeg are fetched from upstream during the
image build and retain their own licences.

No vendor firmware, kernel binary, device tree, radio firmware blob, audio
sequence or flash dump is distributed in this repository. Users extract the
stock kernel, device trees, kernel modules, radio firmware, ALSA mixer state
and optional legacy chroot binaries from their own device backup using
`image/extract-stock.sh` and `legacy/build-legacy.sh`.

LED calibration tables, touch input keycodes, GPIO numbers and WPP TLV tags
retained in source are hardware and protocol interoperability parameters, not
vendor firmware payloads.
