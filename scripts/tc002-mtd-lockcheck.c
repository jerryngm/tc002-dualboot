#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/ioctl.h>
#include <unistd.h>

struct mtd_info_user {
    uint8_t type;
    uint32_t flags;
    uint32_t size;
    uint32_t erasesize;
    uint32_t writesize;
    uint32_t oobsize;
    uint64_t padding;
};

struct erase_info_user {
    uint32_t start;
    uint32_t length;
};

#define MEMGETINFO _IOR('M', 1, struct mtd_info_user)
#define MEMISLOCKED _IOR('M', 23, struct erase_info_user)

int main(void) {
    for (int i = 0; i < 8; i++) {
        char path[32];
        snprintf(path, sizeof(path), "/dev/mtd/mtd%d", i);
        int fd = open(path, O_RDONLY);
        if (fd < 0 && errno == ENOENT) {
            snprintf(path, sizeof(path), "/dev/mtd%d", i);
            fd = open(path, O_RDONLY);
        }
        if (fd < 0) {
            printf("%s: open(O_RDONLY) failed: %s\n", path, strerror(errno));
            continue;
        }
        struct mtd_info_user info;
        memset(&info, 0, sizeof(info));
        if (ioctl(fd, MEMGETINFO, &info) < 0) {
            printf("%s: MEMGETINFO failed: %s\n", path, strerror(errno));
            close(fd);
            continue;
        }
        printf("%s: type=%u flags=0x%x size=0x%x (%u) erasesize=0x%x writesize=0x%x\n",
               path, info.type, info.flags, info.size, info.size, info.erasesize, info.writesize);

        uint32_t limit = (i == 0) ? info.size : info.erasesize;
        for (uint32_t off = 0; off < limit; off += info.erasesize) {
            struct erase_info_user eb = { .start = off, .length = info.erasesize };
            int rc = ioctl(fd, MEMISLOCKED, &eb);
            if (rc < 0) {
                printf("  block 0x%05x..0x%05x: MEMISLOCKED errno=%d (%s)\n",
                       off, off + info.erasesize - 1, errno, strerror(errno));
            } else {
                printf("  block 0x%05x..0x%05x: %s (rc=%d)\n",
                       off, off + info.erasesize - 1, rc ? "LOCKED" : "unlocked", rc);
            }
        }
        close(fd);
    }
    return 0;
}
