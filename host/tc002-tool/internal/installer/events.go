package installer

import "time"

// EventLevel classifies progress/log events for CLI or GUI rendering.
type EventLevel string

const (
	LevelInfo    EventLevel = "info"
	LevelWarning EventLevel = "warning"
	LevelError   EventLevel = "error"
	LevelSuccess EventLevel = "success"
)

// ProgressEvent is emitted by Installer operations so both CLI and future
// desktop GUI frontends (cmd/tc002-gui) can render structured progress without
// any stdout/stdin coupling.
type ProgressEvent struct {
	Timestamp time.Time
	Step      string
	Level     EventLevel
	Message   string
	Current   int64
	Total     int64
	// Addr is set on the "reconnect" event that reports the clock at a new
	// address (host:port) after a restart.
	Addr string `json:"Addr,omitempty"`
}

// ProgressCallback receives structured progress events.
type ProgressCallback func(ev ProgressEvent)

// ConfirmKind identifies a user acknowledgement gate.
type ConfirmKind string

const (
	// ConfirmPower asks the user to confirm the TC002 is on stable mains/dock power (C3).
	ConfirmPower ConfirmKind = "power"
	// ConfirmResWrite precedes replacing the internal res partition.
	ConfirmResWrite ConfirmKind = "res_write"
	// ConfirmUBootEraseWindow asks for explicit C3 acknowledgement before erasing mtd0 block 4.
	ConfirmUBootEraseWindow ConfirmKind = "uboot_erase_window"
)

// ConfirmRequest carries structured context for an interactive confirmation
// (CLI prompt or GUI modal dialog).
type ConfirmRequest struct {
	Kind    ConfirmKind
	Title   string
	Message string
	Plan    *PlanResult
}

// ConfirmCallback returns true if the user explicitly accepts the action.
type ConfirmCallback func(req ConfirmRequest) (bool, error)

// StatusResult matches Frozen Contract #1 `tc002-dualboot status --json`.
type StatusResult struct {
	State        string `json:"state"`
	HookVersion  int    `json:"hook_version"`
	Softboot     bool   `json:"softboot"`
	RamUnlocked  bool   `json:"ram_unlocked"`
	MTD0SHA256   string `json:"mtd0_sha256"`
	UbootSHA256  string `json:"uboot_sha256"`
	Stage1SHA256 string `json:"stage1_sha256"`
	UnameV       string `json:"uname_v"`
	DeviceID     string `json:"device_id"`
}

// PlanResult matches Frozen Contract #1 `tc002-dualboot plan --json`.
type PlanResult struct {
	State              string `json:"state"`
	Action             string `json:"action"`
	RamUnlockedCurrent bool   `json:"ram_unlocked_current"`
	RamUnlockedTarget  bool   `json:"ram_unlocked_target"`
	BootargsBefore     string `json:"bootargs_before"`
	BootargsAfter      string `json:"bootargs_after"`
	CurrentMTD0SHA256  string `json:"current_mtd0_sha256"`
	ExpectedMTD0SHA256 string `json:"expected_mtd0_sha256"`
	UbootTailInvariant bool   `json:"uboot_tail_invariant"`
}
