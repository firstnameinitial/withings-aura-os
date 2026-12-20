// SPDX-License-Identifier: GPL-2.0-only
/*
 * Clean-room AT42QT2120 capacitive touch & slider driver for Withings Aura (WSD01B).
 *
 * Exposes:
 *   - Top capacitive pad as EV_KEY / KEY_UP (103)
 *   - Side capacitive slider touch as EV_KEY / KEY_SPACE (57)
 *   - Side capacitive slider position as EV_ABS / ABS_Y (0..255)
 *
 * On probe, remove and shutdown, reads status registers 2..5 so the open-drain
 * /CHANGE interrupt line (GPIO 17) is guaranteed released high before reboot.
 */

#include <linux/i2c.h>
#include <linux/input.h>
#include <linux/interrupt.h>
#include <linux/module.h>
#include <linux/of.h>

#define QT2120_REG_CHIP_ID	0
#define QT2120_REG_DET_STATUS	2
#define QT2120_REG_KEY_STAT_LO	3
#define QT2120_REG_KEY_STAT_HI	4
#define QT2120_REG_SLIDER_POS	5
#define QT2120_REG_CALIBRATE	6
#define QT2120_REG_LP_MODE	8
#define QT2120_REG_DI		11
#define QT2120_REG_TRD		12
#define QT2120_REG_SLIDER_OPT	14
#define QT2120_REG_CHARGE_TIME	15
#define QT2120_REG_KEY_DTHR(n)	(16 + (n))
#define QT2120_REG_KEY_CTRL(n)	(28 + (n))
#define QT2120_REG_KEY_PULSE(n)	(40 + (n))

#define QT2120_DET_TDET		BIT(0)
#define QT2120_DET_SDET		BIT(1)
#define QT2120_KEY3_MASK	BIT(3)

struct wsd_slider {
	struct i2c_client *client;
	struct input_dev *input;
	bool btn_pressed;
	bool slider_active;
};

static void wsd_slider_clear_irq(struct i2c_client *client)
{
	i2c_smbus_read_byte_data(client, QT2120_REG_DET_STATUS);
	i2c_smbus_read_byte_data(client, QT2120_REG_KEY_STAT_LO);
	i2c_smbus_read_byte_data(client, QT2120_REG_KEY_STAT_HI);
	i2c_smbus_read_byte_data(client, QT2120_REG_SLIDER_POS);
}

static irqreturn_t wsd_slider_irq(int irq, void *dev_id)
{
	struct wsd_slider *priv = dev_id;
	struct i2c_client *client = priv->client;
	struct input_dev *input = priv->input;
	int det, klow, pos;

	det = i2c_smbus_read_byte_data(client, QT2120_REG_DET_STATUS);
	klow = i2c_smbus_read_byte_data(client, QT2120_REG_KEY_STAT_LO);
	i2c_smbus_read_byte_data(client, QT2120_REG_KEY_STAT_HI);
	pos = i2c_smbus_read_byte_data(client, QT2120_REG_SLIDER_POS);

	if (det < 0 || klow < 0 || pos < 0)
		return IRQ_HANDLED;

	if ((det & QT2120_DET_TDET) && (klow & QT2120_KEY3_MASK)) {
		if (!priv->btn_pressed) {
			input_report_key(input, KEY_UP, 1);
			priv->btn_pressed = true;
		}
	} else if (priv->btn_pressed) {
		input_report_key(input, KEY_UP, 0);
		priv->btn_pressed = false;
	}

	if (det & QT2120_DET_SDET) {
		if (pos != 0 && pos != 255) {
			if (!priv->slider_active) {
				input_report_key(input, KEY_SPACE, 1);
				input_sync(input);
				priv->slider_active = true;
			}
			input_report_abs(input, ABS_Y, pos);
		}
	} else if (priv->slider_active) {
		input_report_key(input, KEY_SPACE, 0);
		priv->slider_active = false;
	}

	input_sync(input);
	return IRQ_HANDLED;
}

static int wsd_slider_init_hw(struct i2c_client *client)
{
	static const struct {
		u8 reg;
		u8 val;
	} init_seq[] = {
		{ QT2120_REG_LP_MODE,      1 },
		{ QT2120_REG_DI,           2 },
		{ QT2120_REG_TRD,          40 },
		{ QT2120_REG_SLIDER_OPT,   0x80 },
		{ QT2120_REG_CHARGE_TIME,  1 },
		{ QT2120_REG_KEY_DTHR(0),  40 },
		{ QT2120_REG_KEY_DTHR(1),  40 },
		{ QT2120_REG_KEY_DTHR(2),  40 },
		{ QT2120_REG_KEY_DTHR(3),  154 },
		{ QT2120_REG_KEY_PULSE(0), 0x61 },
		{ QT2120_REG_KEY_PULSE(1), 0x61 },
		{ QT2120_REG_KEY_PULSE(2), 0x61 },
		{ QT2120_REG_KEY_PULSE(3), 0x62 },
		{ QT2120_REG_KEY_CTRL(0),  0 },
		{ QT2120_REG_KEY_CTRL(1),  0 },
		{ QT2120_REG_KEY_CTRL(2),  0 },
		{ QT2120_REG_KEY_CTRL(3),  0 },
		{ QT2120_REG_KEY_CTRL(4),  1 },
		{ QT2120_REG_KEY_CTRL(5),  1 },
		{ QT2120_REG_KEY_CTRL(6),  1 },
		{ QT2120_REG_KEY_CTRL(7),  1 },
		{ QT2120_REG_KEY_CTRL(8),  1 },
		{ QT2120_REG_KEY_CTRL(9),  1 },
		{ QT2120_REG_KEY_CTRL(10), 1 },
		{ QT2120_REG_KEY_CTRL(11), 1 },
		{ QT2120_REG_CALIBRATE,    1 },
	};
	int chip_id, ret;
	size_t i;

	chip_id = i2c_smbus_read_byte_data(client, QT2120_REG_CHIP_ID);
	if (chip_id < 0)
		return chip_id;

	dev_info(&client->dev, "AT42QT2120 chip ID 0x%02x\n", chip_id);

	for (i = 0; i < ARRAY_SIZE(init_seq); i++) {
		ret = i2c_smbus_write_byte_data(client, init_seq[i].reg,
						init_seq[i].val);
		if (ret < 0)
			return ret;
	}

	wsd_slider_clear_irq(client);
	return 0;
}

static int wsd_slider_probe(struct i2c_client *client)
{
	struct wsd_slider *priv;
	struct input_dev *input;
	int ret;

	if (!i2c_check_functionality(client->adapter, I2C_FUNC_SMBUS_BYTE_DATA))
		return -EOPNOTSUPP;

	if (client->irq <= 0)
		return dev_err_probe(&client->dev, -EINVAL, "missing IRQ\n");

	priv = devm_kzalloc(&client->dev, sizeof(*priv), GFP_KERNEL);
	if (!priv)
		return -ENOMEM;

	input = devm_input_allocate_device(&client->dev);
	if (!input)
		return -ENOMEM;

	priv->client = client;
	priv->input = input;
	i2c_set_clientdata(client, priv);

	input->name = "wsd_slider";
	input->phys = "i2c-1/0x1c";
	input->id.bustype = BUS_I2C;
	input->dev.parent = &client->dev;

	input_set_capability(input, EV_KEY, KEY_UP);
	input_set_capability(input, EV_KEY, KEY_SPACE);
	input_set_abs_params(input, ABS_Y, 0, 255, 0, 0);

	ret = wsd_slider_init_hw(client);
	if (ret)
		return dev_err_probe(&client->dev, ret, "hardware init failed\n");

	ret = devm_request_threaded_irq(&client->dev, client->irq, NULL,
					wsd_slider_irq,
					IRQF_TRIGGER_FALLING | IRQF_ONESHOT,
					"wsd_slider", priv);
	if (ret)
		return dev_err_probe(&client->dev, ret, "IRQ request failed\n");

	ret = input_register_device(input);
	if (ret)
		return ret;

	/* Clear any IRQ latched between init and IRQ registration */
	wsd_slider_clear_irq(client);
	return 0;
}

static void wsd_slider_remove(struct i2c_client *client)
{
	wsd_slider_clear_irq(client);
}

static void wsd_slider_shutdown(struct i2c_client *client)
{
	wsd_slider_clear_irq(client);
}

static const struct i2c_device_id wsd_slider_id[] = {
	{ "wsdslider" },
	{ }
};
MODULE_DEVICE_TABLE(i2c, wsd_slider_id);

static const struct of_device_id wsd_slider_of_match[] = {
	{ .compatible = "withings,wsd01-slider" },
	{ .compatible = "wsdslider" },
	{ }
};
MODULE_DEVICE_TABLE(of, wsd_slider_of_match);

static struct i2c_driver wsd_slider_driver = {
	.driver = {
		.name = "wsd_slider",
		.of_match_table = wsd_slider_of_match,
	},
	.probe = wsd_slider_probe,
	.remove = wsd_slider_remove,
	.shutdown = wsd_slider_shutdown,
	.id_table = wsd_slider_id,
};
module_i2c_driver(wsd_slider_driver);

MODULE_DESCRIPTION("AT42QT2120 touch and slider input driver for WSD01B");
MODULE_LICENSE("GPL");
