package installer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/runlog"
)

type scripted struct {
	answers []any // string answer or error
	asked   []Question
}

func (s *scripted) Ask(_ context.Context, q Question) (string, error) {
	s.asked = append(s.asked, q)
	if len(s.answers) == 0 {
		return "", errors.New("script exhausted")
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	if err, ok := a.(error); ok {
		return "", err
	}
	return a.(string), nil
}

func ids(qs []Question) []QuestionID {
	var out []QuestionID
	for _, q := range qs {
		out = append(out, q.ID)
	}
	return out
}

func TestGuidedAwtrixFlowAsksMCUAndConfirms(t *testing.T) {
	p := &scripted{answers: []any{"awtrix", "no", "stock", "usb", "yes"}}
	sel, prev, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	want := []QuestionID{QuestionUSBApp, QuestionMCUUpdate, QuestionInternalApp, QuestionToolbox, QuestionConfirm}
	if got := ids(p.asked); len(got) != len(want) {
		t.Fatalf("asked %v", got)
	}
	if sel.USBApp != USBAppAwtrix || sel.MCUUpdate || prev == nil || len(prev.Packages) != 2 {
		t.Fatalf("sel=%+v prev=%+v", sel, prev)
	}
	if p.asked[0].Default != "stock" || p.asked[3].Default != "usb" {
		t.Fatal("fresh guided defaults must keep the UI and preselect USB nshbox")
	}
	if p.asked[1].Default != "no" {
		t.Fatal("MCU update must default to no")
	}
}

func TestGuidedSkipsMCUForStock(t *testing.T) {
	p := &scripted{answers: []any{"stock", "stock", "neither", "yes"}}
	sel, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range p.asked {
		if q.ID == QuestionMCUUpdate {
			t.Fatal("MCU question asked without AWTRIX")
		}
	}
	if sel.Toolbox != ToolboxNeither {
		t.Fatalf("sel %+v", sel)
	}
}

func TestGuidedBackClearsMCUWhenAppChanges(t *testing.T) {
	// awtrix -> yes(MCU) -> back -> back -> stock -> internal stock -> toolbox -> confirm
	p := &scripted{answers: []any{"awtrix", "yes", ErrGuidedBack, ErrGuidedBack, "stock", "stock", "usb", "yes"}}
	sel, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if sel.MCUUpdate || sel.USBApp != USBAppStock {
		t.Fatalf("MCU consent must not survive switching away from AWTRIX: %+v", sel)
	}
}

func TestGuidedRejectsDisabledAtomicstack(t *testing.T) {
	p := &scripted{answers: []any{"atomicstack"}}
	_, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("want ErrInvalidAnswer, got %v", err)
	}
	if !p.asked[0].Options[2].Disabled {
		t.Fatal("Atomicstack option must be disabled without --experimental")
	}
	if runlog.Classify(err) != runlog.ReasonInvalidSelection {
		t.Fatalf("classify %v", runlog.Classify(err))
	}
}

func TestGuidedCancelAtConfirm(t *testing.T) {
	p := &scripted{answers: []any{"stock", "stock", "usb", "no"}}
	_, prev, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if !errors.Is(err, ErrGuidedCancelled) || prev != nil {
		t.Fatalf("want cancel, got %v", err)
	}
	if runlog.Classify(err) != runlog.ReasonCancelled {
		t.Fatal("cancel must classify as cancelled")
	}
}

func TestGuidedUpdateKeepsCurrentSelection(t *testing.T) {
	cur := Selection{USBApp: USBAppAwtrix, InternalApp: InternalAppStock, Toolbox: ToolboxBoth}
	p := &scripted{answers: []any{"awtrix", "no", "stock", "both", "yes"}}
	if _, _, err := RunGuided(context.Background(), p, cur, newFake(), time.Now); err != nil {
		t.Fatal(err)
	}
	if p.asked[0].Default != "awtrix" || p.asked[3].Default != "both" {
		t.Fatal("update must default to the current selection")
	}
}

func TestGuidedResolveFailureClassified(t *testing.T) {
	r := newFake()
	r.fail = errors.New("boom")
	p := &scripted{answers: []any{"awtrix", "no", "stock", "usb"}}
	_, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), r, time.Now)
	if err == nil {
		t.Fatal("want error")
	}
}
