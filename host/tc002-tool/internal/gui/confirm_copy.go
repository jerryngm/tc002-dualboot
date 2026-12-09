package gui

import "tc002-tool/internal/installer"

// Confirmation kinds raised by the GUI itself rather than by the engine.
const (
	// ConfirmSwitcherPassword precedes replacing the boot switcher password on a mounted TC002BOOT drive.
	ConfirmSwitcherPassword installer.ConfirmKind = "switcher_password"
	// ConfirmStageUSB precedes writing reviewed packages to a TC002BOOT drive (USB setup).
	ConfirmStageUSB installer.ConfirmKind = "stage_usb"
	// ConfirmStage1Upgrade precedes replacing the boot helper (stage1) on the clock.
	ConfirmStage1Upgrade installer.ConfirmKind = "stage1_upgrade"
	// ConfirmToolboxInstall precedes writing nshbox to the clock's internal /data.
	ConfirmToolboxInstall installer.ConfirmKind = "toolbox_install"
	// ConfirmToolboxRemove precedes deleting nshbox from the clock's internal /data.
	ConfirmToolboxRemove installer.ConfirmKind = "toolbox_remove"
)

// Modal levels and confirmation modes understood by the web frontend.
const (
	levelDanger  = "danger"
	levelWarning = "warning"
	modeTypeWord = "type"
	modeHold     = "hold"
)

// ConfirmCopy is the plain-language content of a confirmation modal. Every
// modal needs a deliberate gesture: typing Word, or holding the button for
// three seconds. Enter alone and Escape never confirm.
type ConfirmCopy struct {
	Level    string   `json:"level"`
	Title    string   `json:"title"`
	Risk     string   `json:"risk"`
	BackedUp string   `json:"backedUp"`
	Recovery string   `json:"recovery"`
	Mode     string   `json:"mode"`
	Word     string   `json:"word,omitempty"`
	Action   string   `json:"action"`
	Checks   []string `json:"checks"`
}

var confirmCopy = map[installer.ConfirmKind]ConfirmCopy{
	installer.ConfirmPower: {
		Level:    levelDanger,
		Title:    "Keep the clock powered",
		Risk:     "The next steps back up the clock and then rewrite part of its boot storage. Losing power while that happens can leave the clock unable to start.",
		BackedUp: "All six flash partitions are copied to this computer and verified before anything is written.",
		Recovery: "If the install stops part-way, the clock keeps its stock firmware. Restore boot settings in Maintenance uses the backup made now.",
		Mode:     modeHold,
		Action:   "Hold to start",
		Checks: []string{
			"The clock is plugged into its power supply.",
			"This computer will stay awake and on Wi-Fi.",
		},
	},
	installer.ConfirmUBootEraseWindow: {
		Level:    levelDanger,
		Title:    "Rewrite the boot settings",
		Risk:     "For about one second the clock's boot settings (mtd0 block 4) are erased and rewritten. If power is lost in that moment, the clock may not start again without hardware tools.",
		BackedUp: "Install saves and verifies a backup of all six flash partitions just before this step. RAM unlock, Remove dual-boot and Restore boot settings do not make a new backup: use Back up the clock first.",
		Recovery: "The write is read back and checked. If the check fails, the original block is written back from the backup while the clock is still connected.",
		Mode:     modeTypeWord,
		Word:     "YES",
		Action:   "Rewrite now",
		Checks:   []string{"The clock is still on its power supply."},
	},
	installer.ConfirmResWrite: {
		Level:    levelDanger,
		Title:    "Replace the clock's internal interface",
		Risk:     "The clock's res partition (mtd3, 8 MiB) is rewritten in 64 KiB blocks, each read back. The stock interface and its watchdog are stopped first so they cannot erase /data.",
		BackedUp: "Nothing new is backed up. The mtd3-res.bin backup you selected is the only way back to this clock's own Ulanzi interface.",
		Recovery: "If writing stops part-way, run Restore with this clock's backup before restarting the clock.",
		Mode:     modeTypeWord,
		Word:     "YES",
		Action:   "Write res",
		Checks:   []string{"The backup is from this clock.", "The clock is on its power supply."},
	},
	ConfirmSwitcherPassword: {
		Level:    levelWarning,
		Title:    "Change the boot switcher password",
		Risk:     "The new password replaces the current one. The switcher page asks for it before it lets anyone choose what the clock starts.",
		BackedUp: "Nothing on the clock changes. Only the password file on the TC002BOOT drive is replaced.",
		Recovery: "If you forget it, plug the drive into this computer and set a new password here.",
		Mode:     modeTypeWord,
		Word:     "YES",
		Action:   "Save password",
		Checks:   []string{"I will keep the new password somewhere safe."},
	},
	ConfirmStageUSB: {
		Level:    levelWarning,
		Title:    "Write these packages to the drive",
		Risk:     "Packages are downloaded, checked against their published digests and written to the TC002BOOT drive. Nothing on the clock changes until it starts from this drive.",
		BackedUp: "Files the packages replace on the drive are not kept.",
		Recovery: "Run setup again to choose different apps, or write the USB image again to start over.",
		Mode:     modeTypeWord,
		Word:     "YES",
		Action:   "Write to drive",
		Checks:   []string{},
	},
	ConfirmStage1Upgrade: {
		Level:    levelWarning,
		Title:    "Update the boot helper",
		Risk:     "The boot helper the clock runs at every start is replaced with the version in this app. The new file is copied to the clock, checked and test-run first, then swapped in at once. Losing power during the swap can leave the clock without a working boot helper.",
		BackedUp: "The boot settings (mtd0) are not changed. The previous boot helper is not kept.",
		Recovery: "A boot helper that fails its self-test at start is skipped and the clock starts its stock firmware. Then update the boot helper again, or use Remove dual-boot in Maintenance › Recovery.",
		Mode:     modeHold,
		Action:   "Hold to update",
		Checks:   []string{"The clock is on its power supply."},
	},
	ConfirmToolboxInstall: {
		Level:    levelWarning,
		Title:    "Install the command-line tools on the clock",
		Risk:     "nshbox is downloaded, checked against its reviewed SHA-256 and copied to /data/bin/nshbox on the clock's internal storage. The copy is checked on the clock before it takes the name. An older nshbox file there is replaced. No other file changes and no command links are created.",
		BackedUp: "Nothing is backed up. Boot settings, the interface and the USB drive are not changed.",
		Recovery: "Remove the tools here at any time. The clock does not need nshbox to start.",
		Mode:     modeHold,
		Action:   "Hold to install",
		Checks:   []string{"The clock is on its power supply."},
	},
	ConfirmToolboxRemove: {
		Level:    levelWarning,
		Title:    "Remove the command-line tools from the clock",
		Risk:     "/data/bin/nshbox is deleted from the clock's internal storage if it is the nshbox this app installs. A link or a different file at that path is left alone.",
		BackedUp: "Nothing is backed up. Nothing else on the clock changes.",
		Recovery: "Install the tools again here at any time.",
		Mode:     modeHold,
		Action:   "Hold to remove",
		Checks:   []string{},
	},
}

// copyFor returns the modal copy for kind, or nil for an unknown kind; the
// frontend then shows a generic typed Danger confirmation.
func copyFor(kind installer.ConfirmKind) *ConfirmCopy {
	c, ok := confirmCopy[kind]
	if !ok {
		return nil
	}
	return &c
}
