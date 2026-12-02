#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/ioctl.h>
#include <unistd.h>

struct oflash_otp_req {
    uint8_t page;
    uint8_t len;
    uint16_t pad;
    uint8_t *buf;
};

static void dump_hex(const char *label, const uint8_t *buf, size_t n) {
    printf("%s (%zu B):", label, n);
    for (size_t i = 0; i < n; i++) {
        printf(" %02x", buf[i]);
    }
    printf("\n");
}

int main(void) {
    int fd = open("/dev/oflash", O_RDONLY);
    if (fd < 0) {
        fprintf(stderr, "open /dev/oflash failed: errno=%d (%s)\n", errno, strerror(errno));
        return 1;
    }

    int rc = ioctl(fd, 0x40046f03UL, "ZkSe");
    printf("ioctl(0x40046f03 unlock): rc=%d errno=%d\n", rc, rc < 0 ? errno : 0);

    uint8_t devid[18];
    memset(devid, 0, sizeof(devid));
    errno = 0;
    rc = ioctl(fd, 0x80126f05UL, devid);
    printf("ioctl(0x80126f05 devid): rc=%d errno=%d\n", rc, rc < 0 ? errno : 0);
    if (rc >= 0) dump_hex("  devid", devid, 18);

    uint8_t uisec[16];
    memset(uisec, 0, sizeof(uisec));
    errno = 0;
    rc = ioctl(fd, 0x80106f06UL, uisec);
    printf("ioctl(0x80106f06 uisec): rc=%d errno=%d\n", rc, rc < 0 ? errno : 0);
    if (rc >= 0) dump_hex("  uisec", uisec, 16);

    static const unsigned long u32_cmds[] = {
        0x80046f0cUL, 0x80046f0dUL, 0x80046f0eUL, 0x80046f63UL, 0x80046f0fUL
    };
    for (size_t i = 0; i < sizeof(u32_cmds) / sizeof(u32_cmds[0]); i++) {
        uint32_t v = 0xdeadbeefU;
        errno = 0;
        rc = ioctl(fd, u32_cmds[i], &v);
        printf("ioctl(0x%08lx): rc=%d errno=%d val=0x%08x\n",
               u32_cmds[i], rc, rc < 0 ? errno : 0, v);
    }

    uint8_t st = 0xff;
    errno = 0;
    rc = ioctl(fd, 0x80016f01UL, &st);
    printf("ioctl(0x80016f01): rc=%d errno=%d val=0x%02x\n", rc, rc < 0 ? errno : 0, st);

    uint8_t pins[68];
    memset(pins, 0, sizeof(pins));
    errno = 0;
    rc = ioctl(fd, 0x80446f0aUL, pins);
    printf("ioctl(0x80446f0a pins): rc=%d errno=%d\n", rc, rc < 0 ? errno : 0);
    if (rc >= 0) {
        dump_hex("  pins[0..33]", pins, 34);
        dump_hex("  pins[34..67]", pins + 34, 34);
    }

    for (uint8_t page = 1; page <= 3; page++) {
        uint8_t otp[256];
        memset(otp, 0, sizeof(otp));
        struct oflash_otp_req req = { .page = page, .len = 255, .pad = 0, .buf = otp };
        errno = 0;
        rc = ioctl(fd, 0x80086f04UL, &req);
        printf("ioctl(0x80086f04 page=%u): rc=%d errno=%d\n", page, rc, rc < 0 ? errno : 0);
        if (rc >= 0) {
            dump_hex("  otp[0x00..0x0f]", otp + 0x00, 16);
            dump_hex("  otp[0x60..0x6f]", otp + 0x60, 16);
            dump_hex("  otp[0x70..0x7f]", otp + 0x70, 16);
            dump_hex("  otp[0x80..0x8f]", otp + 0x80, 16);
            dump_hex("  otp[0x90..0x9f]", otp + 0x90, 16);
        }
    }

    close(fd);
    return 0;
}
