// SPDX-License-Identifier: GPL-2.0-only
/*
 * Clean-room ROHM BH1730FVC ambient light sensor driver.
 *
 * Exposes sysfs attributes on the I2C device (matching /sys/bus/i2c/devices/0-0029/lux):
 *   - lux        (millilux, using the ROHM BH1730FVC datasheet piecewise-linear model)
 *   - data0      (raw visible + IR channel)
 *   - data1      (raw IR channel)
 *   - gain       (1, 2, 64 or 128)
 *   - timing     (integration cycles 1..255, each 2.7 ms; default 38 = 102.6 ms)
 *   - coef_cover (cover attenuation coefficient x100; default 923)
 *   - power_state (0 = off, 1 = continuous)
 */

#include <linux/i2c.h>
#include <linux/module.h>
#include <linux/mutex.h>
#include <linux/of.h>
#include <linux/sysfs.h>

#define BH1730_CMD		0x80
#define BH1730_REG_CONTROL	0x00
#define BH1730_REG_TIMING	0x01
#define BH1730_REG_GAIN		0x07
#define BH1730_REG_PART_ID	0x12
#define BH1730_REG_DATA0	0x14
#define BH1730_REG_DATA1	0x16

#define BH1730_CTL_POWER	BIT(0)
#define BH1730_CTL_ADC_EN	BIT(1)

#define BH1730_DEFAULT_ITIME	0xda	/* 256 - 218 = 38 cycles = 102.6 ms */
#define BH1730_DEFAULT_GAIN_REG	0x03	/* 128x */
#define BH1730_DEFAULT_COVER	923	/* WSD01B diffuser cover factor x100 */

struct bh1730_data {
	struct i2c_client *client;
	struct mutex lock;
	u32 gain;
	u32 timing_tenths_ms;
	u32 coef_cover;
	u8 timing_reg;
};

static const u32 bh1730_gain_table[] = { 1, 2, 64, 128 };

static int bh1730_read_byte(struct bh1730_data *d, u8 reg)
{
	return i2c_smbus_read_byte_data(d->client, BH1730_CMD | reg);
}

static int bh1730_write_byte(struct bh1730_data *d, u8 reg, u8 val)
{
	return i2c_smbus_write_byte_data(d->client, BH1730_CMD | reg, val);
}

static int bh1730_read_word(struct bh1730_data *d, u8 reg)
{
	return i2c_smbus_read_word_data(d->client, BH1730_CMD | reg);
}

static ssize_t data0_show(struct device *dev, struct device_attribute *attr,
			  char *buf)
{
	struct bh1730_data *d = dev_get_drvdata(dev);
	int val;

	mutex_lock(&d->lock);
	val = bh1730_read_word(d, BH1730_REG_DATA0);
	mutex_unlock(&d->lock);
	if (val < 0)
		return val;

	return sysfs_emit(buf, "%u\n", (u16)val);
}
static DEVICE_ATTR_RO(data0);

static ssize_t data1_show(struct device *dev, struct device_attribute *attr,
			  char *buf)
{
	struct bh1730_data *d = dev_get_drvdata(dev);
	int val;

	mutex_lock(&d->lock);
	val = bh1730_read_word(d, BH1730_REG_DATA1);
	mutex_unlock(&d->lock);
	if (val < 0)
		return val;

	return sysfs_emit(buf, "%u\n", (u16)val);
}
static DEVICE_ATTR_RO(data1);

static ssize_t lux_show(struct device *dev, struct device_attribute *attr,
			char *buf)
{
	struct bh1730_data *d = dev_get_drvdata(dev);
	int r0, r1;
	u32 d0, d1, ratio, c0, c1, val, mlux;

	mutex_lock(&d->lock);
	r0 = bh1730_read_word(d, BH1730_REG_DATA0);
	if (r0 < 0) {
		mutex_unlock(&d->lock);
		return r0;
	}
	r1 = bh1730_read_word(d, BH1730_REG_DATA1);
	if (r1 < 0) {
		mutex_unlock(&d->lock);
		return r1;
	}

	d0 = (u16)r0;
	d1 = (u16)r1;

	if (d0 == 0) {
		mlux = 0;
	} else {
		ratio = (1000 * d1) / d0;
		if (ratio < 260) {
			c0 = 1290;
			c1 = 2733;
		} else if (ratio <= 549) {
			c0 = 795;
			c1 = 859;
		} else if (ratio <= 1089) {
			c0 = 510;
			c1 = 345;
		} else if (ratio <= 2129) {
			c0 = 276;
			c1 = 130;
		} else {
			c0 = 0;
			c1 = 0;
		}

		if (c0 * d0 > c1 * d1) {
			val = (c0 * d0 - c1 * d1) / d->gain;
			val = (1000 * val) / d->timing_tenths_ms;
			mlux = (val * d->coef_cover) / 100;
		} else {
			mlux = 0;
		}
	}

	mutex_unlock(&d->lock);
	return sysfs_emit(buf, "%u\n", mlux);
}
static DEVICE_ATTR_RO(lux);

static ssize_t gain_show(struct device *dev, struct device_attribute *attr,
			 char *buf)
{
	struct bh1730_data *d = dev_get_drvdata(dev);

	return sysfs_emit(buf, "%u\n", d->gain);
}

static ssize_t gain_store(struct device *dev, struct device_attribute *attr,
			  const char *buf, size_t count)
{
	struct bh1730_data *d = dev_get_drvdata(dev);
	unsigned long val;
	u8 reg;
	int ret;

	ret = kstrtoul(buf, 0, &val);
	if (ret)
		return ret;

	switch (val) {
	case 1:   reg = 0; break;
	case 2:   reg = 1; break;
	case 64:  reg = 2; break;
	case 128: reg = 3; break;
	default:  return -EINVAL;
	}

	mutex_lock(&d->lock);
	ret = bh1730_write_byte(d, BH1730_REG_GAIN, reg);
	if (!ret)
		d->gain = bh1730_gain_table[reg];
	mutex_unlock(&d->lock);

	return ret ? ret : count;
}
static DEVICE_ATTR_RW(gain);

static ssize_t timing_show(struct device *dev, struct device_attribute *attr,
			   char *buf)
{
	struct bh1730_data *d = dev_get_drvdata(dev);

	return sysfs_emit(buf, "%u\n", 256 - d->timing_reg);
}

static ssize_t timing_store(struct device *dev, struct device_attribute *attr,
			    const char *buf, size_t count)
{
	struct bh1730_data *d = dev_get_drvdata(dev);
	unsigned long cycles;
	u8 reg;
	int ret;

	ret = kstrtoul(buf, 0, &cycles);
	if (ret || cycles < 1 || cycles > 255)
		return -EINVAL;

	reg = 256 - cycles;
	mutex_lock(&d->lock);
	ret = bh1730_write_byte(d, BH1730_REG_TIMING, reg);
	if (!ret) {
		d->timing_reg = reg;
		d->timing_tenths_ms = cycles * 27;
	}
	mutex_unlock(&d->lock);

	return ret ? ret : count;
}
static DEVICE_ATTR_RW(timing);

static ssize_t coef_cover_show(struct device *dev,
			       struct device_attribute *attr, char *buf)
{
	struct bh1730_data *d = dev_get_drvdata(dev);

	return sysfs_emit(buf, "%u\n", d->coef_cover);
}

static ssize_t coef_cover_store(struct device *dev,
				struct device_attribute *attr,
				const char *buf, size_t count)
{
	struct bh1730_data *d = dev_get_drvdata(dev);
	unsigned long val;
	int ret;

	ret = kstrtoul(buf, 0, &val);
	if (ret || val == 0 || val > 100000)
		return -EINVAL;

	mutex_lock(&d->lock);
	d->coef_cover = val;
	mutex_unlock(&d->lock);
	return count;
}
static DEVICE_ATTR_RW(coef_cover);

static ssize_t power_state_show(struct device *dev,
				struct device_attribute *attr, char *buf)
{
	struct bh1730_data *d = dev_get_drvdata(dev);
	int val;

	mutex_lock(&d->lock);
	val = bh1730_read_byte(d, BH1730_REG_CONTROL);
	mutex_unlock(&d->lock);
	if (val < 0)
		return val;

	return sysfs_emit(buf, "%u\n", (val & BH1730_CTL_POWER) ? 1 : 0);
}

static ssize_t power_state_store(struct device *dev,
				 struct device_attribute *attr,
				 const char *buf, size_t count)
{
	struct bh1730_data *d = dev_get_drvdata(dev);
	unsigned long val;
	int ret;

	ret = kstrtoul(buf, 0, &val);
	if (ret || val > 1)
		return -EINVAL;

	mutex_lock(&d->lock);
	ret = bh1730_write_byte(d, BH1730_REG_CONTROL,
				val ? (BH1730_CTL_POWER | BH1730_CTL_ADC_EN) : 0);
	mutex_unlock(&d->lock);
	return ret ? ret : count;
}
static DEVICE_ATTR_RW(power_state);

static struct attribute *bh1730_attrs[] = {
	&dev_attr_lux.attr,
	&dev_attr_data0.attr,
	&dev_attr_data1.attr,
	&dev_attr_gain.attr,
	&dev_attr_timing.attr,
	&dev_attr_coef_cover.attr,
	&dev_attr_power_state.attr,
	NULL
};
ATTRIBUTE_GROUPS(bh1730);

static int bh1730_probe(struct i2c_client *client)
{
	struct bh1730_data *d;
	u32 cover = BH1730_DEFAULT_COVER;
	int part, ret;

	if (!i2c_check_functionality(client->adapter,
				     I2C_FUNC_SMBUS_BYTE_DATA |
				     I2C_FUNC_SMBUS_WORD_DATA))
		return -EOPNOTSUPP;

	d = devm_kzalloc(&client->dev, sizeof(*d), GFP_KERNEL);
	if (!d)
		return -ENOMEM;

	d->client = client;
	mutex_init(&d->lock);
	i2c_set_clientdata(client, d);

	part = bh1730_read_byte(d, BH1730_REG_PART_ID);
	if (part < 0)
		return dev_err_probe(&client->dev, part, "PART_ID read failed\n");

	of_property_read_u32(client->dev.of_node, "rohm,cover-coef", &cover);
	d->coef_cover = cover;
	d->timing_reg = BH1730_DEFAULT_ITIME;
	d->timing_tenths_ms = (256 - d->timing_reg) * 27;
	d->gain = bh1730_gain_table[BH1730_DEFAULT_GAIN_REG];

	ret = bh1730_write_byte(d, BH1730_REG_TIMING, d->timing_reg);
	if (ret)
		return ret;
	ret = bh1730_write_byte(d, BH1730_REG_GAIN, BH1730_DEFAULT_GAIN_REG);
	if (ret)
		return ret;
	ret = bh1730_write_byte(d, BH1730_REG_CONTROL,
				BH1730_CTL_POWER | BH1730_CTL_ADC_EN);
	if (ret)
		return ret;

	dev_info(&client->dev, "BH1730FVC ambient light sensor (part 0x%02x)\n",
		 part);
	return 0;
}

static const struct i2c_device_id bh1730_id[] = {
	{ "bh1730" },
	{ "bh1730fvc" },
	{ }
};
MODULE_DEVICE_TABLE(i2c, bh1730_id);

static const struct of_device_id bh1730_of_match[] = {
	{ .compatible = "rohm,bh1730fvc" },
	{ .compatible = "rohm,bh1730" },
	{ }
};
MODULE_DEVICE_TABLE(of, bh1730_of_match);

static struct i2c_driver bh1730_driver = {
	.driver = {
		.name = "bh1730",
		.of_match_table = bh1730_of_match,
		.dev_groups = bh1730_groups,
	},
	.probe = bh1730_probe,
	.id_table = bh1730_id,
};
module_i2c_driver(bh1730_driver);

MODULE_DESCRIPTION("ROHM BH1730FVC ambient light sensor driver");
MODULE_LICENSE("GPL");
