// SPDX-License-Identifier: GPL-2.0-only
/*
 * Clean-room MXS SAIF + TI TLV320AIC3100 ALSA SoC machine driver for WSD01B.
 *
 * Uses SAIF0 (Tx master, MCLK = 64 * rate) and SAIF1 (Rx slave of SAIF0)
 * paired with unmodified mainline sound/soc/codecs/tlv320aic31xx.c, whose
 * built-in aic31xx_divs[] table covers 64 * rate for all standard rates
 * (8 kHz .. 192 kHz) with zero BCLK rounding error.
 */

#include <linux/gpio/consumer.h>
#include <linux/module.h>
#include <linux/of.h>
#include <linux/platform_device.h>
#include <sound/pcm_params.h>
#include <sound/soc.h>

#include "../codecs/tlv320aic31xx.h"
#include "mxs-saif.h"

struct mxs_aic3100_priv {
	struct snd_soc_card card;
	struct gpio_desc *amp_enable;
};

static int mxs_aic3100_hw_params(struct snd_pcm_substream *substream,
				 struct snd_pcm_hw_params *params)
{
	struct snd_soc_pcm_runtime *rtd = snd_soc_substream_to_rtd(substream);
	struct snd_soc_dai *codec_dai = snd_soc_rtd_to_codec(rtd, 0);
	struct snd_soc_dai *cpu_dai = snd_soc_rtd_to_cpu(rtd, 0);
	unsigned int rate = params_rate(params);
	unsigned int mclk = 64 * rate;
	int ret;

	ret = snd_soc_dai_set_sysclk(codec_dai, AIC31XX_PLL_CLKIN_MCLK, mclk,
				     SND_SOC_CLOCK_IN);
	if (ret) {
		dev_err(codec_dai->dev, "failed to set codec sysclk %u Hz: %d\n",
			mclk, ret);
		return ret;
	}

	ret = snd_soc_dai_set_sysclk(cpu_dai, MXS_SAIF_MCLK, mclk, 0);
	if (ret) {
		dev_err(cpu_dai->dev, "failed to set SAIF MCLK %u Hz: %d\n",
			mclk, ret);
		return ret;
	}

	return 0;
}

static const struct snd_soc_ops mxs_aic3100_ops = {
	.hw_params = mxs_aic3100_hw_params,
};

#define MXS_AIC3100_DAI_FMT \
	(SND_SOC_DAIFMT_I2S | SND_SOC_DAIFMT_NB_NF | SND_SOC_DAIFMT_CBC_CFC)

SND_SOC_DAILINK_DEFS(hifi_tx,
	DAILINK_COMP_ARRAY(COMP_EMPTY()),
	DAILINK_COMP_ARRAY(COMP_CODEC(NULL, "tlv320aic31xx-hifi")),
	DAILINK_COMP_ARRAY(COMP_EMPTY()));

SND_SOC_DAILINK_DEFS(hifi_rx,
	DAILINK_COMP_ARRAY(COMP_EMPTY()),
	DAILINK_COMP_ARRAY(COMP_CODEC(NULL, "tlv320aic31xx-hifi")),
	DAILINK_COMP_ARRAY(COMP_EMPTY()));

static struct snd_soc_dai_link mxs_aic3100_dai[] = {
	{
		.name		= "HiFi Tx",
		.stream_name	= "HiFi Playback",
		.dai_fmt	= MXS_AIC3100_DAI_FMT,
		.ops		= &mxs_aic3100_ops,
		.playback_only	= true,
		SND_SOC_DAILINK_REG(hifi_tx),
	}, {
		.name		= "HiFi Rx",
		.stream_name	= "HiFi Capture",
		.dai_fmt	= MXS_AIC3100_DAI_FMT,
		.ops		= &mxs_aic3100_ops,
		.capture_only	= true,
		SND_SOC_DAILINK_REG(hifi_rx),
	},
};

static const struct snd_soc_dapm_widget mxs_aic3100_widgets[] = {
	SND_SOC_DAPM_HP("Headphone Jack", NULL),
	SND_SOC_DAPM_SPK("Ext Spk", NULL),
	SND_SOC_DAPM_MIC("Mic Jack", NULL),
};

static int mxs_aic3100_probe(struct platform_device *pdev)
{
	struct device_node *np = pdev->dev.of_node;
	struct device_node *saif_np[2], *codec_np;
	struct mxs_aic3100_priv *priv;
	struct snd_soc_card *card;
	int i, ret;

	saif_np[0] = of_parse_phandle(np, "saif-controllers", 0);
	saif_np[1] = of_parse_phandle(np, "saif-controllers", 1);
	codec_np = of_parse_phandle(np, "audio-codec", 0);
	if (!saif_np[0] || !saif_np[1] || !codec_np) {
		dev_err(&pdev->dev, "missing saif-controllers or audio-codec\n");
		of_node_put(codec_np);
		of_node_put(saif_np[0]);
		of_node_put(saif_np[1]);
		return -EINVAL;
	}

	priv = devm_kzalloc(&pdev->dev, sizeof(*priv), GFP_KERNEL);
	if (!priv) {
		of_node_put(codec_np);
		of_node_put(saif_np[0]);
		of_node_put(saif_np[1]);
		return -ENOMEM;
	}

	for (i = 0; i < 2; i++) {
		mxs_aic3100_dai[i].codecs->name = NULL;
		mxs_aic3100_dai[i].codecs->of_node = codec_np;
		mxs_aic3100_dai[i].cpus->dai_name = NULL;
		mxs_aic3100_dai[i].cpus->of_node = saif_np[i];
		mxs_aic3100_dai[i].platforms->name = NULL;
		mxs_aic3100_dai[i].platforms->of_node = saif_np[i];
	}

	of_node_put(codec_np);
	of_node_put(saif_np[0]);
	of_node_put(saif_np[1]);

	/* Optional external amplifier enable GPIO */
	priv->amp_enable = devm_gpiod_get_optional(&pdev->dev, "amp-enable",
						   GPIOD_OUT_HIGH);
	if (IS_ERR(priv->amp_enable))
		return dev_err_probe(&pdev->dev, PTR_ERR(priv->amp_enable),
				     "failed to request amp-enable GPIO\n");

	ret = mxs_saif_get_mclk(0, 44100 * 64, 44100);
	if (ret == -EINVAL)
		return -EPROBE_DEFER;
	if (ret)
		return dev_err_probe(&pdev->dev, ret, "failed to get SAIF0 MCLK\n");

	card = &priv->card;
	card->dev = &pdev->dev;
	card->owner = THIS_MODULE;
	card->name = "tlv320aic3100";
	card->dai_link = mxs_aic3100_dai;
	card->num_links = ARRAY_SIZE(mxs_aic3100_dai);
	card->dapm_widgets = mxs_aic3100_widgets;
	card->num_dapm_widgets = ARRAY_SIZE(mxs_aic3100_widgets);

	if (of_property_present(np, "audio-routing")) {
		ret = snd_soc_of_parse_audio_routing(card, "audio-routing");
		if (ret) {
			mxs_saif_put_mclk(0);
			return dev_err_probe(&pdev->dev, ret,
					     "failed to parse audio-routing\n");
		}
	}

	ret = devm_snd_soc_register_card(&pdev->dev, card);
	if (ret) {
		mxs_saif_put_mclk(0);
		return dev_err_probe(&pdev->dev, ret,
				     "snd_soc_register_card failed\n");
	}

	return 0;
}

static void mxs_aic3100_remove(struct platform_device *pdev)
{
	mxs_saif_put_mclk(0);
}

static const struct of_device_id mxs_aic3100_dt_ids[] = {
	{ .compatible = "fsl,mxs-audio-tlv320aic3100" },
	{ }
};
MODULE_DEVICE_TABLE(of, mxs_aic3100_dt_ids);

static struct platform_driver mxs_aic3100_driver = {
	.driver = {
		.name = "mxs-tlv320aic3100",
		.of_match_table = mxs_aic3100_dt_ids,
	},
	.probe = mxs_aic3100_probe,
	.remove = mxs_aic3100_remove,
};
module_platform_driver(mxs_aic3100_driver);

MODULE_DESCRIPTION("MXS SAIF ALSA SoC machine driver for TLV320AIC3100");
MODULE_LICENSE("GPL");
