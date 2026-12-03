/*
 * ZKSWE /dev/oflash OTP & security character device driver
 * Cleanroom implementation for SigmaStar SSD210 (pioneer3) matching
 * Ulanzi TC002 userspace ABI (/sbin/init, libeasyui, libzkhardware, awtrix-tc002d).
 */
#include <linux/cdev.h>
#include <linux/device.h>
#include <linux/errno.h>
#include <linux/fs.h>
#include <linux/init.h>
#include <linux/ioctl.h>
#include <linux/kernel.h>
#include <linux/module.h>
#include <linux/mutex.h>
#include <linux/notifier.h>
#include <linux/slab.h>
#include <linux/string.h>
#include <linux/uaccess.h>

extern u8 DRV_SPINOR_read_id(u8 *pu8_ids, u8 u8_bytes);
extern int DRV_SPINOR_ReadOTP(u8 page, u8 offset, u8 *buf, u32 len);
extern int DRV_SPINOR_ReadUniqueID(u32 jedec_id, u8 *buf, u8 *len_out);

#define OFLASH_IOC_STATUS_R     0x80016f01UL
#define OFLASH_IOC_UNLOCK       0x40046f03UL
#define OFLASH_IOC_OTP_READ     0x80086f04UL
#define OFLASH_IOC_OTP_WRITE    0x40086f04UL
#define OFLASH_IOC_DEVID        0x80126f05UL
#define OFLASH_IOC_UISEC        0x80106f06UL
#define OFLASH_IOC_BUF_ALLOC    0x40046f08UL
#define OFLASH_IOC_BUF_FREE     0x40046f09UL
#define OFLASH_IOC_PINMAP       0x80446f0aUL
#define OFLASH_IOC_REG0C        0x80046f0cUL
#define OFLASH_IOC_REG0D        0x80046f0dUL
#define OFLASH_IOC_REG0E        0x80046f0eUL
#define OFLASH_IOC_IS_EMMC      0x80046f0fUL
#define OFLASH_IOC_FLASH_TYPE   0x80046f63UL

struct oflash_otp_req {
	u8 page;
	u8 len;
	u16 pad;
	void __user *buf;
};

struct oflash_file_ctx {
	struct mutex lock;
	u8 *buf;
	u32 buf_len;
	int unlocked;
};

struct oflash_dev_state {
	dev_t devt;
	struct cdev cdev;
	struct class *cls;
	struct device *dev;
	struct mutex hw_lock;
	bool initialized;
	u8 otp_pages[3][256]; /* pages 1..3 */
	u8 uid_raw[32];
	u8 uid_len;
	u16 flag;
	u32 reg0c;
	u32 reg0d;
	u32 reg0e;
	u32 flash_type;
	u8 pinmap[68];
};

static struct oflash_dev_state g_oflash;
static BLOCKING_NOTIFIER_HEAD(oflash_notifier_list);

int oflash_register_notifier(struct notifier_block *nb)
{
	if (!nb)
		return 0;
	return blocking_notifier_chain_register(&oflash_notifier_list, nb);
}
EXPORT_SYMBOL(oflash_register_notifier);

int oflash_unregister_notifier(struct notifier_block *nb)
{
	if (!nb)
		return 0;
	return blocking_notifier_chain_unregister(&oflash_notifier_list, nb);
}
EXPORT_SYMBOL(oflash_unregister_notifier);

/* RFC 1321 MD5 self-contained helper */
struct zkswe_md5_ctx {
	u32 state[4];
	u32 count[2];
	u8 buffer[64];
};

static inline u32 md5_rol(u32 x, u32 n)
{
	return (x << n) | (x >> (32 - n));
}

static void md5_transform(u32 state[4], const u8 block[64])
{
	static const u32 k[64] = {
		0xd76aa478, 0xe8c7b756, 0x242070db, 0xc1bdceee,
		0xf57c0faf, 0x4787c62a, 0xa8304613, 0xfd469501,
		0x698098d8, 0x8b44f7af, 0xffff5bb1, 0x895cd7be,
		0x6b901122, 0xfd987193, 0xa679438e, 0x49b40821,
		0xf61e2562, 0xc040b340, 0x265e5a51, 0xe9b6c7aa,
		0xd62f105d, 0x02441453, 0xd8a1e681, 0xe7d3fbc8,
		0x21e1cde6, 0xc33707d6, 0xf4d50d87, 0x455a14ed,
		0xa9e3e905, 0xfcefa3f8, 0x676f02d9, 0x8d2a4c8a,
		0xfffa3942, 0x8771f681, 0x6d9d6122, 0xfde5380c,
		0xa4beea44, 0x4bdecfa9, 0xf6bb4b60, 0xbebfbc70,
		0x289b7ec6, 0xeaa127fa, 0xd4ef3085, 0x04881d05,
		0xd9d4d039, 0xe6db99e5, 0x1fa27cf8, 0xc4ac5665,
		0xf4292244, 0x432aff97, 0xab9423a7, 0xfc93a039,
		0x655b59c3, 0x8f0ccc92, 0xffeff47d, 0x85845dd1,
		0x6fa87e4f, 0xfe2ce6e0, 0xa3014314, 0x4e0811a1,
		0xf7537e82, 0xbd3af235, 0x2ad7d2bb, 0xeb86d391,
	};
	static const u8 s[64] = {
		7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22,
		5,  9, 14, 20, 5,  9, 14, 20, 5,  9, 14, 20, 5,  9, 14, 20,
		4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23,
		6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21,
	};
	u32 m[16];
	u32 a = state[0], b = state[1], c = state[2], d = state[3];
	u32 i;

	for (i = 0; i < 16; i++) {
		m[i] = (u32)block[i * 4] |
		       ((u32)block[i * 4 + 1] << 8) |
		       ((u32)block[i * 4 + 2] << 16) |
		       ((u32)block[i * 4 + 3] << 24);
	}

	for (i = 0; i < 64; i++) {
		u32 f, g, tmp;
		if (i < 16) {
			f = (b & c) | ((~b) & d);
			g = i;
		} else if (i < 32) {
			f = (d & b) | ((~d) & c);
			g = (5 * i + 1) & 15;
		} else if (i < 48) {
			f = b ^ c ^ d;
			g = (3 * i + 5) & 15;
		} else {
			f = c ^ (b | (~d));
			g = (7 * i) & 15;
		}
		tmp = d;
		d = c;
		c = b;
		b = b + md5_rol(a + f + k[i] + m[g], s[i]);
		a = tmp;
	}

	state[0] += a;
	state[1] += b;
	state[2] += c;
	state[3] += d;
}

static void zkswe_md5(const u8 *data, u32 len, u8 out[16])
{
	struct zkswe_md5_ctx ctx;
	u32 idx, pad_len, i;
	u8 bits[8];
	static const u8 pad[64] = { 0x80 };

	ctx.state[0] = 0x67452301U;
	ctx.state[1] = 0xefcdab89U;
	ctx.state[2] = 0x98badcfeU;
	ctx.state[3] = 0x10325476U;
	ctx.count[0] = len << 3;
	ctx.count[1] = len >> 29;

	i = 0;
	while (len - i >= 64) {
		md5_transform(ctx.state, data + i);
		i += 64;
	}
	idx = len - i;
	memcpy(ctx.buffer, data + i, idx);

	for (i = 0; i < 4; i++) {
		bits[i] = (u8)((ctx.count[0] >> (i * 8)) & 0xff);
		bits[i + 4] = (u8)((ctx.count[1] >> (i * 8)) & 0xff);
	}

	pad_len = (idx < 56) ? (56 - idx) : (120 - idx);
	for (i = 0; i < pad_len; i++) {
		ctx.buffer[idx++] = pad[i];
		if (idx == 64) {
			md5_transform(ctx.state, ctx.buffer);
			idx = 0;
		}
	}
	for (i = 0; i < 8; i++) {
		ctx.buffer[idx++] = bits[i];
		if (idx == 64) {
			md5_transform(ctx.state, ctx.buffer);
			idx = 0;
		}
	}

	for (i = 0; i < 4; i++) {
		out[i * 4 + 0] = (u8)(ctx.state[i] & 0xff);
		out[i * 4 + 1] = (u8)((ctx.state[i] >> 8) & 0xff);
		out[i * 4 + 2] = (u8)((ctx.state[i] >> 16) & 0xff);
		out[i * 4 + 3] = (u8)((ctx.state[i] >> 24) & 0xff);
	}
}

static const u8 oflash_read_sbox[256] = {
	0x8f, 0x3a, 0xf0, 0x7f, 0x55, 0x5c, 0x4e, 0xa0, 0x7c, 0x76, 0xe5, 0x3c, 0x48, 0xff, 0x10, 0x1c,
	0x0b, 0xf1, 0xa1, 0xe9, 0xba, 0xad, 0x88, 0x0e, 0xf3, 0x41, 0x94, 0xb7, 0xee, 0x9c, 0xa3, 0x3e,
	0xd5, 0x7e, 0x79, 0x5f, 0xa6, 0x06, 0xd4, 0xab, 0x81, 0xed, 0x2f, 0xc9, 0x53, 0x66, 0x11, 0x0a,
	0xdd, 0x4f, 0x31, 0x26, 0x1f, 0x5b, 0x43, 0x68, 0x35, 0x6c, 0xcb, 0x58, 0xce, 0x71, 0xec, 0x5d,
	0x86, 0xa8, 0x97, 0xb6, 0xd8, 0x16, 0xc8, 0xcc, 0xa5, 0x7d, 0x1d, 0x83, 0xe7, 0xa7, 0x54, 0x18,
	0x63, 0x9b, 0x67, 0xbd, 0xa9, 0xd1, 0x56, 0x98, 0xea, 0x9d, 0x42, 0x0d, 0x6f, 0xb0, 0xdc, 0x25,
	0xd2, 0xf4, 0x4a, 0xb5, 0xb2, 0xb3, 0x09, 0x1a, 0x3f, 0x50, 0xe0, 0x61, 0xc1, 0x8d, 0xbb, 0xc4,
	0x52, 0x8b, 0x27, 0x39, 0x6d, 0xe1, 0x5a, 0xbe, 0xe8, 0x19, 0xca, 0xef, 0x9f, 0x73, 0x2c, 0xf9,
	0x9a, 0xfb, 0xaf, 0xe3, 0xc0, 0x40, 0x75, 0xdf, 0xde, 0xfa, 0x6b, 0x4d, 0x07, 0x36, 0xfe, 0x2d,
	0x60, 0xc5, 0xd3, 0xd0, 0x29, 0xfc, 0x62, 0x2b, 0xbf, 0x37, 0x12, 0xfd, 0x17, 0x74, 0x21, 0xe4,
	0xa4, 0x33, 0xbc, 0x03, 0x70, 0x14, 0x02, 0xd7, 0x72, 0xc7, 0x4c, 0x8e, 0xb1, 0x64, 0x34, 0x69,
	0x99, 0x9e, 0x45, 0x57, 0x22, 0x7a, 0xc2, 0xd9, 0x46, 0x04, 0x80, 0x0c, 0x32, 0xeb, 0x15, 0xd6,
	0x65, 0x30, 0x89, 0xf6, 0x78, 0x01, 0x96, 0x05, 0xb4, 0x49, 0xe2, 0xcd, 0xc3, 0x3d, 0x28, 0x4b,
	0x44, 0x84, 0x00, 0xc6, 0xf7, 0x0f, 0x3b, 0x7b, 0xac, 0x6a, 0x2a, 0x92, 0xa2, 0xb9, 0x82, 0x5e,
	0xda, 0x6e, 0x8c, 0x08, 0xdb, 0x38, 0xf5, 0x59, 0xae, 0xf8, 0x13, 0xe6, 0x2e, 0x24, 0x85, 0x77,
	0x1b, 0x23, 0xcf, 0x47, 0xb8, 0xf2, 0x51, 0x87, 0x91, 0xaa, 0x20, 0x95, 0x1e, 0x93, 0x8a, 0x90,
};

static inline u32 get_le32(const u8 *p)
{
	return (u32)p[0] | ((u32)p[1] << 8) | ((u32)p[2] << 16) | ((u32)p[3] << 24);
}

static void oflash_load_hw_once(void)
{
	u8 ids[4] = { 0 };
	u32 jedec_id = 0;
	u8 uid_a[32], uid_b[32];
	u8 len_a = 0, len_b = 0;
	int attempt;
	u32 magic;

	mutex_lock(&g_oflash.hw_lock);
	if (g_oflash.initialized) {
		mutex_unlock(&g_oflash.hw_lock);
		return;
	}

	if (DRV_SPINOR_read_id(ids, 3) == 0)
		jedec_id = ((u32)ids[0] << 16) | ((u32)ids[1] << 8) | (u32)ids[2];

	for (attempt = 0; attempt < 3; attempt++) {
		memset(g_oflash.otp_pages, 0xff, sizeof(g_oflash.otp_pages));
		if (DRV_SPINOR_ReadOTP(1, 0, g_oflash.otp_pages[0], 255) == 0 &&
		    DRV_SPINOR_ReadOTP(2, 0, g_oflash.otp_pages[1], 255) == 0 &&
		    DRV_SPINOR_ReadOTP(3, 0, g_oflash.otp_pages[2], 255) == 0) {
			break;
		}
	}

	g_oflash.reg0d = get_le32(&g_oflash.otp_pages[0][0x64]);
	g_oflash.reg0e = get_le32(&g_oflash.otp_pages[0][0x68]);
	g_oflash.reg0c = get_le32(&g_oflash.otp_pages[0][0x6c]);
	magic = get_le32(&g_oflash.otp_pages[0][0x60]);
	if (((~magic) & 0xaa000055U) == 0U && ((magic >> 8) & 0x3fffU) > 20U)
		g_oflash.flag = 21;
	else
		g_oflash.flag = 7;

	memset(g_oflash.uid_raw, 0, sizeof(g_oflash.uid_raw));
	for (attempt = 0; attempt < 5; attempt++) {
		memset(uid_a, 0, sizeof(uid_a));
		memset(uid_b, 0, sizeof(uid_b));
		if (DRV_SPINOR_ReadUniqueID(jedec_id, uid_a, &len_a) == 0 &&
		    DRV_SPINOR_ReadUniqueID(jedec_id, uid_b, &len_b) == 0 &&
		    len_a > 0 && len_a <= sizeof(g_oflash.uid_raw) &&
		    len_a == len_b && memcmp(uid_a, uid_b, len_a) == 0) {
			memcpy(g_oflash.uid_raw, uid_a, len_a);
			g_oflash.uid_len = len_a;
			break;
		}
	}

	g_oflash.flash_type = 0; /* SPI NOR */
	memset(g_oflash.pinmap, 0, sizeof(g_oflash.pinmap));
	g_oflash.initialized = true;
	mutex_unlock(&g_oflash.hw_lock);

	pr_info("zkswe_oflash: jedec=0x%06x uid_len=%u flag=%u reg0c=0x%08x reg0e=0x%08x\n",
		jedec_id, g_oflash.uid_len, g_oflash.flag, g_oflash.reg0c, g_oflash.reg0e);
}

static int oflash_open(struct inode *inode, struct file *filp)
{
	struct oflash_file_ctx *ctx;

	oflash_load_hw_once();

	ctx = kzalloc(sizeof(*ctx), GFP_KERNEL);
	if (!ctx)
		return -ENOMEM;
	mutex_init(&ctx->lock);
	filp->private_data = ctx;
	return 0;
}

static int oflash_release(struct inode *inode, struct file *filp)
{
	struct oflash_file_ctx *ctx = filp->private_data;

	if (ctx) {
		kfree(ctx->buf);
		kfree(ctx);
		filp->private_data = NULL;
	}
	return 0;
}

static int oflash_mmap(struct file *filp, struct vm_area_struct *vma)
{
	return -ENODEV;
}

static loff_t oflash_llseek(struct file *filp, loff_t offset, int whence)
{
	struct oflash_file_ctx *ctx = filp->private_data;
	loff_t newpos;

	if (!ctx)
		return -EINVAL;

	mutex_lock(&ctx->lock);
	switch (whence) {
	case SEEK_SET:
		newpos = offset;
		break;
	case SEEK_CUR:
		newpos = filp->f_pos + offset;
		break;
	case SEEK_END:
		newpos = (loff_t)ctx->buf_len - offset;
		break;
	default:
		mutex_unlock(&ctx->lock);
		return -EINVAL;
	}
	if (newpos < 0 || newpos > (loff_t)ctx->buf_len) {
		mutex_unlock(&ctx->lock);
		return -EINVAL;
	}
	filp->f_pos = newpos;
	mutex_unlock(&ctx->lock);
	return newpos;
}

static ssize_t oflash_read(struct file *filp, char __user *ubuf, size_t count, loff_t *ppos)
{
	struct oflash_file_ctx *ctx = filp->private_data;
	size_t i, n;
	u8 *tmp;

	if (!ctx)
		return -EINVAL;

	mutex_lock(&ctx->lock);
	if (!ctx->buf || ctx->buf_len == 0) {
		mutex_unlock(&ctx->lock);
		return 0;
	}
	n = min_t(size_t, count, ctx->buf_len);
	tmp = kmalloc(n, GFP_KERNEL);
	if (!tmp) {
		mutex_unlock(&ctx->lock);
		return -ENOMEM;
	}
	for (i = 0; i < n; i++) {
		u32 j;
		u8 b = ctx->buf[i];
		for (j = 0; j < 256; j++) {
			if (b == oflash_read_sbox[j]) {
				b = (u8)j;
				break;
			}
		}
		tmp[i] = b;
	}
	if (copy_to_user(ubuf, tmp, n)) {
		kfree(tmp);
		mutex_unlock(&ctx->lock);
		return -EFAULT;
	}
	kfree(tmp);
	mutex_unlock(&ctx->lock);
	return (ssize_t)n;
}

static ssize_t oflash_write(struct file *filp, const char __user *ubuf, size_t count, loff_t *ppos)
{
	struct oflash_file_ctx *ctx = filp->private_data;

	if (!ctx)
		return -EINVAL;

	mutex_lock(&ctx->lock);
	if (!ctx->buf || count > ctx->buf_len) {
		mutex_unlock(&ctx->lock);
		return -EINVAL;
	}
	if (copy_from_user(ctx->buf, ubuf, count)) {
		mutex_unlock(&ctx->lock);
		return -EFAULT;
	}
	mutex_unlock(&ctx->lock);
	return (ssize_t)count;
}

static long oflash_ioctl(struct file *filp, unsigned int cmd, unsigned long arg)
{
	struct oflash_file_ctx *ctx = filp->private_data;
	void __user *uarg = (void __user *)arg;

	if (!ctx)
		return -EINVAL;
	if (_IOC_TYPE(cmd) != 'o')
		return -ENOTTY;

	if (cmd != OFLASH_IOC_UNLOCK && !ctx->unlocked)
		return -1;

	switch (cmd) {
	case OFLASH_IOC_UNLOCK: {
		char tag[4];
		if (copy_from_user(tag, uarg, 4))
			return -EFAULT;
		ctx->unlocked = (memcmp(tag, "ZkSe", 4) == 0) ? 1 : 0;
		return 0;
	}
	case OFLASH_IOC_DEVID: {
		u8 out[18];
		int ret;
		memset(out, 0, sizeof(out));
		if (g_oflash.uid_len > 8) {
			zkswe_md5(g_oflash.uid_raw, g_oflash.uid_len, out);
			ret = 16;
		} else {
			memcpy(out, g_oflash.uid_raw, g_oflash.uid_len);
			ret = 8;
		}
		out[16] = (u8)(g_oflash.flag & 0xff);
		out[17] = (u8)((g_oflash.flag >> 8) & 0x3f);
		if (copy_to_user(uarg, out, sizeof(out)))
			return -EFAULT;
		return ret;
	}
	case OFLASH_IOC_UISEC: {
		if (copy_to_user(uarg, &g_oflash.otp_pages[0][0x80], 16))
			return -EFAULT;
		return 16;
	}
	case OFLASH_IOC_OTP_READ: {
		struct oflash_otp_req req;
		if (copy_from_user(&req, uarg, sizeof(req)))
			return -EFAULT;
		if (req.page < 1 || req.page > 3 || req.len == 0)
			return -EINVAL;
		if (copy_to_user(req.buf, g_oflash.otp_pages[req.page - 1], req.len))
			return -EFAULT;
		return (long)req.len;
	}
	case OFLASH_IOC_OTP_WRITE:
		return -EPERM;
	case OFLASH_IOC_REG0C:
		if (copy_to_user(uarg, &g_oflash.reg0c, sizeof(u32)))
			return -EFAULT;
		return 0;
	case OFLASH_IOC_REG0D:
		if (copy_to_user(uarg, &g_oflash.reg0d, sizeof(u32)))
			return -EFAULT;
		return 0;
	case OFLASH_IOC_REG0E:
		if (copy_to_user(uarg, &g_oflash.reg0e, sizeof(u32)))
			return -EFAULT;
		return 0;
	case OFLASH_IOC_FLASH_TYPE:
		if (copy_to_user(uarg, &g_oflash.flash_type, sizeof(u32)))
			return -EFAULT;
		return 0;
	case OFLASH_IOC_STATUS_R: {
		u8 val = 0x01;
		if (copy_to_user(uarg, &val, 1))
			return -EFAULT;
		return 0;
	}
	case OFLASH_IOC_PINMAP:
		if (copy_to_user(uarg, g_oflash.pinmap, sizeof(g_oflash.pinmap)))
			return -EFAULT;
		return sizeof(g_oflash.pinmap);
	case OFLASH_IOC_BUF_ALLOC: {
		u32 sz = 0;
		u8 *nbuf;
		if (copy_from_user(&sz, uarg, sizeof(sz)))
			return -EFAULT;
		if (sz == 0 || sz > 65536)
			return -EINVAL;
		nbuf = kzalloc(sz, GFP_KERNEL);
		if (!nbuf)
			return -ENOMEM;
		mutex_lock(&ctx->lock);
		kfree(ctx->buf);
		ctx->buf = nbuf;
		ctx->buf_len = sz;
		mutex_unlock(&ctx->lock);
		return 0;
	}
	case OFLASH_IOC_BUF_FREE:
		mutex_lock(&ctx->lock);
		kfree(ctx->buf);
		ctx->buf = NULL;
		ctx->buf_len = 0;
		mutex_unlock(&ctx->lock);
		return 0;
	case OFLASH_IOC_IS_EMMC:
	default:
		return -1;
	}
}

static const struct file_operations oflash_fops = {
	.owner          = THIS_MODULE,
	.open           = oflash_open,
	.release        = oflash_release,
	.read           = oflash_read,
	.write          = oflash_write,
	.llseek         = oflash_llseek,
	.mmap           = oflash_mmap,
	.unlocked_ioctl = oflash_ioctl,
};

static int __init zkswe_oflash_init(void)
{
	int rc;

	mutex_init(&g_oflash.hw_lock);

	rc = alloc_chrdev_region(&g_oflash.devt, 0, 1, "oflash");
	if (rc) {
		pr_err("zkswe_oflash: alloc_chrdev_region failed: %d\n", rc);
		return rc;
	}

	cdev_init(&g_oflash.cdev, &oflash_fops);
	g_oflash.cdev.owner = THIS_MODULE;
	rc = cdev_add(&g_oflash.cdev, g_oflash.devt, 1);
	if (rc) {
		pr_err("zkswe_oflash: cdev_add failed: %d\n", rc);
		goto err_unreg;
	}

	g_oflash.cls = class_create(THIS_MODULE, "oflash");
	if (IS_ERR(g_oflash.cls)) {
		rc = PTR_ERR(g_oflash.cls);
		goto err_cdev;
	}

	g_oflash.dev = device_create(g_oflash.cls, NULL, g_oflash.devt, NULL, "oflash");
	if (IS_ERR(g_oflash.dev)) {
		rc = PTR_ERR(g_oflash.dev);
		goto err_class;
	}

	oflash_load_hw_once();
	pr_info("zkswe_oflash: /dev/oflash registered (%d:%d)\n",
		MAJOR(g_oflash.devt), MINOR(g_oflash.devt));
	return 0;

err_class:
	class_destroy(g_oflash.cls);
err_cdev:
	cdev_del(&g_oflash.cdev);
err_unreg:
	unregister_chrdev_region(g_oflash.devt, 1);
	return rc;
}
late_initcall(zkswe_oflash_init);

MODULE_LICENSE("GPL");
MODULE_AUTHOR("TC002 Cleanroom");
MODULE_DESCRIPTION("ZKSWE /dev/oflash OTP and device ID character driver");
