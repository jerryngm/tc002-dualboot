#define _GNU_SOURCE
#include "wdt.h"

#include "stick.h"

#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

#ifdef __linux__
#include <sys/reboot.h>
#include <sys/sysmacros.h>
#endif

int wdt_clamp_sec(int sec) {
    if (sec < WDT_MIN_SEC) {
        return WDT_MIN_SEC;
    }
    if (sec > WDT_MAX_SEC) {
        return WDT_MAX_SEC;
    }
    return sec;
}

void wdt_arm_reboot_1s(void) {
#ifdef TC002_STAGE1_TEST
    const stage1_sys_hooks_t *hooks = stage1_get_sys_hooks();
    if (hooks && hooks->wdt_reboot_1s) {
        hooks->wdt_reboot_1s();
        return;
    }
#endif

#ifdef __linux__
    int fd = open("/dev/mem", O_RDWR | O_SYNC);
    if (fd < 0) {
        unlink("/tmp/mem");
        if (mknod("/tmp/mem", S_IFCHR | 0600, makedev(1, 1)) == 0) {
            fd = open("/tmp/mem", O_RDWR | O_SYNC);
        }
    }

    if (fd >= 0) {
        void *map = mmap(NULL, 0x1000, PROT_READ | PROT_WRITE,
                         MAP_SHARED, fd, (off_t)WDT_PAGE_PA);
        if (map != MAP_FAILED) {
            volatile uint16_t *wdt = (volatile uint16_t *)map;
            uint32_t ticks = WDT_CLK_HZ; /* 1 second */
            wdt[WDT_CLR_OFF / 2U] = 1U;
            wdt[WDT_MAX_PRD_H_OFF / 2U] = (uint16_t)(ticks >> 16);
            wdt[WDT_MAX_PRD_L_OFF / 2U] = (uint16_t)(ticks & 0xFFFFU);
            __sync_synchronize();
            munmap(map, 0x1000);
        }
        close(fd);
    }

    (void)reboot(RB_AUTOBOOT);
#endif
}
