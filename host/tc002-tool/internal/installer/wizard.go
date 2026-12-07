package installer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
)

// The guided flow is expressed as data so the CLI and a future GUI render the
// same questions, defaults and disclosures. A frontend implements Prompter;
// the flow itself does no I/O.

// QuestionID identifies a guided question.
type QuestionID string

const (
	QuestionUSBApps     QuestionID = "usbApps"
	QuestionUSBDefault  QuestionID = "usbDefault"
	QuestionTimezone    QuestionID = "atomicstackTimezone"
	QuestionWifi        QuestionID = "wifi"
	QuestionMCUUpdate   QuestionID = "mcuUpdate"
	QuestionMCUConfirm  QuestionID = "mcuConfirm"
	QuestionInternalApp QuestionID = "internalApp"
	QuestionToolbox     QuestionID = "toolbox"
	QuestionRootfs      QuestionID = "rootfs"
	QuestionSSHKey      QuestionID = "sshKey"
	QuestionConfirm     QuestionID = "confirm"
)

// Option is one answer to a Question.
type Option struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	// Disabled options are shown greyed out with Reason in a GUI.
	Disabled bool   `json:"disabled,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Question is a single-choice prompt.
type Question struct {
	ID      QuestionID `json:"id"`
	Title   string     `json:"title"`
	Help    string     `json:"help,omitempty"`
	Options []Option   `json:"options"`
	Default string     `json:"default"`
	// Preview is set only on QuestionConfirm.
	Preview *SetupPreview `json:"preview,omitempty"`
}

// TextQuestion is a free-text prompt. Secret prompts must not echo the answer.
type TextQuestion struct {
	ID    QuestionID `json:"id"`
	Title string     `json:"title"`
	Help  string     `json:"help,omitempty"`
	// Error explains why the previous answer was refused; it never contains
	// the answer itself.
	Error string `json:"error,omitempty"`
	// Secret is true for the password prompt.
	Secret bool `json:"secret,omitempty"`
	// Prompt is a short input label; Default is kept when the answer is empty
	// (never set for a secret).
	Prompt  string `json:"prompt,omitempty"`
	Default string `json:"default,omitempty"`
}

// Prompter asks one question and returns the chosen option value. Returning
// ErrGuidedCancelled (or a context error) aborts without changes.
// AskText returns a typed answer; ErrGuidedBack steps back. For a Secret
// question the frontend reads the answer without echo, and an empty answer is
// allowed (open network).
type Prompter interface {
	Ask(ctx context.Context, q Question) (string, error)
	AskText(ctx context.Context, q TextQuestion) (Secret, error)
}

// ErrGuidedCancelled reports that the user left the guided setup.
var ErrGuidedCancelled = errors.New("guided setup cancelled")

// ErrGuidedBack asks the flow to return to the previous question.
var ErrGuidedBack = errors.New("guided setup: back")

// GuidedQuestion builds the question for id given the answers so far.
func GuidedQuestion(id QuestionID, sel Selection) Question {
	gate := func(o Option) Option {
		if !sel.Experimental {
			o.Disabled = true
			o.Reason = "Experimental: hardware coexistence not yet proven. Start setup with --experimental to enable."
		}
		return o
	}
	switch id {
	case QuestionUSBApps:
		return Question{ID: id, Title: "Which apps should be installed on the USB drive?",
			Help:    "Each app is tried once on the next USB boot and kept only if healthy. The internal app is chosen separately.",
			Default: usbAppsAnswer(sel),
			Options: []Option{
				{Value: usbAppsAwtrix, Label: "AWTRIX NG (latest stable)", Description: "Downloaded from the official GitHub release and verified before use."},
				{Value: usbAppsAtomic, Label: "Atomicstack " + packages.AtomicstackPinned.Tag, Description: "Reviewed release; every file is checked against its manifest."},
				{Value: usbAppsBoth, Label: "Both", Description: "Switch between them in the boot switcher at " + SwitcherURL + "."},
				{Value: usbAppsNone, Label: "None", Description: "Keep what is on the drive."},
			}}
	case QuestionUSBDefault:
		if len(sel.USBApps) == 0 {
			// Nothing new is installed: choose among the drive's apps, or keep.
			def := string(sel.USBDefault)
			if def == "" {
				def = string(USBDefaultKeep)
			}
			opts := []Option{{Value: string(USBDefaultKeep), Label: "Keep the current choice"}}
			for _, a := range sel.InstalledUSBApps {
				opts = append(opts, Option{Value: string(a), Label: USBAppName(a), Description: "Already on the drive."})
			}
			return Question{ID: id, Title: "Which installed app should start when the clock boots from USB?",
				Help:    "The other apps can be started from the boot switcher at " + SwitcherURL + ".",
				Default: def, Options: opts}
		}
		def := string(sel.USBDefault)
		if def != string(USBDefaultAtomic) {
			def = string(USBDefaultAwtrix)
		}
		return Question{ID: id, Title: "Which should start when the clock boots from USB?",
			Help:    "The other app can be started from the boot switcher at " + SwitcherURL + ".",
			Default: def,
			Options: []Option{
				{Value: string(USBDefaultAwtrix), Label: "AWTRIX NG"},
				{Value: string(USBDefaultAtomic), Label: "Atomicstack"},
			}}
	case QuestionWifi:
		return Question{ID: id, Title: "Set the clock's Wi-Fi now?",
			Help: "Optional; written for the selected USB apps. The network name and password are converted on this computer and written to the USB drive; " +
				"the drive's copy is deleted after the first boot. The password is never shown or logged.",
			Default: "no",
			Options: []Option{
				{Value: "no", Label: "No, set it up on the clock later", Description: "A network the clock already has is kept."},
				{Value: "yes", Label: "Yes, enter the network name and password", Description: "Replaces any network the clock already has."},
			}}
	case QuestionMCUUpdate:
		elig, why := sel.MCUStatus.Eligibility()
		yes := Option{Value: "yes", Label: "Yes, allow the persistent update", Description: "Only for an eligible stock chip; you confirm this exact clock next."}
		if elig != MCUEligible {
			yes.Disabled = true
			yes.Reason = why
		}
		return Question{ID: id, Title: "Update the microphone chip for full AWTRIX microphone support?",
			Help: "Chip on this drive's clock: " + why + ". The update changes a chip shared by both boot modes and stays in place " +
				"after the USB drive is removed, after rolling back the USB app and after restoring stock.",
			Default: "no",
			Options: []Option{
				{Value: "no", Label: "No, keep the current chip firmware", Description: "AWTRIX runs with the capabilities the chip already has."},
				yes,
			}}
	case QuestionMCUConfirm:
		st := sel.MCUStatus
		if st == nil {
			st = &MCUStatus{}
		}
		return Question{ID: id, Title: "Approve the permanent microphone chip update for clock " + st.UID + " (" + st.Version + ")?",
			Help:    strings.Join(MCURiskWarnings, " ") + " The approval applies only to this clock and is used once.",
			Default: "no",
			Options: []Option{
				{Value: "no", Label: "No, do not update the chip"},
				{Value: "yes", Label: "Yes, update the chip of clock " + st.UID, Description: "AWTRIX flashes it on a boot after the new setup is confirmed healthy."},
			}}
	case QuestionInternalApp:
		return Question{ID: id, Title: "Which app should run when the USB drive is removed?",
			Help:    "This is what the clock runs from its internal storage.",
			Default: string(sel.InternalApp),
			Options: []Option{
				{Value: string(InternalAppStock), Label: "Keep the Ulanzi UI", Description: "No change to internal storage."},
				gate(Option{Value: string(InternalAppAtomic), Label: "Atomicstack",
					Description: "Rewrites internal res. Returning to Ulanzi needs this clock's own res backup."}),
			}}
	case QuestionToolbox:
		return Question{ID: id, Title: "Where should the nshbox command-line tools be installed?",
			Help:    "Optional. Boot does not depend on nshbox, and existing BusyBox links are never replaced.",
			Default: string(sel.Toolbox),
			Options: []Option{
				{Value: string(ToolboxUSB), Label: "USB drive", Description: "Recommended. No internal write."},
				{Value: string(ToolboxStock), Label: "Internal storage", Description: "Writes to the internal /data partition."},
				{Value: string(ToolboxBoth), Label: "Both", Description: "Writes to the internal /data partition as well as USB."},
				{Value: string(ToolboxNeither), Label: "Neither"},
			}}
	case QuestionRootfs:
		return Question{ID: id, Title: "How should the USB system treat changes to its root filesystem?",
			Help:    "Persistent keeps edits to / on TC002DATA across boots. Project-owned files always win, and a reset or safe boot from the FAT partition recovers a bad state.",
			Default: sel.Rootfs,
			Options: []Option{
				{Value: RootfsKeep, Label: "Keep current (Clean on a new drive)"},
				{Value: RootfsClean, Label: "Clean — root filesystem changes reset every boot (today's behavior)"},
				{Value: RootfsPersistent, Label: "Persistent — keep changes to / on TC002DATA; project files always win; reset or safe boot from FAT"},
			}}
	}
	return Question{ID: id}
}

// GuidedOptions adds optional questions to RunGuidedWith.
type GuidedOptions struct {
	// OfferSSHKey asks QuestionSSHKey with SSHKeys as the choices (usually
	// FindSSHPublicKeys). With no keys, only "Don't add a key" is offered.
	OfferSSHKey bool
	SSHKeys     []SSHPublicKey
	// PreselectSSHKey defaults the SSH question to the first key; set it only
	// for a fresh setup.
	PreselectSSHKey bool
	// Timezone is the suggested Atomicstack time zone (usually HostTimezone).
	Timezone string
}

// Answers to QuestionUSBApps.
const (
	usbAppsAwtrix = "awtrix"
	usbAppsAtomic = "atomicstack"
	usbAppsBoth   = "both"
	usbAppsNone   = "none"
)

func usbAppsAnswer(sel Selection) string {
	switch a, b := sel.HasUSBApp(USBAppAwtrix), sel.HasUSBApp(USBAppAtomic); {
	case a && b:
		return usbAppsBoth
	case a:
		return usbAppsAwtrix
	case b:
		return usbAppsAtomic
	}
	return usbAppsNone
}

// setUSBApps applies an answer to QuestionUSBApps. The default app follows
// the selection (AWTRIX when both), and Atomicstack settings are dropped when
// Atomicstack is no longer selected.
func setUSBApps(sel *Selection, ans string) {
	switch ans {
	case usbAppsAwtrix:
		sel.USBApps = []USBAppChoice{USBAppAwtrix}
	case usbAppsAtomic:
		sel.USBApps = []USBAppChoice{USBAppAtomic}
	case usbAppsBoth:
		sel.USBApps = []USBAppChoice{USBAppAwtrix, USBAppAtomic}
	default:
		sel.USBApps = []USBAppChoice{}
	}
	sel.USBDefault = ""
	if !sel.HasUSBApp(USBAppAtomic) {
		sel.AtomicstackTimezone, sel.AtomicstackNTP = "", ""
	}
	*sel = sel.Normalize()
}

// RunGuided walks the questions starting from base (DefaultGuidedSelection for
// a fresh setup, or the current selection when updating), resolves a preview
// and asks for confirmation. It returns the confirmed selection and preview.
// Nothing is written; on cancellation the caller's state is unchanged.
func RunGuided(ctx context.Context, p Prompter, base Selection, r Resolver, now func() time.Time) (Selection, *SetupPreview, error) {
	return RunGuidedWith(ctx, p, base, r, now, GuidedOptions{})
}

// RunGuidedWith is RunGuided with optional questions.
func RunGuidedWith(ctx context.Context, p Prompter, base Selection, r Resolver, now func() time.Time, opts GuidedOptions) (Selection, *SetupPreview, error) {
	if now == nil {
		now = time.Now
	}
	sel := base.Normalize()
	if err := sel.Validate(); err != nil {
		return Selection{}, nil, err
	}
	order := []QuestionID{QuestionUSBApps, QuestionUSBDefault, QuestionTimezone, QuestionWifi, QuestionMCUUpdate, QuestionMCUConfirm, QuestionInternalApp, QuestionToolbox, QuestionRootfs}
	if opts.OfferSSHKey {
		order = append(order, QuestionSSHKey)
	}
	order = append(order, QuestionConfirm)
	for i := 0; i < len(order); {
		if err := ctx.Err(); err != nil {
			return Selection{}, nil, err
		}
		id := order[i]
		back := func() {
			for i > 0 {
				i--
				if !skippedQuestion(order[i], sel) {
					break
				}
			}
		}
		if skippedQuestion(id, sel) {
			switch id {
			case QuestionMCUUpdate:
				sel.MCUUpdate = false
				sel.MCUClock = ""
			case QuestionMCUConfirm:
				// Skipped only when the update was not chosen.
			case QuestionWifi:
				clearWifi(&sel)
			case QuestionTimezone:
				sel.AtomicstackTimezone = ""
			}
			i++
			continue
		}
		if id == QuestionTimezone {
			tz, err := askTimezone(ctx, p, sel, opts.Timezone)
			if errors.Is(err, ErrGuidedBack) {
				back()
				continue
			}
			if err != nil {
				return Selection{}, nil, err
			}
			sel.AtomicstackTimezone = tz
			i++
			continue
		}
		var q Question
		var preview *SetupPreview
		if id == QuestionConfirm {
			var err error
			preview, err = PreviewSetup(ctx, sel, r, now())
			if err != nil {
				return Selection{}, nil, err
			}
			q = Question{ID: id, Title: "Review the planned changes", Default: "yes", Preview: preview,
				Options: []Option{{Value: "yes", Label: "Continue"}, {Value: "no", Label: "Cancel"}}}
		} else if id == QuestionSSHKey {
			q = SSHKeyQuestion(opts.SSHKeys, sel, opts.PreselectSSHKey)
		} else {
			q = GuidedQuestion(id, sel)
		}
		ans, err := p.Ask(ctx, q)
		if errors.Is(err, ErrGuidedBack) {
			back()
			continue
		}
		if err != nil {
			return Selection{}, nil, err
		}
		if !allowed(q, ans) {
			return Selection{}, nil, fmt.Errorf("%w: %q is not an available answer to %s", ErrInvalidAnswer, ans, id)
		}
		switch id {
		case QuestionUSBApps:
			setUSBApps(&sel, ans)
		case QuestionUSBDefault:
			sel.USBDefault = USBDefaultChoice(ans)
		case QuestionWifi:
			clearWifi(&sel)
			if ans == "yes" {
				back, err := askWifi(ctx, p, &sel)
				if err != nil {
					return Selection{}, nil, err
				}
				if back {
					continue
				}
			}
		case QuestionMCUUpdate:
			sel.MCUUpdate = ans == "yes"
			sel.MCUClock = ""
		case QuestionMCUConfirm:
			sel.MCUUpdate = ans == "yes"
			sel.MCUClock = ""
			if sel.MCUUpdate && sel.MCUStatus != nil {
				sel.MCUClock = sel.MCUStatus.UID
			}
		case QuestionInternalApp:
			sel.InternalApp = InternalAppChoice(ans)
		case QuestionToolbox:
			sel.Toolbox = ToolboxTarget(ans)
		case QuestionRootfs:
			sel.Rootfs = ans
		case QuestionSSHKey:
			sel.SSHKey = ""
			opts.PreselectSSHKey = false // a revisit keeps the answer, including "none"
			for _, k := range opts.SSHKeys {
				if k.Path == ans {
					sel.SSHKey = k.Line
					break
				}
			}
		case QuestionConfirm:
			if ans != "yes" {
				return Selection{}, nil, ErrGuidedCancelled
			}
			return sel, preview, nil
		}
		i++
	}
	return Selection{}, nil, ErrGuidedCancelled
}

// skippedQuestion reports questions that do not apply to the selected USB apps.
func skippedQuestion(id QuestionID, sel Selection) bool {
	switch id {
	case QuestionUSBDefault:
		if len(sel.USBApps) == 0 {
			return len(sel.InstalledUSBApps) < 2
		}
		return len(sel.USBApps) < 2
	case QuestionTimezone:
		return !sel.HasUSBApp(USBAppAtomic)
	case QuestionWifi:
		return len(sel.USBApps) == 0
	case QuestionMCUUpdate:
		// Offered only for AWTRIX and a chip the drive reports as updatable;
		// the preview explains any other state.
		if !sel.HasUSBApp(USBAppAwtrix) && !sel.hasInstalledUSBApp(USBAppAwtrix) {
			return true
		}
		e, _ := sel.MCUStatus.Eligibility()
		return e != MCUEligible
	case QuestionMCUConfirm:
		return !sel.MCUUpdate || skippedQuestion(QuestionMCUUpdate, sel)
	}
	return false
}

// askTimezone asks for Atomicstack's time zone until the answer is valid. An
// empty answer keeps the current value, else the suggested one.
func askTimezone(ctx context.Context, p Prompter, sel Selection, suggested string) (string, error) {
	def := sel.AtomicstackTimezone
	if def == "" && ValidAtomicstackTimezone(suggested) {
		def = suggested
	}
	q := TextQuestion{ID: QuestionTimezone, Title: "Atomicstack time zone", Prompt: "Time zone", Default: def,
		Help: "An IANA name such as Europe/Berlin or a POSIX TZ rule. Press Enter to keep the default; " +
			"Atomicstack uses it only until its own settings are changed."}
	for {
		ans, err := p.AskText(ctx, q)
		if err != nil {
			return "", err
		}
		tz := strings.TrimSpace(string(ans.Bytes()))
		ans.Zero()
		if tz == "" {
			return def, nil
		}
		if ValidAtomicstackTimezone(tz) {
			return tz, nil
		}
		q.Error = "That is not a valid time zone: use an IANA name such as Australia/Sydney or a POSIX TZ rule, up to 64 characters."
	}
}

func clearWifi(sel *Selection) {
	sel.WifiPassword.Zero()
	sel.WifiSSID, sel.WifiReplace, sel.WifiPassword = "", false, Secret{}
}

// askWifi collects the network name and password, asking again until the pair
// is acceptable. back reports that the user left the Wi-Fi step. Entering the
// credentials means replacing whatever the clock has, so WifiReplace is set.
func askWifi(ctx context.Context, p Prompter, sel *Selection) (back bool, err error) {
	ssidQ := TextQuestion{ID: QuestionWifi, Title: "Wi-Fi network name (SSID)", Help: "1 to 32 bytes.", Prompt: "Network name"}
	for {
		ssid, err := p.AskText(ctx, ssidQ)
		if errors.Is(err, ErrGuidedBack) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		name := string(ssid.Bytes())
		ssid.Zero()
		if validateWifi(name, nil) != nil {
			ssidQ.Error = "The network name must be 1 to 32 bytes."
			continue
		}
		ssidQ.Error = ""
		pwQ := TextQuestion{ID: QuestionWifi, Secret: true, Title: "Wi-Fi password (not shown)",
			Help: "8 to 63 characters, or 64 hex digits. Leave empty only for an open network."}
		for {
			pw, err := p.AskText(ctx, pwQ)
			if errors.Is(err, ErrGuidedBack) {
				break // ask the name again
			}
			if err != nil {
				return false, err
			}
			if validateWifi(name, pw.Bytes()) != nil {
				pw.Zero()
				pwQ.Error = "That password is not valid: use 8 to 63 printable characters, 64 hex digits, or nothing for an open network."
				continue
			}
			sel.WifiSSID, sel.WifiPassword, sel.WifiReplace = name, pw, true
			return false, nil
		}
	}
}

// ErrInvalidAnswer: a prompter returned a value that is not an enabled option.
var ErrInvalidAnswer = errors.New("invalid answer")

func allowed(q Question, ans string) bool {
	for _, o := range q.Options {
		if o.Value == ans && !o.Disabled {
			return true
		}
	}
	return false
}

func boolValue(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
