// SPDX-License-Identifier: GPL-2.0
/*
 * Cleanroom rotary knob quadrature driver for Ulanzi TC002 ("zkswe,ssd-knob").
 * Matches the stock input device identity ("knob_key", EV_ABS/ABS_X) and
 * quadrature transition encoding expected by awtrix-tc002d / libzkgui.
 */

#include <linux/module.h>
#include <linux/platform_device.h>
#include <linux/of.h>
#include <linux/of_gpio.h>
#include <linux/gpio.h>
#include <linux/input.h>
#include <linux/interrupt.h>
#include <linux/hrtimer.h>
#include <linux/ktime.h>
#include <linux/workqueue.h>
#include <linux/mutex.h>
#include <linux/slab.h>
#include <linux/spinlock.h>

struct zkswe_knob_data {
	int gpio_a;
	int gpio_b;
	int irq_a;
	int irq_b;
	struct input_dev *input;
	struct mutex lock;
	spinlock_t irq_lock;
	struct hrtimer timer;
	struct work_struct work;
	u8 last;
	bool use_irq;
	bool active;
};

static void zkswe_knob_report_abs_force(struct zkswe_knob_data *kd, int val)
{
	unsigned long flags;

	/*
	 * Reset cached ABS_X value to -1 (outside 0..255) so Linux input core
	 * does not suppress consecutive detents with the same quadrature code.
	 */
	spin_lock_irqsave(&kd->irq_lock, flags);
	input_abs_set_val(kd->input, ABS_X, -1);
	input_report_abs(kd->input, ABS_X, val);
	input_sync(kd->input);
	spin_unlock_irqrestore(&kd->irq_lock, flags);
}

static irqreturn_t zkswe_knob_irq_a(int irq, void *dev_id)
{
	struct zkswe_knob_data *kd = dev_id;
	int val = gpio_get_value(kd->gpio_b) ? 11 : 1;

	zkswe_knob_report_abs_force(kd, val);
	return IRQ_HANDLED;
}

static irqreturn_t zkswe_knob_irq_b(int irq, void *dev_id)
{
	struct zkswe_knob_data *kd = dev_id;
	int val = gpio_get_value(kd->gpio_a) ? 13 : 8;

	zkswe_knob_report_abs_force(kd, val);
	return IRQ_HANDLED;
}

static void zkswe_knob_work_fn(struct work_struct *work)
{
	struct zkswe_knob_data *kd = container_of(work, struct zkswe_knob_data, work);
	u8 state;

	mutex_lock(&kd->lock);
	state = (gpio_get_value(kd->gpio_a) ? 1 : 0) |
		(gpio_get_value(kd->gpio_b) ? 2 : 0);
	if ((kd->last & 0x03) != state) {
		kd->last = (u8)(((kd->last << 2) | state) & 0xff);
		input_report_abs(kd->input, ABS_X, kd->last & 0x0f);
		input_sync(kd->input);
	}
	mutex_unlock(&kd->lock);
}

static enum hrtimer_restart zkswe_knob_timer_fn(struct hrtimer *timer)
{
	struct zkswe_knob_data *kd = container_of(timer, struct zkswe_knob_data, timer);

	if (!kd->active)
		return HRTIMER_NORESTART;

	schedule_work(&kd->work);
	hrtimer_forward_now(timer, ktime_set(0, 1000000));
	return HRTIMER_RESTART;
}

static int zkswe_knob_probe(struct platform_device *pdev)
{
	struct device *dev = &pdev->dev;
	struct device_node *np = dev->of_node;
	struct zkswe_knob_data *kd;
	int ret;

	if (!np)
		return -ENODEV;

	kd = devm_kzalloc(dev, sizeof(*kd), GFP_KERNEL);
	if (!kd)
		return -ENOMEM;

	kd->irq_a = -1;
	kd->irq_b = -1;
	mutex_init(&kd->lock);
	spin_lock_init(&kd->irq_lock);
	INIT_WORK(&kd->work, zkswe_knob_work_fn);
	hrtimer_init(&kd->timer, CLOCK_MONOTONIC, HRTIMER_MODE_REL);
	kd->timer.function = zkswe_knob_timer_fn;

	kd->gpio_a = of_get_named_gpio(np, "knob_A", 0);
	if (!gpio_is_valid(kd->gpio_a)) {
		dev_err(dev, "invalid knob_A gpio: %d\n", kd->gpio_a);
		return kd->gpio_a < 0 ? kd->gpio_a : -EINVAL;
	}

	kd->gpio_b = of_get_named_gpio(np, "knob_B", 0);
	if (!gpio_is_valid(kd->gpio_b)) {
		dev_err(dev, "invalid knob_B gpio: %d\n", kd->gpio_b);
		return kd->gpio_b < 0 ? kd->gpio_b : -EINVAL;
	}

	ret = gpio_request(kd->gpio_a, "knob_a");
	if (ret)
		return ret;
	gpio_direction_input(kd->gpio_a);

	ret = gpio_request(kd->gpio_b, "knob_b");
	if (ret)
		goto err_free_gpio_a;
	gpio_direction_input(kd->gpio_b);

	kd->input = input_allocate_device();
	if (!kd->input) {
		ret = -ENOMEM;
		goto err_free_gpio_b;
	}

	kd->input->name = "knob_key";
	kd->input->id.bustype = BUS_HOST;
	kd->input->id.vendor = 0xdead;
	kd->input->id.product = 0xbeef;
	kd->input->id.version = 0x28bb;
	kd->input->dev.parent = dev;
	set_bit(EV_ABS, kd->input->evbit);
	input_set_abs_params(kd->input, ABS_X, 0, 255, 0, 0);

	ret = input_register_device(kd->input);
	if (ret) {
		dev_err(dev, "failed to register knob_key input device: %d\n", ret);
		input_free_device(kd->input);
		goto err_free_gpio_b;
	}

	platform_set_drvdata(pdev, kd);

	kd->irq_a = gpio_to_irq(kd->gpio_a);
	kd->irq_b = gpio_to_irq(kd->gpio_b);
	if (kd->irq_a >= 0 && kd->irq_b >= 0) {
		ret = request_irq(kd->irq_a, zkswe_knob_irq_a,
				  IRQF_TRIGGER_FALLING, "knob_A", kd);
		if (ret == 0) {
			ret = request_irq(kd->irq_b, zkswe_knob_irq_b,
					  IRQF_TRIGGER_RISING, "knob_B", kd);
			if (ret == 0) {
				kd->use_irq = true;
				dev_info(dev, "knob_key registered (irq mode %d/%d)\n",
					 kd->irq_a, kd->irq_b);
				return 0;
			}
			free_irq(kd->irq_a, kd);
		}
	}

	kd->last = (u8)((gpio_get_value(kd->gpio_a) ? 1 : 0) |
			(gpio_get_value(kd->gpio_b) ? 2 : 0));
	kd->active = true;
	hrtimer_start(&kd->timer, ktime_set(0, 1000000), HRTIMER_MODE_REL);
	dev_info(dev, "knob_key registered (1ms hrtimer poll mode)\n");
	return 0;

err_free_gpio_b:
	gpio_free(kd->gpio_b);
err_free_gpio_a:
	gpio_free(kd->gpio_a);
	return ret;
}

static int zkswe_knob_remove(struct platform_device *pdev)
{
	struct zkswe_knob_data *kd = platform_get_drvdata(pdev);

	if (kd->use_irq) {
		free_irq(kd->irq_b, kd);
		free_irq(kd->irq_a, kd);
	} else {
		kd->active = false;
		hrtimer_cancel(&kd->timer);
		cancel_work_sync(&kd->work);
	}

	input_unregister_device(kd->input);
	gpio_free(kd->gpio_b);
	gpio_free(kd->gpio_a);
	return 0;
}

static const struct of_device_id zkswe_knob_of_match[] = {
	{ .compatible = "zkswe,ssd-knob" },
	{ }
};
MODULE_DEVICE_TABLE(of, zkswe_knob_of_match);

static struct platform_driver zkswe_knob_driver = {
	.probe = zkswe_knob_probe,
	.remove = zkswe_knob_remove,
	.driver = {
		.name = "knob_ssd",
		.of_match_table = zkswe_knob_of_match,
	},
};
module_platform_driver(zkswe_knob_driver);

MODULE_DESCRIPTION("Cleanroom ZKSWE SSD rotary knob driver for TC002");
MODULE_LICENSE("GPL");
