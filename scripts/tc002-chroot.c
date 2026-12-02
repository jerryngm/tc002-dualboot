#include <stdio.h>
#include <unistd.h>

int main(int argc, char **argv) {
    if (argc < 3) {
        fprintf(stderr, "usage: %s <newroot> <cmd> [args...]\n", argv[0]);
        return 127;
    }
    if (chdir(argv[1]) != 0) {
        perror("chdir(newroot)");
        return 127;
    }
    if (chroot(".") != 0) {
        perror("chroot");
        return 127;
    }
    if (chdir("/") != 0) {
        perror("chdir(/)");
        return 127;
    }
    execvp(argv[2], &argv[2]);
    perror("execvp");
    return 127;
}
