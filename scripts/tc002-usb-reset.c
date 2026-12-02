/*
 * Workaround for macOS Apple Silicon USB ADB stall (0xe00002ed / LIBUSB_ERROR_IO)
 * on Ulanzi TC002 (VID 0x18d1, PID 0xd002). Resets the USB device via libusb,
 * clears endpoint halts on bulk OUT (0x01) / bulk IN (0x82), and verifies an
 * ADB CNXN handshake before handing back to `adb`.
 *
 * Build (macOS with Homebrew libusb):
 *   clang -O2 -I"$(brew --prefix libusb)/include/libusb-1.0" \
 *     scripts/tc002-usb-reset.c \
 *     -L"$(brew --prefix libusb)/lib" -Wl,-rpath,"$(brew --prefix libusb)/lib" -lusb-1.0 \
 *     -o /tmp/tc002-usb-reset
 *
 * Usage:
 *   adb kill-server
 *   /tmp/tc002-usb-reset [--reset] [--debug]
 *   adb start-server && adb devices -l
 */

#include <libusb.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#define VID 0x18d1
#define PID 0xd002
#define EP_OUT 0x01
#define EP_IN 0x82

static void put_le32(uint8_t *p, uint32_t v) {
    p[0] = (uint8_t)(v & 0xff);
    p[1] = (uint8_t)((v >> 8) & 0xff);
    p[2] = (uint8_t)((v >> 16) & 0xff);
    p[3] = (uint8_t)((v >> 24) & 0xff);
}

static uint32_t get_le32(const uint8_t *p) {
    return (uint32_t)p[0] | ((uint32_t)p[1] << 8) | ((uint32_t)p[2] << 16) | ((uint32_t)p[3] << 24);
}

static void inspect_device(libusb_device_handle *h) {
    libusb_device *dev = libusb_get_device(h);
    struct libusb_device_descriptor desc;
    int rc = libusb_get_device_descriptor(dev, &desc);
    if (rc == 0) {
        printf("Descriptor: bcdDevice=0x%04x iSerialNumber=%u\n", desc.bcdDevice, desc.iSerialNumber);
        if (desc.iSerialNumber) {
            unsigned char buf[128] = {0};
            int s = libusb_get_string_descriptor_ascii(h, desc.iSerialNumber, buf, sizeof(buf) - 1);
            printf("Serial descriptor rc=%d: '%s'\n", s, s >= 0 ? (char *)buf : libusb_error_name(s));
        }
    } else {
        printf("libusb_get_device_descriptor failed: %s\n", libusb_error_name(rc));
    }
    int cfg = -1;
    rc = libusb_get_configuration(h, &cfg);
    printf("Active configuration rc=%d cfg=%d\n", rc, cfg);
}

static int try_adb_cnxn(libusb_device_handle *h) {
    int rc = libusb_claim_interface(h, 0);
    printf("claim_interface(0): %d (%s)\n", rc, libusb_error_name(rc));
    if (rc != 0) return -1;

    int ch_out = libusb_clear_halt(h, EP_OUT);
    printf("clear_halt(0x01): %d (%s)\n", ch_out, libusb_error_name(ch_out));
    int ch_in = libusb_clear_halt(h, EP_IN);
    printf("clear_halt(0x82): %d (%s)\n", ch_in, libusb_error_name(ch_in));

    const uint8_t payload[] = "host::";
    uint32_t payload_len = 7;
    uint32_t crc = 0;
    for (uint32_t i = 0; i < payload_len; i++) crc += payload[i];

    uint8_t hdr[24];
    uint32_t cmd = 0x4e584e43u; /* "CNXN" */
    put_le32(hdr + 0, cmd);
    put_le32(hdr + 4, 0x01000000u);
    put_le32(hdr + 8, 4096u);
    put_le32(hdr + 12, payload_len);
    put_le32(hdr + 16, crc);
    put_le32(hdr + 20, cmd ^ 0xffffffffu);

    int xfer = 0;
    rc = libusb_bulk_transfer(h, EP_OUT, hdr, 24, &xfer, 2000);
    printf("bulk_transfer OUT header: rc=%d (%s) xfer=%d\n", rc, libusb_error_name(rc), xfer);
    if (rc != 0) {
        libusb_release_interface(h, 0);
        return -1;
    }

    rc = libusb_bulk_transfer(h, EP_OUT, (unsigned char *)payload, (int)payload_len, &xfer, 2000);
    printf("bulk_transfer OUT payload: rc=%d (%s) xfer=%d\n", rc, libusb_error_name(rc), xfer);
    if (rc != 0) {
        libusb_release_interface(h, 0);
        return -1;
    }

    uint8_t rhdr[24];
    rc = libusb_bulk_transfer(h, EP_IN, rhdr, 24, &xfer, 2000);
    printf("bulk_transfer IN header: rc=%d (%s) xfer=%d\n", rc, libusb_error_name(rc), xfer);
    if (rc != 0 || xfer < 24) {
        libusb_release_interface(h, 0);
        return -1;
    }

    uint32_t rcmd = get_le32(rhdr + 0);
    uint32_t rlen = get_le32(rhdr + 12);
    char cmd_str[5] = {
        (char)(rcmd & 0xff), (char)((rcmd >> 8) & 0xff),
        (char)((rcmd >> 16) & 0xff), (char)((rcmd >> 24) & 0xff), 0
    };
    printf("Reply command='%s' (0x%08x), data_len=%u\n", cmd_str, rcmd, rlen);

    if (rlen > 0 && rlen <= 4096) {
        uint8_t rbuf[4097];
        rc = libusb_bulk_transfer(h, EP_IN, rbuf, (int)rlen, &xfer, 2000);
        printf("bulk_transfer IN payload: rc=%d (%s) xfer=%d\n", rc, libusb_error_name(rc), xfer);
        if (rc == 0) {
            rbuf[xfer] = 0;
            printf("Reply payload: '%s'\n", (char *)rbuf);
        }
    }

    libusb_release_interface(h, 0);
    return strcmp(cmd_str, "CNXN") == 0 ? 0 : -1;
}

int main(int argc, char **argv) {
    int debug = 0;
    int force_reset = 0;
    for (int i = 1; i < argc; i++) {
        if (strcmp(argv[i], "--debug") == 0) debug = 1;
        if (strcmp(argv[i], "--reset") == 0) force_reset = 1;
    }

    libusb_context *ctx = NULL;
    int rc = libusb_init(&ctx);
    if (rc != 0) {
        fprintf(stderr, "libusb_init failed: %s\n", libusb_error_name(rc));
        return 1;
    }
    libusb_set_option(ctx, LIBUSB_OPTION_LOG_LEVEL,
                      debug ? LIBUSB_LOG_LEVEL_DEBUG : LIBUSB_LOG_LEVEL_WARNING);

    libusb_device_handle *h = libusb_open_device_with_vid_pid(ctx, VID, PID);
    if (!h) {
        fprintf(stderr, "Device %04x:%04x not found / failed to open\n", VID, PID);
        libusb_exit(ctx);
        return 1;
    }

    printf("=== Phase 1 (before reset) ===\n");
    inspect_device(h);
    int ok = try_adb_cnxn(h);
    if (ok == 0 && !force_reset) {
        printf("Phase 1 SUCCEEDED!\n");
        libusb_close(h);
        libusb_exit(ctx);
        return 0;
    }

    printf("=== Phase 2 (reset + reopen) ===\n");
    rc = libusb_reset_device(h);
    printf("libusb_reset_device: %d (%s)\n", rc, libusb_error_name(rc));
    libusb_close(h);
    h = NULL;

    sleep(2);

    h = libusb_open_device_with_vid_pid(ctx, VID, PID);
    if (!h) {
        fprintf(stderr, "Re-open after reset failed\n");
        libusb_exit(ctx);
        return 1;
    }
    int cfg = -1;
    if (libusb_get_configuration(h, &cfg) == 0 && cfg != 1) {
        rc = libusb_set_configuration(h, 1);
        printf("libusb_set_configuration(1): %d (%s)\n", rc, libusb_error_name(rc));
    }
    inspect_device(h);
    ok = try_adb_cnxn(h);
    libusb_close(h);
    libusb_exit(ctx);

    if (ok == 0) {
        printf("Phase 2 SUCCEEDED!\n");
        return 0;
    }
    printf("Phase 2 FAILED.\n");
    return 1;
}
