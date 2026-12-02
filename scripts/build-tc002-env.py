#!/usr/bin/env python3
"""Build and verify U-Boot ENV / 64 KB block-4 images for the Ulanzi TC002."""

import argparse
import hashlib
import os
import struct
import sys
import zlib
from pathlib import Path

STOCK_MTD0_PATH = Path("backups/tc002-mtd-2026-12-02/mtd0-BOOT0.bin")
STOCK_MTD0_SHA256 = "abbf8b9931fbc3f90db9f1911595e20ebdd0b9dd8b15b75f09f16ed9a5fbaead"
STOCK_ENV_CRC32 = 0x68ECB78D

MTD0_SIZE = 0x50000
BLOCK_SIZE = 0x10000
BLOCK4_OFFSET = 0x40000
ENV_OFFSET_IN_BLOCK4 = 0xE000
ENV_SIZE = 0x1000
ENV_PAYLOAD_SIZE = ENV_SIZE - 5  # 4-byte LE CRC32 + 1-byte flag

STOCK_MTDPARTS_ARG = (
    "mtdparts=nor0:0x50000(BOOT0),0x1f0000(KERNEL),0x450000(rootfs),"
    "0x800000(res),0xB0000(config),0x40000(MISC),0x800000(data),0x880000(UDISK)"
)
BOOTENV_USB_SIZE = 0x400
PHASE3B_BOOTCMD = (
    b"mw.l 0x22000000 0 10; mw.l 0x21000000 0 100; usb start 0; "
    b"fatload usb 0:1 0x21000000 bootenv.bin; env import -c 0x21000000 0x400; "
    b"fatload usb 0:1 0x22000000 uImage; bootm 0x22000000; sf probe 0; "
    b"sf read 0x21000000 0x4E000 0x1000; env import -c 0x21000000 0x1000; "
    b"sf read 0x22000000 KERNEL; dcache on; bootm 0x22000000"
)
PHASE4_USB_PATCH_BOOTCMD = (
    b"mw.l 0x23e226b4 0xe3a030e8 1; mw.l 0x23e0a838 0xe3540000 1; "
    b"mw.l 0x23e22b14 0xe3a05002 1; mw.b 0x1f284615 0x81 1; icache flush; "
    + PHASE3B_BOOTCMD
)
PHASE4_USB_DIAG2_BOOTCMD = (
    b"mw.l 23e226b4 e3a030e8 1;mw.l 23e0a838 e3540000 1;"
    b"mw.l 23e0a848 e1a00000 1;mw.l 23e21688 e3a03040 1;"
    b"mw.l 23e2168c e5c4300b 1;icache flush;"
    b"mw.l 22000000 0 10;mw.l 21000000 0 100;usb start 0;"
    b"cp.w 1f284000 23f70000 500;cp.w 1f207000 23f70a00 80;"
    b"fatload usb 0:1 0x21000000 bootenv.bin;env import -c 0x21000000 0x400;"
    b"fatload usb 0:1 0x22000000 uImage;bootm 0x22000000;"
    b"sf probe 0;sf read 0x21000000 0x4E000 0x1000;env import -c 0x21000000 0x1000;"
    b"sf read 0x22000000 KERNEL;dcache on;bootm 0x22000000"
)
PHASE4_USB_FIX3_USBFIX = (
    b"mw.l 23e226b4 e3a030e8 1;"
    b"mw.l 23e22a70 e3822007 1;"
    b"mw.l 23e22a78 e5d32015 1;"
    b"mw.l 23e22a7c e20220e1 1;"
    b"mw.l 23e22a80 e5c32015 1;"
    b"mw.l 23e22a84 ea000003 1;"
    b"mw.l 23e22b28 e1a00000 1;"
    b"mw.l 23e21688 e3a03040 1;"
    b"mw.l 23e2168c e5c4300b 1;"
    b"mw.l 23e0a838 e3540000 1;"
    b"mw.l 23e0a848 e1a00000 1;"
    b"icache flush"
)
PHASE4_USB_FIX3_BOOTCMD = (
    b"run usbfix;mw.l 22000000 0 10;mw.l 21000000 0 100;usb start 0;"
    b"cp.w 1f284000 23f70000 500;"
    b"fatload usb 0:1 0x21000000 bootenv.bin;env import -c 0x21000000 0x400;"
    b"fatload usb 0:1 0x22000000 uImage;bootm 0x22000000;"
    b"sf probe 0;sf read 0x21000000 0x4E000 0x1000;env import -c 0x21000000 0x1000;"
    b"sf read 0x22000000 KERNEL;dcache on;bootm 0x22000000"
)
PHASE4_USB_FIX4_USBFIX1 = (
    b"mw.l 23e226b4 e3a030e8 1;"
    b"mw.l 23e22990 e38220c0 1;"
    b"mw.l 23e22a20 e1a00000 1;"
    b"mw.l 23e22a70 e3822007 1;"
    b"mw.l 23e22a78 e5d32015 1;"
    b"mw.l 23e22a7c e20220e1 1;"
    b"mw.l 23e22a80 e5c32015 1;"
    b"mw.l 23e22a84 e5d32014 1;"
    b"mw.l 23e22a88 e382200c 1;"
    b"mw.l 23e22a8c e5c32014 1;"
    b"mw.l 23e22a90 e1a00000 1;"
    b"mw.l 23e22a94 e1a00000 1;"
    b"mw.l 23e22b28 e1a00000 1"
)
PHASE4_USB_FIX4_USBFIX2 = (
    b"mw.l 23e21688 e3a03040 1;"
    b"mw.l 23e2168c e5c4300b 1;"
    b"mw.l 23e218a8 20800080 1;"
    b"mw.l 23e218ac 20800c80 1;"
    b"mw.l 23e218b0 20800d80 1;"
    b"mw.l 23e218b4 20800200 1;"
    b"mw.l 23e218b8 20800000 1;"
    b"mw.l 23e218bc 20800280 1;"
    b"mw.l 23e218c0 20800300 1;"
    b"mw.l 23e218c4 20800180 1;"
    b"mw.l 23e219b0 e5851044 1;"
    b"mw.l 23e219b8 e5852048 1;"
    b"mw.l 23e0a838 e3540000 1;"
    b"mw.l 23e0a848 e1a00000 1;"
    b"icache flush"
)
PHASE4_USB_FIX4_BOOTCMD = (
    b"run usbfix1;run usbfix2;mw.l 22000000 0 10;mw.l 21000000 0 100;usb start 0;"
    b"cp.w 1f284000 23f70000 500;cp.w 1f202400 23f70a00 200;"
    b"fatload usb 0:1 0x21000000 bootenv.bin;env import -c 0x21000000 0x400;"
    b"fatload usb 0:1 0x22000000 uImage;bootm 0x22000000;"
    b"sf probe 0;sf read 0x21000000 0x4E000 0x1000;env import -c 0x21000000 0x1000;"
    b"sf read 0x22000000 KERNEL;dcache on;bootm 0x22000000"
)
LINUX_USB_PIVOT_INIT_ARGS = (
    b' -- -c "(/bin/mount -t jffs2 mtd:data /data || /bin/mount -t jffs2 /dev/mtdblock6 /data); '
    b'[ -x /data/bin/tc002-usb-init ] && exec /data/bin/tc002-usb-init; '
    b'/bin/umount /data; exec /sbin/init"'
)


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_stock_mtd0(path: Path) -> bytes:
    data = path.read_bytes()
    if len(data) != MTD0_SIZE:
        raise ValueError(f"{path}: expected {MTD0_SIZE:#x} bytes, got {len(data):#x}")
    actual_sha = sha256_hex(data)
    if actual_sha != STOCK_MTD0_SHA256:
        raise ValueError(
            f"{path}: SHA-256 mismatch: expected {STOCK_MTD0_SHA256}, got {actual_sha}"
        )
    return data


def parse_env_lines(env_block: bytes) -> list[bytes]:
    if len(env_block) != ENV_SIZE:
        raise ValueError(f"Expected {ENV_SIZE} byte ENV block, got {len(env_block)}")
    stored_crc = struct.unpack_from("<I", env_block, 0)[0]
    flag = env_block[4]
    calc_crc = zlib.crc32(env_block[5:]) & 0xFFFFFFFF
    if stored_crc != calc_crc:
        raise ValueError(f"ENV CRC32 mismatch: stored={stored_crc:#x} calc={calc_crc:#x}")
    if flag != 0:
        raise ValueError(f"Unexpected ENV flag byte: {flag:#x}")
    end = env_block.find(b"\x00\x00", 5)
    if end < 0:
        raise ValueError("ENV block missing double-NUL terminator")
    tail = env_block[end + 2 :]
    if any(b != 0 for b in tail):
        raise ValueError("ENV block has non-zero trailing bytes after terminator")
    return env_block[5:end].split(b"\x00")


def serialize_env_block(lines: list[bytes], total_size: int = ENV_SIZE) -> bytes:
    payload_size = total_size - 5
    body = b"\x00".join(lines) + b"\x00\x00"
    if len(body) > payload_size:
        raise ValueError(
            f"ENV payload too large: {len(body)} > {payload_size} bytes"
        )
    payload = body.ljust(payload_size, b"\x00")
    crc = zlib.crc32(payload) & 0xFFFFFFFF
    return struct.pack("<IB", crc, 0) + payload


def build_block4(stock_mtd0: bytes, lines: list[bytes]) -> tuple[bytes, bytes]:
    env_blk = serialize_env_block(lines)
    prefix = stock_mtd0[BLOCK4_OFFSET : BLOCK4_OFFSET + ENV_OFFSET_IN_BLOCK4]
    assert len(prefix) == ENV_OFFSET_IN_BLOCK4
    block4 = prefix + env_blk + env_blk
    assert len(block4) == BLOCK_SIZE
    full_mtd0 = stock_mtd0[:BLOCK4_OFFSET] + block4
    assert len(full_mtd0) == MTD0_SIZE
    return block4, full_mtd0


def verify_stock(stock_mtd0: bytes) -> None:
    stock_env = stock_mtd0[0x4E000:0x4F000]
    stock_env1 = stock_mtd0[0x4F000:0x50000]
    assert stock_env == stock_env1, "Stock ENV != ENV1"
    lines = parse_env_lines(stock_env)
    rebuilt_env = serialize_env_block(lines)
    crc = struct.unpack_from("<I", rebuilt_env, 0)[0]
    assert crc == STOCK_ENV_CRC32, f"Expected CRC {STOCK_ENV_CRC32:#x}, got {crc:#x}"
    assert rebuilt_env == stock_env, "Rebuilt ENV differs from stock ENV"
    block4, full_mtd0 = build_block4(stock_mtd0, lines)
    assert block4 == stock_mtd0[BLOCK4_OFFSET:], "Rebuilt block4 differs from stock"
    assert full_mtd0 == stock_mtd0, "Rebuilt mtd0 differs from stock"
    print(f"STOCK_VERIFY_PASS: lines={len(lines)} env_crc32=0x{crc:08x} mtd0_sha256={sha256_hex(full_mtd0)}")


def unlock_mma_heap_in_bootargs(line: bytes) -> bytes:
    old_frag = b"mma_heap=mma_heap_name0,miu=0,sz=0x1800000"
    new_frag = b"mma_heap=mma_heap_name0,miu=0,sz=0x800000"
    if line.count(old_frag) != 1:
        raise ValueError("Expected exactly one mma_heap sz=0x1800000 in bootargs")
    return line.replace(old_frag, new_frag, 1)


def build_linux_usb_pivot_bootargs(line: bytes) -> bytes:
    unlocked = unlock_mma_heap_in_bootargs(line)
    old_init = b"init=/sbin/init"
    new_init = b"init=/bin/sh"
    if unlocked.count(old_init) != 1:
        raise ValueError("Expected exactly one init=/sbin/init in bootargs")
    return unlocked.replace(old_init, new_init, 1).rstrip(b" ") + LINUX_USB_PIVOT_INIT_ARGS


def build_profile(stock_mtd0: bytes, profile: str, out_dir: Path) -> None:
    stock_lines = parse_env_lines(stock_mtd0[0x4E000:0x4F000])
    new_lines: list[bytes] = []
    bootargs_replaced = 0
    bootcmd_replaced = 0

    for line in stock_lines:
        if line.startswith(b"bootargs="):
            if profile in ("linux-usb-pivot", "phase4-usb-patch", "phase4-usb-diag2", "phase4-usb-fix3", "phase4-usb-fix4"):
                new_lines.append(build_linux_usb_pivot_bootargs(line))
            else:
                new_lines.append(unlock_mma_heap_in_bootargs(line))
            bootargs_replaced += 1
        elif profile == "phase3b" and line.startswith(b"bootcmd="):
            new_lines.append(b"bootcmd=" + PHASE3B_BOOTCMD)
            bootcmd_replaced += 1
        elif profile == "phase4-usb-patch" and line.startswith(b"bootcmd="):
            new_lines.append(b"bootcmd=" + PHASE4_USB_PATCH_BOOTCMD)
            bootcmd_replaced += 1
        elif profile == "phase4-usb-diag2" and line.startswith(b"bootcmd="):
            new_lines.append(b"bootcmd=" + PHASE4_USB_DIAG2_BOOTCMD)
            bootcmd_replaced += 1
        elif profile == "phase4-usb-fix3" and line.startswith(b"bootcmd="):
            new_lines.append(b"bootcmd=" + PHASE4_USB_FIX3_BOOTCMD)
            bootcmd_replaced += 1
        elif profile == "phase4-usb-fix4" and line.startswith(b"bootcmd="):
            new_lines.append(b"bootcmd=" + PHASE4_USB_FIX4_BOOTCMD)
            bootcmd_replaced += 1
        else:
            new_lines.append(line)

    if profile == "phase4-usb-fix3":
        new_lines.append(b"usbfix=" + PHASE4_USB_FIX3_USBFIX)
    elif profile == "phase4-usb-fix4":
        new_lines.append(b"usbfix1=" + PHASE4_USB_FIX4_USBFIX1)
        new_lines.append(b"usbfix2=" + PHASE4_USB_FIX4_USBFIX2)

    if bootargs_replaced != 1:
        raise ValueError(f"Expected 1 bootargs replacement, got {bootargs_replaced}")
    if profile in ("phase3b", "phase4-usb-patch", "phase4-usb-diag2", "phase4-usb-fix3", "phase4-usb-fix4") and bootcmd_replaced != 1:
        raise ValueError(f"Expected 1 bootcmd replacement, got {bootcmd_replaced}")

    block4, full_mtd0 = build_block4(stock_mtd0, new_lines)

    # Safety assertions
    assert block4[:ENV_OFFSET_IN_BLOCK4] == stock_mtd0[BLOCK4_OFFSET : BLOCK4_OFFSET + ENV_OFFSET_IN_BLOCK4]
    env = block4[ENV_OFFSET_IN_BLOCK4 : ENV_OFFSET_IN_BLOCK4 + ENV_SIZE]
    env1 = block4[ENV_OFFSET_IN_BLOCK4 + ENV_SIZE :]
    assert env == env1
    assert env[4] == 0
    parsed = parse_env_lines(env)
    assert parsed == new_lines

    diffs = [(i, a, b) for i, (a, b) in enumerate(zip(stock_lines, new_lines)) if a != b]
    expected_keys = (
        {b"bootcmd=", b"bootargs="}
        if profile in ("phase3b", "phase4-usb-patch", "phase4-usb-diag2", "phase4-usb-fix3", "phase4-usb-fix4")
        else {b"bootargs="}
    )
    assert len(diffs) == len(expected_keys), f"Expected {len(expected_keys)} changed lines, got {diffs}"
    for _, old_l, new_l in diffs:
        assert any(old_l.startswith(k) and new_l.startswith(k) for k in expected_keys)
    if profile == "phase4-usb-fix3":
        assert len(new_lines) == len(stock_lines) + 1
        assert new_lines[-1] == b"usbfix=" + PHASE4_USB_FIX3_USBFIX
    elif profile == "phase4-usb-fix4":
        assert len(new_lines) == len(stock_lines) + 2
        assert new_lines[-2] == b"usbfix1=" + PHASE4_USB_FIX4_USBFIX1
        assert new_lines[-1] == b"usbfix2=" + PHASE4_USB_FIX4_USBFIX2
    else:
        assert len(new_lines) == len(stock_lines)

    kv = {}
    for l in new_lines:
        if b"=" in l:
            k, v = l.split(b"=", 1)
            kv[k] = v
    assert kv[b"bootdelay"] == b"0"
    assert len(kv[b"bootcmd"]) < 512
    assert b"loglevel=0" in kv[b"bootargs"]
    assert STOCK_MTDPARTS_ARG.encode() in kv[b"bootargs"]
    if profile == "phase3b":
        assert len(PHASE3B_BOOTCMD) == 317
        assert kv[b"bootcmd"] == PHASE3B_BOOTCMD
    elif profile == "phase4-usb-patch":
        assert len(PHASE4_USB_PATCH_BOOTCMD) < 512
        assert kv[b"bootcmd"] == PHASE4_USB_PATCH_BOOTCMD
    elif profile == "phase4-usb-diag2":
        assert len(PHASE4_USB_DIAG2_BOOTCMD) == 492
        assert kv[b"bootcmd"] == PHASE4_USB_DIAG2_BOOTCMD
    elif profile == "phase4-usb-fix3":
        assert len(PHASE4_USB_FIX3_USBFIX) < 512
        assert len(PHASE4_USB_FIX3_BOOTCMD) < 512
        assert kv[b"usbfix"] == PHASE4_USB_FIX3_USBFIX
        assert kv[b"bootcmd"] == PHASE4_USB_FIX3_BOOTCMD
    elif profile == "phase4-usb-fix4":
        assert len(PHASE4_USB_FIX4_USBFIX1) < 512
        assert len(PHASE4_USB_FIX4_USBFIX2) < 512
        assert len(PHASE4_USB_FIX4_BOOTCMD) < 512
        assert kv[b"usbfix1"] == PHASE4_USB_FIX4_USBFIX1
        assert kv[b"usbfix2"] == PHASE4_USB_FIX4_USBFIX2
        assert kv[b"bootcmd"] == PHASE4_USB_FIX4_BOOTCMD
    if profile in ("linux-usb-pivot", "phase4-usb-patch", "phase4-usb-diag2", "phase4-usb-fix3", "phase4-usb-fix4"):
        ba = kv[b"bootargs"]
        assert len(ba) < 900
        assert b"init=/bin/sh" in ba
        assert ba.index(STOCK_MTDPARTS_ARG.encode()) < ba.index(b" -- -c ")
        assert b"=" not in ba.split(b" -- -c ", 1)[1]

    out_dir.mkdir(parents=True, exist_ok=True)
    block4_path = out_dir / f"{profile}-block4.bin"
    mtd0_path = out_dir / f"{profile}-mtd0-expected.bin"
    block4_path.write_bytes(block4)
    mtd0_path.write_bytes(full_mtd0)

    env_crc = struct.unpack_from("<I", env, 0)[0]
    print(f"{profile.upper()}_BUILD_PASS:")
    for idx, old_l, new_l in diffs:
        print(f"  changed_line[{idx}]:")
        print(f"    old: {old_l.decode('latin1')}")
        print(f"    new: {new_l.decode('latin1')}")
    print(f"  env_crc32: 0x{env_crc:08x}")
    print(f"  block4:    {block4_path} ({len(block4)} B) sha256={sha256_hex(block4)}")
    print(f"  mtd0_exp:  {mtd0_path} ({len(full_mtd0)} B) sha256={sha256_hex(full_mtd0)}")
    print(f"  stock_sha: {STOCK_MTD0_SHA256}")


def make_bootenv_usb(stock_mtd0: bytes, out_dir: Path) -> None:
    stock_lines = parse_env_lines(stock_mtd0[0x4E000:0x4F000])
    bootargs_lines = [l for l in stock_lines if l.startswith(b"bootargs=")]
    if len(bootargs_lines) != 1:
        raise ValueError("Expected single bootargs= line in stock ENV")

    unlocked = unlock_mma_heap_in_bootargs(bootargs_lines[0])
    old_root = b"root=/dev/mtdblock2 rootfstype=squashfs ro"
    new_root = b"root=/dev/sda2 rootfstype=squashfs rootwait ro"
    if unlocked.count(old_root) != 1:
        raise ValueError(f"Expected {old_root!r} in bootargs")
    usb_bootargs = unlocked.replace(old_root, new_root, 1)

    blob = serialize_env_block([usb_bootargs], total_size=BOOTENV_USB_SIZE)
    assert len(blob) == BOOTENV_USB_SIZE
    assert blob[4] == 0
    stored_crc = struct.unpack_from("<I", blob, 0)[0]
    calc_crc = zlib.crc32(blob[5:]) & 0xFFFFFFFF
    assert stored_crc == calc_crc
    assert new_root in blob
    assert b"sz=0x800000" in blob
    assert STOCK_MTDPARTS_ARG.encode() in blob
    assert blob.find(b"\x00\x00", 5) >= 5

    out_dir.mkdir(parents=True, exist_ok=True)
    out_path = out_dir / "bootenv.bin"
    out_path.write_bytes(blob)

    print("BOOTENV_USB_BUILD_PASS:")
    print(f"  bootenv:   {out_path} ({len(blob)} B) crc32=0x{calc_crc:08x} sha256={sha256_hex(blob)}")
    print(f"  bootargs:  {usb_bootargs.decode('latin1')}")


def make_bootenv_usb_pivot_test(stock_mtd0: bytes, out_dir: Path) -> None:
    stock_lines = parse_env_lines(stock_mtd0[0x4E000:0x4F000])
    bootargs_lines = [l for l in stock_lines if l.startswith(b"bootargs=")]
    if len(bootargs_lines) != 1:
        raise ValueError("Expected single bootargs= line in stock ENV")

    pivot_ba = build_linux_usb_pivot_bootargs(bootargs_lines[0])
    if pivot_ba.count(b"loglevel=0") != 1:
        raise ValueError("Expected single loglevel=0 in bootargs")
    test_ba = pivot_ba.replace(b"loglevel=0", b"uboot_usb=1 loglevel=0", 1)

    blob = serialize_env_block([test_ba], total_size=BOOTENV_USB_SIZE)
    assert len(blob) == BOOTENV_USB_SIZE
    assert blob[4] == 0
    stored_crc = struct.unpack_from("<I", blob, 0)[0]
    calc_crc = zlib.crc32(blob[5:]) & 0xFFFFFFFF
    assert stored_crc == calc_crc
    assert b"uboot_usb=1" in blob
    assert b"sz=0x800000" in blob
    assert STOCK_MTDPARTS_ARG.encode() in blob
    assert blob.find(b"\x00\x00", 5) >= 5

    out_dir.mkdir(parents=True, exist_ok=True)
    out_path = out_dir / "bootenv-usb-test.bin"
    out_path.write_bytes(blob)

    print("BOOTENV_USB_TEST_BUILD_PASS:")
    print(f"  bootenv:   {out_path} ({len(blob)} B) crc32=0x{calc_crc:08x} sha256={sha256_hex(blob)}")
    print(f"  bootargs:  {test_ba.decode('latin1')}")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--stock-mtd0", type=Path, default=STOCK_MTD0_PATH)
    parser.add_argument("--verify-stock", action="store_true")
    parser.add_argument(
        "--profile",
        choices=["phase3a", "phase3b", "linux-usb-pivot", "phase4-usb-patch", "phase4-usb-diag2", "phase4-usb-fix3", "phase4-usb-fix4"],
        default=None,
    )
    parser.add_argument("--make-bootenv-usb", action="store_true")
    parser.add_argument("--make-bootenv-usb-pivot-test", action="store_true")
    parser.add_argument("--out-dir", type=Path, default=Path("build/tc002-usb"))
    args = parser.parse_args()

    if not args.verify_stock and not args.profile and not args.make_bootenv_usb and not args.make_bootenv_usb_pivot_test:
        parser.error("Specify --verify-stock, --profile, --make-bootenv-usb, and/or --make-bootenv-usb-pivot-test")

    stock_mtd0 = load_stock_mtd0(args.stock_mtd0)
    if args.verify_stock:
        verify_stock(stock_mtd0)
    if args.profile:
        build_profile(stock_mtd0, args.profile, args.out_dir)
    if args.make_bootenv_usb:
        make_bootenv_usb(stock_mtd0, args.out_dir)
    if args.make_bootenv_usb_pivot_test:
        make_bootenv_usb_pivot_test(stock_mtd0, args.out_dir)
    return 0


if __name__ == "__main__":
    sys.exit(main())
