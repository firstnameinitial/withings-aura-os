#!/bin/sh
# Runs ON THE AURA under stock firmware. Stop the stock updater first (sv stop updated):
# left running on 905, it downloads 1301 into the spare slot within minutes and marks it to boot.
# Reads the new root file system as a tar stream on stdin, writes it into the inactive rescue_firmware
# slot, and optionally renames the slot to next_firmware for U-Boot to swap on reboot.
# The file system is created by this device's own kernel, so its format matches what U-Boot can read.
set -e
PATH=/sbin:/usr/sbin:/bin:/usr/bin
volnum() { for d in /sys/class/ubi/ubi0_*; do [ "$(cat $d/name)" = "$1" ] && { echo "${d##*_}"; return 0; }; done; return 1; }
grep -q "^ubi0:firmware / ubifs" /proc/mounts || { echo "root is not ubi0:firmware, refusing"; exit 1; }
N=$(volnum rescue_firmware) || { echo "no rescue_firmware volume"; exit 1; }
sv stop updated >/dev/null 2>&1 || true
grep -q rescue_firmware /proc/mounts && { echo "target slot is mounted, refusing"; exit 1; }
[ -s /etc/userfs/wpa_supplicant.conf ] && [ -s /etc/userfs/auth/shadow ] || { echo "run prepare-data.sh first"; exit 1; }
echo "erasing slot ubi0_$N"; ubiupdatevol /dev/ubi0_$N -t
mkdir -p /tmp/new; mount -t ubifs ubi0:rescue_firmware /tmp/new
echo "unpacking"; tar xf - -C /tmp/new
[ -e /tmp/new/dev/console ] || { mknod -m 600 /tmp/new/dev/console c 5 1; mknod -m 666 /tmp/new/dev/null c 1 3; mknod -m 666 /tmp/new/dev/zero c 1 5; }
sync
[ -s /tmp/new/uImage ] && [ -s /tmp/new/withings-wsd01b.dtb ] && [ -x /tmp/new/usr/bin/aurad ] && [ -x /tmp/new/sbin/init ] && [ -n "$(find /tmp/new/lib/modules -name brcmfmac.ko 2>/dev/null)" ] || { echo "image incomplete, NOT switching"; umount /tmp/new; exit 1; }
md5sum /tmp/new/uImage /tmp/new/usr/bin/aurad; df -h /tmp/new | tail -1
umount /tmp/new
if [ "$1" = "--switch" ]; then
  # U-Boot swaps the slots at the next start when it finds a volume called next_firmware
  ubirename /dev/ubi0 rescue_firmware next_firmware
  for d in /sys/class/ubi/ubi0_*; do echo "$d: $(cat $d/name)"; done
  echo "switched; reboot to start the new system"
else
  echo "written but not switched (run again with --switch, or ubirename by hand)"
fi
