package diskwriter

import (
	"errors"
	"os"
)

// The raw write path stays closed until the per-OS hardware spike (macOS,
// Windows 11 and Ubuntu, each with a scratch USB stick) has proven list →
// elevated open → write → readback. Two ways open it:
//
//   - Build time, for releases after the spike passed:
//     make cross RAW_WRITE_GATE=hardware-verified
//     which links -X …/internal/diskwriter.buildGate=hardware-verified.
//   - Run time, for the spike itself on a scratch drive:
//     TC002_RAW_WRITER=scratch-drive-spike tc002-gui
//
// The GUI forwards an open run-time gate to the elevated helper with
// --spike-gate, because pkexec and UAC do not pass the environment on.
var buildGate string

const (
	// GateEnv is the run-time gate variable.
	GateEnv = "TC002_RAW_WRITER"
	// GateSpikeValue opens the run-time gate.
	GateSpikeValue = "scratch-drive-spike"
	// GateBuildValue opens the build-time gate.
	GateBuildValue = "hardware-verified"
)

// ErrWriterGated is returned while the raw write path is closed.
var ErrWriterGated = errors.New("the built-in drive writer is awaiting hardware verification on macOS, Windows and Linux; write the image with Raspberry Pi Imager or use a drive that already has it")

// Gate reports whether raw writes are enabled and why.
type Gate struct {
	Open   bool   `json:"open"`
	Source string `json:"source,omitempty"` // "build" or "spike"
}

// WriterGate returns the current gate state.
func WriterGate() Gate {
	if buildGate == GateBuildValue {
		return Gate{Open: true, Source: "build"}
	}
	if os.Getenv(GateEnv) == GateSpikeValue {
		return Gate{Open: true, Source: "spike"}
	}
	return Gate{}
}
