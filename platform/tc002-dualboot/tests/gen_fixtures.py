#!/usr/bin/env python3
"""Generate deterministic synthetic 320 KiB mtd0 binary fixtures for tc002-dualboot tests."""

from __future__ import annotations

import argparse
import hashlib
import struct
import zlib
from pathlib import Path

MTD0_SIZE = 0x50000
BLOCK4_OFFSET = 0x40000
ENV_OFFSET_IN_BLOCK4 = 0x0E000
ENV0_OFFSET = 0x4E000
ENV1_OFFSET = 0x4F000
ENV_SIZE = 0x01000
ENV_PAYLOAD_SIZE = ENV_SIZE - 5

STOCK_BOOTARGS = (
    b"console=ttyS0,115200 root=/dev/mtdblock2 rootfstype=squashfs ro "
    b"init=/sbin/init LX_MEM=0x3FE0000 "
    b"mma_heap=mma_heap_name0,miu=0,sz=0x1800000 cma=2M highres=on "
    b"mmap_reserved=fb,miu=0,sz=0x300000,max_start_off=0x3300000,max_end_off=0x3600000 "
    b"loglevel=0 "
    b"mtdparts=nor0:0x50000(BOOT0),0x1f0000(KERNEL),0x450000(rootfs),"
    b"0x800000(res),0xB0000(config),0x40000(MISC),0x800000(data),0x880000(UDISK) "
)

L0_HOOK_V1_SUFFIX = (
    b' -- -c "(/bin/mount -t jffs2 mtd:data /data || /bin/mount -t jffs2 /dev/mtdblock6 /data); '
    b'[ -x /data/tc002/stage1 ] && /data/tc002/stage1 --probe && exec /data/tc002/stage1; '
    b'/bin/umount /data; exec /sbin/init"'
)

STOCK_ENV_BASE = [
    b"baudrate=115200",
    b"bootcmd=sf probe 0;sf read 0x22000000 KERNEL; dcache on; bootm 0x22000000",
    b"bootdelay=0",
    b"ethact=sstar_emac",
    b"ethaddr=00:30:1b:ba:02:db",
    b"filesize=e0000",
    b"mtddevname=BOOT0",
    b"mtddevnum=0",
    b"mtdids=nor0=nor0",
    b"partition=nor0,0",
    b"stderr=serial",
    b"stdin=serial",
    b"stdout=serial",
    b";;;note!!! must at last!!!",
]

STOCK_MTDPARTS_ENV = (
    b"mtdparts=mtdparts=nor0:0x4E000(BOOT0),0x1000(ENV),0x1000(ENV1),"
    b"0x1f0000(KERNEL),0x450000(rootfs),0x800000(res),0xB0000(config),"
    b"0x40000(MISC),0x800000(data),0x880000(UDISK)"
)


def make_env_block(lines: list[bytes], flag: int = 0) -> bytes:
    body = b"\x00".join(lines) + b"\x00\x00"
    assert len(body) <= ENV_PAYLOAD_SIZE
    payload = body.ljust(ENV_PAYLOAD_SIZE, b"\x00")
    crc = zlib.crc32(payload) & 0xFFFFFFFF
    return struct.pack("<IB", crc, flag & 0xFF) + payload


def make_synthetic_uboot_prefix(valid_ipl: bool = True, empty_tail: bool = False, seed: int = 1) -> bytearray:
    buf = bytearray(ENV0_OFFSET)
    # Fill deterministically using SHA-256 blocks
    pos = 0
    blk = 0
    while pos < ENV0_OFFSET:
        h = hashlib.sha256(f"tc002-synth-{seed}-{blk}".encode()).digest()
        n = min(len(h), ENV0_OFFSET - pos)
        buf[pos : pos + n] = h[:n]
        pos += n
        blk += 1
    if valid_ipl:
        buf[0:4] = b"\x06\x00\x00\xea"
        buf[4:8] = b"IPL_"
    else:
        buf[0:8] = b"FOREIGN!"
    if empty_tail:
        buf[BLOCK4_OFFSET:ENV0_OFFSET] = b"\xff" * ENV_OFFSET_IN_BLOCK4
    return buf


def env_lines(bootargs: bytes, extra: list[bytes] | None = None) -> list[bytes]:
    lines = list(STOCK_ENV_BASE)
    if extra:
        lines.extend(extra)
    lines.append(b"bootargs=" + bootargs)
    lines.append(STOCK_MTDPARTS_ENV)
    return lines


def installed_bootargs(unlock_ram: bool = False) -> bytes:
    ba = STOCK_BOOTARGS.replace(b"init=/sbin/init", b"init=/bin/sh", 1).rstrip(b" ")
    if unlock_ram:
        ba = ba.replace(
            b"mma_heap=mma_heap_name0,miu=0,sz=0x1800000",
            b"mma_heap=mma_heap_name0,miu=0,sz=0x800000",
            1,
        )
    return ba + L0_HOOK_V1_SUFFIX


def build_mtd0(prefix: bytes, env0: bytes, env1: bytes | None = None) -> bytes:
    if env1 is None:
        env1 = env0
    assert len(prefix) == ENV0_OFFSET
    assert len(env0) == ENV_SIZE
    assert len(env1) == ENV_SIZE
    data = bytes(prefix) + env0 + env1
    assert len(data) == MTD0_SIZE
    return data


def generate_all(out_dir: Path) -> None:
    out_dir.mkdir(parents=True, exist_ok=True)
    base_prefix = make_synthetic_uboot_prefix(valid_ipl=True, empty_tail=False, seed=1)

    env_factory_0 = make_env_block(env_lines(STOCK_BOOTARGS), flag=0)
    env_inst_keep_0 = make_env_block(env_lines(installed_bootargs(False)), flag=0)
    env_inst_unlock_0 = make_env_block(env_lines(installed_bootargs(True)), flag=0)

    corrupt_env_ff = b"\xff" * ENV_SIZE
    corrupt_env_badcrc = struct.pack("<IB", 0xDEADBEEF, 0) + env_factory_0[5:]

    fixtures: dict[str, bytes] = {}

    # 1. Stock factory mtd0
    fixtures["stock_factory.bin"] = build_mtd0(base_prefix, env_factory_0, env_factory_0)

    # 2. Already-installed ENV (keep-ram and unlock-ram)
    fixtures["installed_keep_ram.bin"] = build_mtd0(base_prefix, env_inst_keep_0, env_inst_keep_0)
    fixtures["installed_unlock_ram.bin"] = build_mtd0(base_prefix, env_inst_unlock_0, env_inst_unlock_0)

    # 3. Post-saveenv rolling flags (0/1, 2/1, 255/0, 0/255) & single-valid-copy tolerance
    fixtures["saveenv_flag_0_1.bin"] = build_mtd0(
        base_prefix,
        make_env_block(env_lines(STOCK_BOOTARGS), flag=0),
        make_env_block(env_lines(installed_bootargs(False)), flag=1),
    )
    fixtures["saveenv_flag_2_1.bin"] = build_mtd0(
        base_prefix,
        make_env_block(env_lines(installed_bootargs(True)), flag=2),
        make_env_block(env_lines(STOCK_BOOTARGS), flag=1),
    )
    fixtures["saveenv_flag_255_0.bin"] = build_mtd0(
        base_prefix,
        make_env_block(env_lines(STOCK_BOOTARGS), flag=255),
        make_env_block(env_lines(installed_bootargs(True)), flag=0),
    )
    fixtures["saveenv_flag_0_255.bin"] = build_mtd0(
        base_prefix,
        make_env_block(env_lines(installed_bootargs(False)), flag=0),
        make_env_block(env_lines(STOCK_BOOTARGS), flag=255),
    )
    fixtures["single_valid_env0.bin"] = build_mtd0(
        base_prefix,
        make_env_block(env_lines(STOCK_BOOTARGS), flag=3),
        corrupt_env_badcrc,
    )
    fixtures["single_valid_env1.bin"] = build_mtd0(
        base_prefix,
        corrupt_env_ff,
        make_env_block(env_lines(installed_bootargs(True)), flag=7),
    )

    # 4. Extra U-Boot keys & variant mma_heap string
    variant_ba = STOCK_BOOTARGS.replace(
        b"mma_heap=mma_heap_name0,miu=0,sz=0x1800000",
        b"mma_heap=mma_heap_name0,miu=0,sz=0x1000000",
        1,
    )
    env_variant = make_env_block(
        env_lines(variant_ba, extra=[b"custom_key=unit42", b"extra_boot_note=keep_me"]),
        flag=0,
    )
    fixtures["extra_keys_variant_mma.bin"] = build_mtd0(base_prefix, env_variant, env_variant)

    # 5. Missing init=, foreign hook, foreign U-Boot, both ENV corrupt
    missing_init_ba = STOCK_BOOTARGS.replace(b"init=/sbin/init ", b"", 1)
    env_missing_init = make_env_block(env_lines(missing_init_ba), flag=0)
    fixtures["missing_init.bin"] = build_mtd0(base_prefix, env_missing_init, env_missing_init)

    foreign_hook_ba = (
        STOCK_BOOTARGS.replace(b"init=/sbin/init", b"init=/bin/sh", 1).rstrip(b" ")
        + b' -- -c "exec /data/bin/tc002-usb-init"'
    )
    env_foreign_hook = make_env_block(env_lines(foreign_hook_ba), flag=0)
    fixtures["foreign_hook.bin"] = build_mtd0(base_prefix, env_foreign_hook, env_foreign_hook)

    foreign_uboot_prefix = make_synthetic_uboot_prefix(valid_ipl=False, empty_tail=False, seed=2)
    fixtures["foreign_uboot.bin"] = build_mtd0(foreign_uboot_prefix, env_factory_0, env_factory_0)

    fixtures["both_env_corrupt.bin"] = build_mtd0(base_prefix, corrupt_env_badcrc, corrupt_env_ff)

    # 6. restore-block4 test fixtures
    zeroed_b4 = bytearray(fixtures["stock_factory.bin"])
    zeroed_b4[BLOCK4_OFFSET:] = b"\x00" * (MTD0_SIZE - BLOCK4_OFFSET)
    fixtures["zeroed_block4.bin"] = bytes(zeroed_b4)

    empty_tail_prefix = make_synthetic_uboot_prefix(valid_ipl=True, empty_tail=True, seed=1)
    fixtures["corrupt_backup_empty_tail.bin"] = build_mtd0(empty_tail_prefix, env_factory_0, env_factory_0)

    fixtures["corrupt_backup_bad_env.bin"] = build_mtd0(base_prefix, corrupt_env_badcrc, corrupt_env_ff)

    diff_b03 = bytearray(fixtures["stock_factory.bin"])
    diff_b03[0x12345] ^= 0x5A
    fixtures["differing_blocks0_3.bin"] = bytes(diff_b03)

    for name, content in fixtures.items():
        (out_dir / name).write_bytes(content)

    print(f"Generated {len(fixtures)} synthetic fixtures in {out_dir}")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out-dir", type=Path, default=Path("tests/fixtures"))
    args = parser.parse_args()
    generate_all(args.out_dir)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
