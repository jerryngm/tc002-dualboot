#ifndef TC002_STAGE1_WDT_H
#define TC002_STAGE1_WDT_H

#define WDT_MIN_SEC     10
#define WDT_MAX_SEC     45
#define WDT_DEFAULT_SEC 45

/* SigmaStar SSD210/Pioneer3 hardware WDT registers */
#define WDT_PAGE_PA       0x1F006000UL
#define WDT_CLR_OFF       0x00U
#define WDT_MAX_PRD_L_OFF 0x10U
#define WDT_MAX_PRD_H_OFF 0x14U
#define WDT_CLK_HZ        12000000U

/* Clamp WDT timeout strictly to [WDT_MIN_SEC..WDT_MAX_SEC] (10..45 s). */
int wdt_clamp_sec(int sec);

/*
 * Arm 1 s hardware WDT via /dev/mem (falling back to mknod /tmp/mem c 1 1)
 * and invoke reboot(RB_AUTOBOOT) so fail_safe_exit never hangs to 60 s MCU wipe.
 */
void wdt_arm_reboot_1s(void);

#endif /* TC002_STAGE1_WDT_H */
