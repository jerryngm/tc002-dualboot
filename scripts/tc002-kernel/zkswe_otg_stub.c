// SPDX-License-Identifier: GPL-2.0
/*
 * Cleanroom USB OTG role & /dev/android_adb stub for Ulanzi TC002 ("zkswe,sstar-otg").
 * Exposes /sys/devices/soc0/soc/soc:usbotg/otg_role as "usb_host\n" so
 * stock ssd_init.sh can bind-mount /etc/otg_role_usb_device over it, and
 * registers an idle /dev/android_adb miscdevice so stock adbd sleeps in
 * adb_read instead of opening TCP port 5555 (which awtrix-tc002d blocks).
 */

#include <linux/module.h>
#include <linux/platform_device.h>
#include <linux/of.h>
#include <linux/device.h>
#include <linux/miscdevice.h>
#include <linux/fs.h>
#include <linux/wait.h>
#include <linux/sched.h>

static DECLARE_WAIT_QUEUE_HEAD(adb_stub_wq);
static bool adb_stub_closing;

static int adb_stub_open(struct inode *inode, struct file *file)
{
	return 0;
}

static ssize_t adb_stub_read(struct file *file, char __user *buf,
			     size_t count, loff_t *ppos)
{
	int ret = wait_event_interruptible(adb_stub_wq, adb_stub_closing);

	return ret ? ret : -EIO;
}

static ssize_t adb_stub_write(struct file *file, const char __user *buf,
			      size_t count, loff_t *ppos)
{
	return -EIO;
}

static const struct file_operations adb_stub_fops = {
	.owner	= THIS_MODULE,
	.open	= adb_stub_open,
	.read	= adb_stub_read,
	.write	= adb_stub_write,
	.llseek	= no_llseek,
};

static struct miscdevice android_adb_misc = {
	.minor	= MISC_DYNAMIC_MINOR,
	.name	= "android_adb",
	.fops	= &adb_stub_fops,
};

static ssize_t otg_role_show(struct device *dev,
			     struct device_attribute *attr, char *buf)
{
	return sprintf(buf, "usb_host\n");
}

static ssize_t otg_role_store(struct device *dev,
			      struct device_attribute *attr,
			      const char *buf, size_t count)
{
	return (ssize_t)count;
}

static DEVICE_ATTR_RW(otg_role);

static int zkswe_otg_stub_probe(struct platform_device *pdev)
{
	int ret;

	ret = device_create_file(&pdev->dev, &dev_attr_otg_role);
	if (ret)
		return ret;

	adb_stub_closing = false;
	ret = misc_register(&android_adb_misc);
	if (ret) {
		device_remove_file(&pdev->dev, &dev_attr_otg_role);
		return ret;
	}

	dev_info(&pdev->dev,
		 "otg_role sysfs + /dev/android_adb idle stub registered (usb_host)\n");
	return 0;
}

static int zkswe_otg_stub_remove(struct platform_device *pdev)
{
	adb_stub_closing = true;
	wake_up_interruptible(&adb_stub_wq);
	misc_deregister(&android_adb_misc);
	device_remove_file(&pdev->dev, &dev_attr_otg_role);
	return 0;
}

static const struct of_device_id zkswe_otg_stub_of_match[] = {
	{ .compatible = "zkswe,sstar-otg" },
	{ }
};
MODULE_DEVICE_TABLE(of, zkswe_otg_stub_of_match);

static struct platform_driver zkswe_otg_stub_driver = {
	.probe = zkswe_otg_stub_probe,
	.remove = zkswe_otg_stub_remove,
	.driver = {
		.name = "sstar-otg",
		.of_match_table = zkswe_otg_stub_of_match,
	},
};
module_platform_driver(zkswe_otg_stub_driver);

MODULE_DESCRIPTION("Cleanroom ZKSWE SStar OTG & /dev/android_adb idle stub for TC002");
MODULE_LICENSE("GPL");
