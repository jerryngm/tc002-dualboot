/*
 * ZKSWE Wi-Fi/BT power management driver ("zkswe,net-pm") for SigmaStar SSD210
 * Cleanroom implementation matching TC002 DTB (/soc/netRF) and aic8800_bsp.ko ABI.
 */
#include <linux/delay.h>
#include <linux/device.h>
#include <linux/gpio.h>
#include <linux/module.h>
#include <linux/mutex.h>
#include <linux/of.h>
#include <linux/of_gpio.h>
#include <linux/platform_device.h>
#include <linux/slab.h>
#include <linux/string.h>

extern void sigmastar_mmc_rescan_card(unsigned int slot, unsigned int insert);

struct zkswe_net_pm_data {
	int gpio_module_pwr;
	int gpio_ldo_wifien;
	enum of_gpio_flags wifien_active;
	int gpio_ldo_bten;
	enum of_gpio_flags bten_active;
	struct mutex lock;
	u32 is_sdio;
	u32 bus_index;
	int wifi_state;
	int bt_state;
};

static struct zkswe_net_pm_data *g_net_pm;

static void set_gpio_active(int gpio, int active_level, int on)
{
	if (!gpio_is_valid(gpio))
		return;
	gpio_set_value(gpio, on ? (active_level ? 1 : 0) : (active_level ? 0 : 1));
}

static int parse_on_off(const char *buf, int *val_out)
{
	unsigned long v;

	if (sysfs_streq(buf, "on")) {
		*val_out = 1;
		return 0;
	}
	if (sysfs_streq(buf, "off")) {
		*val_out = 0;
		return 0;
	}
	if (kstrtoul(buf, 0, &v) == 0 && (v == 0 || v == 1)) {
		*val_out = (int)v;
		return 0;
	}
	return -EINVAL;
}

int sunxi_wlan_get_bus_index(void)
{
	if (!g_net_pm)
		return 0;
	return (int)g_net_pm->bus_index;
}
EXPORT_SYMBOL(sunxi_wlan_get_bus_index);

void sunxi_wlan_set_status(int on)
{
	if (!g_net_pm)
		return;
	mutex_lock(&g_net_pm->lock);
	g_net_pm->wifi_state = on ? 1 : 0;
	mutex_unlock(&g_net_pm->lock);
}
EXPORT_SYMBOL(sunxi_wlan_set_status);

void sunxi_wlan_set_power(int on)
{
	int en = on ? 1 : 0;

	if (!g_net_pm)
		return;

	mutex_lock(&g_net_pm->lock);
	if (gpio_is_valid(g_net_pm->gpio_module_pwr))
		gpio_set_value(g_net_pm->gpio_module_pwr, en);
	set_gpio_active(g_net_pm->gpio_ldo_wifien, g_net_pm->wifien_active, en);
	g_net_pm->wifi_state = en;
	mutex_unlock(&g_net_pm->lock);
}
EXPORT_SYMBOL(sunxi_wlan_set_power);

static ssize_t state_wifi_show(struct device *dev,
			       struct device_attribute *attr, char *buf)
{
	struct zkswe_net_pm_data *d = dev_get_drvdata(dev);
	int state;

	mutex_lock(&d->lock);
	state = d->wifi_state;
	mutex_unlock(&d->lock);
	return sprintf(buf, "%s\n", state ? "on" : "off");
}

static ssize_t state_wifi_store(struct device *dev,
				struct device_attribute *attr,
				const char *buf, size_t count)
{
	struct zkswe_net_pm_data *d = dev_get_drvdata(dev);
	int val = 0;

	if (parse_on_off(buf, &val) != 0)
		return -EINVAL;

	mutex_lock(&d->lock);
	if (val != d->wifi_state) {
		if (gpio_is_valid(d->gpio_module_pwr))
			gpio_set_value(d->gpio_module_pwr, val);
		set_gpio_active(d->gpio_ldo_wifien, d->wifien_active, val);
		d->wifi_state = val;
		if (d->is_sdio) {
			msleep(30);
			sigmastar_mmc_rescan_card(d->bus_index, val ? 1U : 0U);
		}
	}
	mutex_unlock(&d->lock);
	return count;
}

static ssize_t state_bt_show(struct device *dev,
			     struct device_attribute *attr, char *buf)
{
	struct zkswe_net_pm_data *d = dev_get_drvdata(dev);
	int state;

	mutex_lock(&d->lock);
	state = d->bt_state;
	mutex_unlock(&d->lock);
	return sprintf(buf, "%s\n", state ? "on" : "off");
}

static ssize_t state_bt_store(struct device *dev,
			      struct device_attribute *attr,
			      const char *buf, size_t count)
{
	struct zkswe_net_pm_data *d = dev_get_drvdata(dev);
	int val = 0;

	if (parse_on_off(buf, &val) != 0)
		return -EINVAL;

	mutex_lock(&d->lock);
	if (val != d->bt_state) {
		set_gpio_active(d->gpio_ldo_bten, d->bten_active, val);
		d->bt_state = val;
	}
	mutex_unlock(&d->lock);
	return count;
}

static ssize_t force_power_store(struct device *dev,
				 struct device_attribute *attr,
				 const char *buf, size_t count)
{
	struct zkswe_net_pm_data *d = dev_get_drvdata(dev);
	int val = 0;

	if (parse_on_off(buf, &val) != 0)
		return -EINVAL;

	mutex_lock(&d->lock);
	if (gpio_is_valid(d->gpio_module_pwr))
		gpio_set_value(d->gpio_module_pwr, val);
	set_gpio_active(d->gpio_ldo_wifien, d->wifien_active, val);
	d->wifi_state = val;
	mutex_unlock(&d->lock);
	return count;
}

static DEVICE_ATTR_RW(state_wifi);
static DEVICE_ATTR_RW(state_bt);
static DEVICE_ATTR_WO(force_power);

static struct attribute *zkswe_net_pm_attrs[] = {
	&dev_attr_state_wifi.attr,
	&dev_attr_state_bt.attr,
	&dev_attr_force_power.attr,
	NULL,
};

static const struct attribute_group zkswe_net_pm_attr_group = {
	.attrs = zkswe_net_pm_attrs,
};

static int zkswe_net_pm_probe(struct platform_device *pdev)
{
	struct device_node *np = pdev->dev.of_node;
	struct zkswe_net_pm_data *d;
	enum of_gpio_flags flags = 0;
	int ret;

	d = devm_kzalloc(&pdev->dev, sizeof(*d), GFP_KERNEL);
	if (!d)
		return -ENOMEM;

	mutex_init(&d->lock);
	d->gpio_module_pwr = -EINVAL;
	d->gpio_ldo_wifien = -EINVAL;
	d->gpio_ldo_bten = -EINVAL;
	d->wifien_active = 1;
	d->bten_active = 1;

	if (np) {
		d->gpio_module_pwr = of_get_named_gpio(np, "module_pwr", 0);
		if (gpio_is_valid(d->gpio_module_pwr)) {
			if (devm_gpio_request_one(&pdev->dev, d->gpio_module_pwr,
						  GPIOF_OUT_INIT_LOW, "net_module_pwr") != 0) {
				dev_warn(&pdev->dev, "failed to request module_pwr gpio %d\n",
					 d->gpio_module_pwr);
				d->gpio_module_pwr = -EINVAL;
			}
		}

		d->gpio_ldo_wifien = of_get_named_gpio_flags(np, "ldo_wifien", 0, &flags);
		d->wifien_active = flags ? 1 : 0;
		if (gpio_is_valid(d->gpio_ldo_wifien)) {
			unsigned long init_flag = d->wifien_active ?
				GPIOF_OUT_INIT_LOW : GPIOF_OUT_INIT_HIGH;
			if (devm_gpio_request_one(&pdev->dev, d->gpio_ldo_wifien,
						  init_flag, "net_ldo_wifien") != 0) {
				dev_warn(&pdev->dev, "failed to request ldo_wifien gpio %d\n",
					 d->gpio_ldo_wifien);
				d->gpio_ldo_wifien = -EINVAL;
			}
		}

		flags = 0;
		d->gpio_ldo_bten = of_get_named_gpio_flags(np, "ldo_bten", 0, &flags);
		d->bten_active = flags ? 1 : 0;
		if (gpio_is_valid(d->gpio_ldo_bten)) {
			unsigned long init_flag = d->bten_active ?
				GPIOF_OUT_INIT_LOW : GPIOF_OUT_INIT_HIGH;
			if (devm_gpio_request_one(&pdev->dev, d->gpio_ldo_bten,
						  init_flag, "net_ldo_bten") != 0) {
				dev_warn(&pdev->dev, "failed to request ldo_bten gpio %d\n",
					 d->gpio_ldo_bten);
				d->gpio_ldo_bten = -EINVAL;
			}
		}

		of_property_read_u32(np, "is_sdio", &d->is_sdio);
		of_property_read_u32(np, "sdio_idx", &d->bus_index);
	}

	platform_set_drvdata(pdev, d);
	g_net_pm = d;

	ret = sysfs_create_group(&pdev->dev.kobj, &zkswe_net_pm_attr_group);
	if (ret) {
		g_net_pm = NULL;
		return ret;
	}

	dev_info(&pdev->dev,
		 "zkswe_net_pm probed (pwr=%d wifien=%d/%d bten=%d/%d sdio=%u idx=%u)\n",
		 d->gpio_module_pwr, d->gpio_ldo_wifien, (int)d->wifien_active,
		 d->gpio_ldo_bten, (int)d->bten_active, d->is_sdio, d->bus_index);
	return 0;
}

static int zkswe_net_pm_remove(struct platform_device *pdev)
{
	sysfs_remove_group(&pdev->dev.kobj, &zkswe_net_pm_attr_group);
	g_net_pm = NULL;
	return 0;
}

static const struct of_device_id zkswe_net_pm_of_match[] = {
	{ .compatible = "zkswe,net-pm" },
	{ }
};
MODULE_DEVICE_TABLE(of, zkswe_net_pm_of_match);

static struct platform_driver zkswe_net_pm_driver = {
	.driver = {
		.name = "net_pm",
		.of_match_table = zkswe_net_pm_of_match,
	},
	.probe = zkswe_net_pm_probe,
	.remove = zkswe_net_pm_remove,
};

static int __init zkswe_net_pm_init(void)
{
	return platform_driver_register(&zkswe_net_pm_driver);
}
module_init(zkswe_net_pm_init);

static void __exit zkswe_net_pm_exit(void)
{
	platform_driver_unregister(&zkswe_net_pm_driver);
}
module_exit(zkswe_net_pm_exit);

MODULE_LICENSE("GPL");
MODULE_DESCRIPTION("ZKSWE Wi-Fi/BT RF power manager for TC002");
