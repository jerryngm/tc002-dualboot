#!/usr/bin/env python3
import os
import struct
import sys


def main():
    if len(sys.argv) != 4:
        raise SystemExit(f"Usage: {sys.argv[0]} <Image.in> <tc002.dtb> <Image.out>")

    img_in, dtb_path, img_out = sys.argv[1], sys.argv[2], sys.argv[3]
    buf = bytearray(open(img_in, "rb").read())
    dtb = open(dtb_path, "rb").read()

    if len(dtb) < 64 or dtb[:4] != b"\xd0\x0d\xfe\xed":
        raise SystemExit(f"Invalid DTB magic in {dtb_path}")
    if len(dtb) > 64 * 1024:
        raise SystemExit(f"DTB size {len(dtb)} exceeds 64 KiB built-in DTB slot")

    marker = b"#MS_DTB#"
    off = buf.find(marker)
    if off < 0:
        raise SystemExit("Marker #MS_DTB# not found in Image (is CONFIG_SS_BUILTIN_DTB=y?)")

    buf[off + 8 : off + 12] = struct.pack("<I", len(dtb))
    buf[off + 16 : off + 16 + len(dtb)] = dtb

    sz_marker = b"#IMG_SZ#"
    sz_off = buf.find(sz_marker)
    if sz_off >= 0:
        buf[sz_off + 8 : sz_off + 12] = struct.pack("<I", len(buf))

    with open(img_out, "wb") as f:
        f.write(buf)

    # Verify readback
    check = open(img_out, "rb").read()
    assert check[:8] == bytes.fromhex("01908fe219ff2fe1"), f"Unexpected Image head: {check[:8].hex()}"
    got_sz = struct.unpack("<I", check[off + 8 : off + 12])[0]
    assert got_sz == len(dtb), f"DTB size mismatch: {got_sz} != {len(dtb)}"
    assert check[off + 16 : off + 20] == b"\xd0\x0d\xfe\xed", "Embedded FDT magic mismatch"
    print(f"Embedded {dtb_path} ({len(dtb)} B) at 0x{off:x}; wrote {img_out} ({len(check)} B)")


if __name__ == "__main__":
    main()
