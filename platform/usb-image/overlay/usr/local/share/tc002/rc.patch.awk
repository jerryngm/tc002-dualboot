# Runtime awk patcher for stock NOR mtdblock2 /etc/init.rc and /bin/ssd_init.sh.
# Usage:
#   awk -v target=init.rc     -f rc.patch.awk /mnt/mtd2/etc/init.rc     > /mnt/ovl/etc/init.rc
#   awk -v target=ssd_init.sh -f rc.patch.awk /mnt/mtd2/bin/ssd_init.sh > /mnt/ovl/bin/ssd_init.sh

target == "init.rc" {
    if ($0 ~ /^[[:space:]]*mount[[:space:]]+jffs2[[:space:]]+mtd:data[[:space:]]+\/data([[:space:]]|$)/) {
        print "    # /data pre-mounted by tc002 payload initramfs"
        replaced_data = 1
        next
    }
    if ($1 == "mount" && $2 == "squashfs" && ($4 == "/config" || $4 == "/res")) {
        has_ro = 0
        rest = ""
        for (i = 5; i <= NF; i++) {
            if ($i == "ro") {
                has_ro = 1
            }
            rest = rest " " $i
        }
        if (has_ro) {
            print
        } else {
            print "    mount squashfs " $3 " " $4 " ro" rest
        }
        if ($4 == "/config") patched_config = 1
        if ($4 == "/res")    patched_res = 1
        next
    }
    if ($0 ~ /^service zkswe \/bin\/zkgui([[:space:]]|$)/) {
        print "service zkswe /usr/local/bin/tc002-usb-awtrix.sh"
        replaced_zkswe = 1
        next
    }
    print
    next
}

target == "ssd_init.sh" {
    if (NR == 1) {
        print
        print "# TC002 USB rootfs safeguards (Phase 4 dual-boot v2)"
        print "if [ -f /etc/usb-booted ]; then"
        print "    if [ -f /etc/otg_role_usb_device ] && [ -e /sys/devices/soc0/soc/soc:usbotg/otg_role ]; then"
        print "        /bin/mount -o bind /etc/otg_role_usb_device /sys/devices/soc0/soc/soc:usbotg/otg_role || true"
        print "    fi"
        print "    /bin/setprop sys.zkapp.state running || true"
        print "    [ -x /usr/local/bin/busybox ] && /usr/local/bin/busybox dmesg > /tmp/early-dmesg.txt 2>/dev/null || true"
        print "    if /usr/local/bin/busybox awk '$2 == \"/data\" && $3 == \"ext4\" { found=1 } END { exit !found }' /proc/mounts 2>/dev/null; then"
        print "        /bin/mkdir -p /mnt/nor-data 2>/dev/null || true"
        print "        /usr/local/bin/busybox mount -t jffs2 -o ro,noatime,nodiratime mtd:data /mnt/nor-data 2>/dev/null || true"
        print "    fi"
        print "    if [ -x /usr/local/bin/tc002-stage1 ]; then"
        print "        /bin/mkdir -p /tmp/log 2>/dev/null || true"
        print "        /usr/local/bin/tc002-stage1 --web 8088 </dev/null >/tmp/log/web-switcher.log 2>&1 &"
        print "    fi"
        print "    if [ -d /sys/block/zram0 ] && ! /usr/local/bin/busybox grep -q zram0 /proc/swaps 2>/dev/null; then"
        print "        ZRAM_DEV=/dev/block/zram0"
        print "        if [ ! -b \"$ZRAM_DEV\" ] && [ -r /sys/block/zram0/dev ]; then"
        print "            IFS=: read -r zmaj zmin < /sys/block/zram0/dev"
        print "            ZRAM_DEV=/dev/zram0-boot"
        print "            /bin/mknod \"$ZRAM_DEV\" b \"$zmaj\" \"$zmin\" 2>/dev/null || true"
        print "        fi"
        print "        if [ -b \"$ZRAM_DEV\" ]; then"
        print "            echo 1 > /sys/block/zram0/reset 2>/dev/null || true"
        print "            echo lz4 > /sys/block/zram0/comp_algorithm 2>/dev/null || true"
        print "            echo 16777216 > /sys/block/zram0/disksize 2>/dev/null || true"
        print "            /usr/local/bin/busybox mkswap \"$ZRAM_DEV\" >/dev/null 2>&1 && /usr/local/bin/busybox swapon \"$ZRAM_DEV\" >/dev/null 2>&1 || true"
        print "        fi"
        print "    fi"
        print "    if [ -x /usr/local/sbin/dropbear ] && [ ! -s /tmp/dropbear.pid ]; then"
        print "        /bin/mkdir -p /root/.ssh /tmp/log 2>/dev/null || true"
        print "        /usr/local/bin/busybox grep -q '^root:' /etc/passwd 2>/dev/null || printf \"root:x:0:0:root:/root:/bin/sh\\n\" >> /etc/passwd 2>/dev/null || true"
        print "        /usr/local/bin/busybox grep -q '^root:' /etc/group 2>/dev/null || printf \"root:x:0:\\n\" >> /etc/group 2>/dev/null || true"
        print "        /usr/local/sbin/dropbear -R -r /etc/dropbear/dropbear_ed25519_host_key -r /etc/dropbear/dropbear_ecdsa_host_key -D /etc/dropbear -P /tmp/dropbear.pid -p 22 -E 2>>/tmp/log/dropbear.log || true"
        print "        [ -x /usr/local/bin/tc002-ssh-keysave ] && /usr/local/bin/tc002-ssh-keysave </dev/null >/dev/null 2>&1 &"
        print "        [ -x /usr/local/bin/tc002-ssh-diag ] && /usr/local/bin/tc002-ssh-diag </dev/null >/dev/null 2>&1 &"
        print "    fi"
        print "    if /usr/local/bin/busybox awk '{for(i=1;i<=NF;i++) if($i==\"softboot=1\") f=1} END{exit !f}' /proc/cmdline 2>/dev/null && [ -x /usr/local/bin/tc002-softboot-confirm.sh ]; then"
        print "        /bin/mkdir -p /tmp/log 2>/dev/null || true"
        print "        /usr/local/bin/tc002-softboot-confirm.sh >/tmp/log/softboot-confirm.log 2>&1 &"
        print "    fi"
        print "    # User startup scripts, after the project services, in name order and in the background."
        print "    # A failing script is logged and never fails the boot; a root filesystem safe boot skips them."
        print "    if [ -d /data/etc/rc.local.d ] && ! /usr/local/bin/busybox grep -q '^rootfs=safe ' /data/tc002/rootfs/status 2>/dev/null; then"
        print "        /bin/mkdir -p /tmp/log 2>/dev/null || true"
        print "        ( for f in /data/etc/rc.local.d/*; do [ -f \"$f\" ] && [ -x \"$f\" ] || continue; echo \"rc.local.d: start $f\"; \"$f\" </dev/null || echo \"rc.local.d: $f exited $?\"; done ) >/tmp/log/rc.local.d.log 2>&1 &"
        print "    fi"
        print "fi"
        next
    }
    if ($0 ~ /^setprop ctl\.start zkdisp/) {
        print "[ -f /etc/usb-booted ] && [ -x /usr/local/bin/busybox ] && /usr/local/bin/busybox dmesg > /tmp/early-dmesg-post-mi.txt 2>/dev/null || true"
    }
    print
    next
}

END {
    if (target == "init.rc") {
        if (!replaced_data) {
            print "ERROR: did not find mtd:data mount line in init.rc" > "/dev/stderr"
            exit 1
        }
        if (!patched_config) {
            print "ERROR: did not find squashfs /config mount line in init.rc" > "/dev/stderr"
            exit 1
        }
        if (!patched_res) {
            print "ERROR: did not find squashfs /res mount line in init.rc" > "/dev/stderr"
            exit 1
        }
        if (!replaced_zkswe) {
            print "ERROR: did not find service zkswe line in init.rc" > "/dev/stderr"
            exit 1
        }
    }
}
