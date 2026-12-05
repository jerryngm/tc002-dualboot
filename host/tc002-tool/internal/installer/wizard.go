package installer

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// The guided flow is expressed as data so the CLI and a future GUI render the
// same questions, defaults and disclosures. A frontend implements Prompter;
// the flow itself does no I/O.

// QuestionID identifies a guided question.
type QuestionID string

const (
	QuestionUSBApp      QuestionID = "usbApp"
	QuestionMCUUpdate   QuestionID = "mcuUpdate"
	QuestionInternalApp QuestionID = "internalApp"
	QuestionToolbox     QuestionID = "toolbox"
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

// Prompter asks one question and returns the chosen option value. Returning
// ErrGuidedCancelled (or a context error) aborts without changes.
type Prompter interface {
	Ask(ctx context.Context, q Question) (string, error)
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
	case QuestionUSBApp:
		return Question{ID: id, Title: "Which app should run on the panel when booted from the USB drive?",
			Help:    "One app owns the panel at a time. The internal app is chosen separately.",
			Default: string(sel.USBApp),
			Options: []Option{
				{Value: string(USBAppStock), Label: "Keep the Ulanzi UI", Description: "No change to the USB app."},
				{Value: string(USBAppAwtrix), Label: "AWTRIX NG (latest stable)", Description: "Downloaded from the official GitHub release and verified before use."},
				gate(Option{Value: string(USBAppAtomic), Label: "Atomicstack", Description: "Needs the USB drive to stay mounted."}),
			}}
	case QuestionMCUUpdate:
		return Question{ID: id, Title: "Update the microphone chip for full AWTRIX microphone support?",
			Help: "A capable chip is used as is. The update changes a chip shared by both boot modes and stays in place " +
				"after the USB drive is removed, after rolling back the USB app and after restoring stock.",
			Default: boolValue(sel.MCUUpdate),
			Options: []Option{
				{Value: "no", Label: "No, keep the current chip firmware", Description: "AWTRIX runs with the capabilities the chip already has."},
				{Value: "yes", Label: "Yes, allow the persistent update", Description: "Only offered on an eligible, qualified chip; asked again before flashing."},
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
	}
	return Question{ID: id}
}

// RunGuided walks the questions starting from base (DefaultGuidedSelection for
// a fresh setup, or the current selection when updating), resolves a preview
// and asks for confirmation. It returns the confirmed selection and preview.
// Nothing is written; on cancellation the caller's state is unchanged.
func RunGuided(ctx context.Context, p Prompter, base Selection, r Resolver, now func() time.Time) (Selection, *SetupPreview, error) {
	if now == nil {
		now = time.Now
	}
	sel := base.Normalize()
	if err := sel.Validate(); err != nil {
		return Selection{}, nil, err
	}
	order := []QuestionID{QuestionUSBApp, QuestionMCUUpdate, QuestionInternalApp, QuestionToolbox, QuestionConfirm}
	for i := 0; i < len(order); {
		if err := ctx.Err(); err != nil {
			return Selection{}, nil, err
		}
		id := order[i]
		if id == QuestionMCUUpdate && sel.USBApp != USBAppAwtrix {
			sel.MCUUpdate = false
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
		} else {
			q = GuidedQuestion(id, sel)
		}
		ans, err := p.Ask(ctx, q)
		if errors.Is(err, ErrGuidedBack) {
			for i > 0 {
				i--
				if order[i] != QuestionMCUUpdate || sel.USBApp == USBAppAwtrix {
					break
				}
			}
			continue
		}
		if err != nil {
			return Selection{}, nil, err
		}
		if !allowed(q, ans) {
			return Selection{}, nil, fmt.Errorf("%w: %q is not an available answer to %s", ErrInvalidAnswer, ans, id)
		}
		switch id {
		case QuestionUSBApp:
			sel.USBApp = USBAppChoice(ans)
		case QuestionMCUUpdate:
			sel.MCUUpdate = ans == "yes"
		case QuestionInternalApp:
			sel.InternalApp = InternalAppChoice(ans)
		case QuestionToolbox:
			sel.Toolbox = ToolboxTarget(ans)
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
