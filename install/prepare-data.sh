#!/bin/sh
# Runs ON THE AURA under the stock firmware. Writes the new system's settings into the user volume.
# Nothing here touches a firmware slot. Secrets never leave the device.
set -e
PATH=/sbin:/usr/sbin:/bin:/usr/bin
U=/etc/userfs
D="/etc/config/user/nm/v2/ethernet:eth1/wifi:bcm:eth1"
mkdir -p $U/auth/ssh $U/dropbear
chmod 700 $U/auth $U/auth/ssh
# WiFi: reuse the networks the stock firmware already knows (stored as 64-hex keys)
{
  echo "ctrl_interface=/run/wpa_supplicant"
  echo "country=$(sed 's/^[A-Z]*://' /etc/config/user/nm/v2/wifi_country 2>/dev/null || echo 00)"
  n=$(sed 's/^[A-Z]*://' "$D/slot_cnt"); i=0
  while [ $i -lt $n ]; do
    ssid=$(sed 's/^[A-Z]*://' "$D/slot_$i/ssid"); key=$(sed 's/^[A-Z]*://' "$D/slot_$i/wpakey")
    [ -n "$ssid" ] && [ ${#key} -eq 64 ] && printf 'network={\n\tssid="%s"\n\tpsk=%s\n\tpriority=%d\n}\n' "$ssid" "$key" $((10-i))
    i=$((i+1))
  done
} > $U/wpa_supplicant.conf
chmod 600 $U/wpa_supplicant.conf
grep -c "network=" $U/wpa_supplicant.conf | sed 's/^/wifi networks written: /'
# root login: same password hash as now, plus the SSH public key passed on stdin
grep '^root:' /etc/shadow > $U/auth/shadow; chmod 600 $U/auth/shadow
cat > $U/auth/ssh/authorized_keys; chmod 600 $U/auth/ssh/authorized_keys
echo "ssh keys installed: $(grep -c . $U/auth/ssh/authorized_keys)"
# trial: the new system switches itself back after this many seconds unless confirmed
echo "${TRIAL_SECONDS:-600}" > $U/trial
sync; ls -la $U $U/auth
