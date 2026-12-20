#!/bin/sh
# Build mainline Linux 6.12 LTS kernel, DTB and modules for Withings Aura (WSD01B)
# inside the aura-build container, using Buildroot's musl ARM926EJ-S cross-compiler.
#
# Expected mounts:
#   /work   Buildroot volume containing buildroot-2026.11/output/host/
#   /kernel This repository's kernel/ directory (read-only)
#   /cfg    This repository's image/ directory (writable; installs into /cfg/overlay/)
set -eu

KVER="${KVER:-6.12.123}"
KMAJOR="${KVER%%.*}"
KDIR="/work/linux-${KVER}"
export ARCH=arm
export CROSS_COMPILE=/work/buildroot-2026.11/output/host/bin/arm-buildroot-linux-musleabi-

[ -x "${CROSS_COMPILE}gcc" ] || {
  echo "missing Buildroot cross-compiler at ${CROSS_COMPILE}gcc; build Buildroot first" >&2
  exit 1
}

if [ ! -d "$KDIR" ]; then
  TAR="linux-${KVER}.tar.xz"
  URL="https://cdn.kernel.org/pub/linux/kernel/v${KMAJOR}.x/${TAR}"
  echo "Downloading ${URL}..."
  wget -q -O "/work/${TAR}" "$URL"
  tar xf "/work/${TAR}" -C /work
  rm -f "/work/${TAR}"
fi

cd "$KDIR"

# Install mainline DTS
cp /kernel/imx28-withings-wsd01b.dts arch/arm/boot/dts/nxp/mxs/imx28-withings-wsd01b.dts
grep -q imx28-withings-wsd01b.dtb arch/arm/boot/dts/nxp/mxs/Makefile || \
  sed -i 's/imx28-evk.dtb/imx28-evk.dtb imx28-withings-wsd01b.dtb/' arch/arm/boot/dts/nxp/mxs/Makefile

# Route SAIF0 master clocks to SAIF1 slave in DIGCTL (same as imx28-evk)
if ! grep -q "withings,wsd01" arch/arm/mach-mxs/mach-mxs.c; then
  sed -i '/eukrea_mbmx283lc_init();/a \
	else if (of_machine_is_compatible("withings,wsd01"))\
		mxs_saif_clkmux_select(MXS_DIGCTL_SAIF_CLKMUX_EXTMSTR0);' arch/arm/mach-mxs/mach-mxs.c
fi

# Install clean-room WSD01B drivers (idempotent)
cp /kernel/drivers/wsd_slider.c drivers/input/misc/wsd_slider.c
grep -q CONFIG_INPUT_WSD_SLIDER drivers/input/misc/Makefile || \
  echo 'obj-$(CONFIG_INPUT_WSD_SLIDER)		+= wsd_slider.o' >> drivers/input/misc/Makefile
if ! grep -q "config INPUT_WSD_SLIDER" drivers/input/misc/Kconfig; then
  sed -i '/^endif$/i \
config INPUT_WSD_SLIDER\
	tristate "Withings WSD01B AT42QT2120 capacitive touch/slider"\
	depends on I2C\
	help\
	  Clean-room input driver for AT42QT2120 on Withings Aura WSD01B.\
' drivers/input/misc/Kconfig
fi

cp /kernel/drivers/bh1730.c drivers/misc/bh1730.c
grep -q CONFIG_BH1730_ALS drivers/misc/Makefile || \
  echo 'obj-$(CONFIG_BH1730_ALS)		+= bh1730.o' >> drivers/misc/Makefile
if ! grep -q "config BH1730_ALS" drivers/misc/Kconfig; then
  sed -i '/^endmenu$/i \
config BH1730_ALS\
	tristate "ROHM BH1730FVC ambient light sensor"\
	depends on I2C\
	help\
	  Clean-room driver for ROHM BH1730FVC ambient light sensor.\
' drivers/misc/Kconfig
fi

cp /kernel/drivers/mxs-tlv320aic3100.c sound/soc/mxs/mxs-tlv320aic3100.c
grep -q CONFIG_SND_SOC_MXS_TLV320AIC3100 sound/soc/mxs/Makefile || \
  cat >> sound/soc/mxs/Makefile << 'EOF'
snd-soc-mxs-tlv320aic3100-y := mxs-tlv320aic3100.o
obj-$(CONFIG_SND_SOC_MXS_TLV320AIC3100) += snd-soc-mxs-tlv320aic3100.o
EOF
if ! grep -q "config SND_SOC_MXS_TLV320AIC3100" sound/soc/mxs/Kconfig; then
  sed -i '/^endif/i \
config SND_SOC_MXS_TLV320AIC3100\
	tristate "SoC Audio support for MXS boards with tlv320aic3100"\
	depends on I2C\
	select SND_SOC_TLV320AIC31XX\
	help\
	  Clean-room MXS SAIF machine driver for TI TLV320AIC3100.\
' sound/soc/mxs/Kconfig
fi

make mxs_defconfig
./scripts/kconfig/merge_config.sh -m .config /kernel/k612.fragment
make olddefconfig

make -j"$(nproc)" LOADADDR=0x40008000 uImage nxp/mxs/imx28-withings-wsd01b.dtb modules

KREL=$(make -s kernelrelease)
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT
make INSTALL_MOD_PATH="$STAGE" INSTALL_MOD_STRIP=1 modules_install
depmod -b "$STAGE" -F System.map "$KREL"
rm -f "$STAGE/lib/modules/$KREL/build" "$STAGE/lib/modules/$KREL/source"

OV=/cfg/overlay
cp arch/arm/boot/uImage "$OV/uImage"
cp arch/arm/boot/dts/nxp/mxs/imx28-withings-wsd01b.dtb "$OV/withings-wsd01b.dtb"
cp arch/arm/boot/dts/nxp/mxs/imx28-withings-wsd01b.dtb "$OV/withings-wsd01a.dtb"
rm -rf "$OV/lib/modules"
mkdir -p "$OV/lib/modules"
cp -a "$STAGE/lib/modules/$KREL" "$OV/lib/modules/$KREL"

ls -lh "$OV/uImage" "$OV/withings-wsd01b.dtb"
du -sh "$OV/lib/modules/$KREL"
