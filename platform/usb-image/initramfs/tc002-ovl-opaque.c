/*
 * tc002-ovl-opaque: clears the overlayfs opaque flag of an upper-layer directory.
 *
 *   tc002-ovl-opaque clear DIR
 *
 * Exit status: 0 the flag was set and is now removed, 1 the flag was not set
 * (or the filesystem has no xattrs), 2 usage or any other error.
 * The initramfs BusyBox has no xattr applets; tc002-rootfs uses this so a user
 * directory over a project directory can never hide project files.
 */
#include <errno.h>
#include <stdio.h>
#include <string.h>
#include <sys/xattr.h>

#define OVL_OPAQUE "trusted.overlay.opaque"

int main(int argc, char **argv) {
    if (argc != 3 || strcmp(argv[1], "clear") != 0) {
        fprintf(stderr, "usage: tc002-ovl-opaque clear DIR\n");
        return 2;
    }
    if (lremovexattr(argv[2], OVL_OPAQUE) == 0) {
        return 0;
    }
    if (errno == ENODATA || errno == ENOTSUP) {
        return 1;
    }
    fprintf(stderr, "tc002-ovl-opaque: %s: %s\n", argv[2], strerror(errno));
    return 2;
}
