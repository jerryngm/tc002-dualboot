/*
 * Position-independent ARMv7 (ARM-mode) soft-reboot trampoline and CPU1 holding pen
 * for SigmaStar SSD210 (pioneer3).
 *
 * Both stubs are copied to uncached physical staging DDR at 0x23FE0000 / 0x23FE1000
 * and entered via cpu_v7_reset() with MMU=off, D/I-caches=off, IRQ/FIQ=disabled,
 * and SCTLR.TE=0 (ARM execution state).
 */
	.syntax unified
	.arch armv7-a
	.section .rodata, "a"

	.arm
	.align 2
	.global tc002_cpu0_tramp_start
	.global tc002_cpu0_tramp_end
tc002_cpu0_tramp_start:
	dsb	sy
	isb

	ldr	r4, .Lstage_pa			@ 0x23FE1F04
	mov	r5, #5				@ breadcrumb 5: entered CPU0 ARM trampoline
	str	r5, [r4]
	dsb	sy

	ldr	r4, .Ldesc_base_pa		@ 0x23FE2000
1:
	ldmia	r4!, {r5, r6, r7}		@ r5=src_pa, r6=dst_pa, r7=word_count
	cmp	r7, #0
	beq	3f
2:
	ldr	r0, [r5], #4
	str	r0, [r6], #4
	subs	r7, r7, #1
	bne	2b
	b	1b
3:
	dsb	sy
	ldr	r4, .Lstage_pa			@ 0x23FE1F04
	mov	r5, #6				@ breadcrumb 6: post-copy before bx r3
	str	r5, [r4]
	dsb	sy

	mov	r0, #0
	mcr	p15, 0, r0, c7, c5, 0		@ ICIALLU (invalidate all I-cache)
	mcr	p15, 0, r0, c7, c5, 6		@ BPIALL  (invalidate branch predictor)
	dsb	sy
	isb

	mov	r0, #0
	mvn	r1, #0				@ r1 = 0xffffffff (DT/ATAG machine nr)
	ldr	r4, .Lr2_slot_pa		@ 0x23FE1F0C (DTB or ATAG PA slot)
	ldr	r2, [r4]
	ldr	r4, .Lr3_slot_pa		@ 0x23FE1F10 (kernel entry PA slot)
	ldr	r3, [r4]
	bx	r3

	.align 2
.Lstage_pa:		.word 0x23FE1F04
.Ldesc_base_pa:		.word 0x23FE2000
.Lr2_slot_pa:		.word 0x23FE1F0C
.Lr3_slot_pa:		.word 0x23FE1F10
tc002_cpu0_tramp_end:

	.arm
	.align 2
	.global tc002_cpu1_pen_start
	.global tc002_cpu1_pen_end
tc002_cpu1_pen_start:
	dsb	sy
	isb

	ldr	r4, .Lcpu1_flag_pa		@ 0x23FE1F00
	ldr	r5, .Lcpu1_flag_val		@ 0xCAFE1111
	str	r5, [r4]
	dsb	sy

	ldr	r4, .Lsec_magic_pa		@ 0x1F204058
	ldr	r5, .Lsec_magic_val		@ 0x0000BABE
1:
	ldrh	r1, [r4]
	cmp	r1, r5
	beq	2f
	nop
	nop
	nop
	nop
	b	1b
2:
	ldr	r4, .Lsec_lo_pa			@ 0x1F204050
	ldrh	r2, [r4]
	ldr	r4, .Lsec_hi_pa			@ 0x1F20404C
	ldrh	r3, [r4]
	orr	r3, r2, r3, lsl #16

	mov	r0, #0
	mcr	p15, 0, r0, c7, c5, 0		@ ICIALLU
	mcr	p15, 0, r0, c7, c5, 6		@ BPIALL
	dsb	sy
	isb
	bx	r3				@ enters Thumb-2 if bit 0 == 1

	.align 2
.Lcpu1_flag_pa:		.word 0x23FE1F00
.Lcpu1_flag_val:	.word 0xCAFE1111
.Lsec_magic_pa:		.word 0x1F204058
.Lsec_magic_val:	.word 0x0000BABE
.Lsec_lo_pa:		.word 0x1F204050
.Lsec_hi_pa:		.word 0x1F20404C
tc002_cpu1_pen_end:

	.section .note.GNU-stack,"",%progbits
