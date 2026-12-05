package installer

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/runlog"
)

type scripted struct {
	answers []any // string answer or error
	texts   []string
	asked   []Question
}

func (s *scripted) AskText(context.Context, TextQuestion) (Secret, error) {
	if len(s.texts) == 0 {
		return Secret{}, errors.New("text script exhausted")
	}
	a := s.texts[0]
	s.texts = s.texts[1:]
	return NewSecret([]byte(a)), nil
}

func TestGuidedWifiAsksNameThenPasswordAndKeepsItOutOfJSON(t *testing.T) {
	// The first password is too short and is asked for again.
	p := &scripted{answers: []any{"awtrix", "yes", "no", "stock", "usb", "yes"}, texts: []string{"HomeNet", "short", "correct horse"}}
	sel, prev, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if sel.WifiSSID != "HomeNet" || string(sel.WifiPassword.Bytes()) != "correct horse" || !sel.WifiReplace {
		t.Fatalf("sel %+v", sel)
	}
	raw, _ := json.Marshal(prev)
	if strings.Contains(string(raw), "correct horse") || !strings.Contains(string(raw), "password not shown") {
		t.Fatalf("preview leaks or lacks the Wi-Fi line: %s", raw)
	}
	if p.asked[1].ID != QuestionWifi || p.asked[1].Default != "no" {
		t.Fatalf("wifi question %+v", p.asked[1])
	}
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
	p := &scripted{answers: []any{"awtrix", "no", "no", "stock", "usb", "yes"}}
	sel, prev, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	want := []QuestionID{QuestionUSBApp, QuestionWifi, QuestionMCUUpdate, QuestionInternalApp, QuestionToolbox, QuestionConfirm}
	if got := ids(p.asked); len(got) != len(want) {
		t.Fatalf("asked %v", got)
	}
	if sel.USBApp != USBAppAwtrix || sel.MCUUpdate || prev == nil || len(prev.Packages) != 2 {
		t.Fatalf("sel=%+v prev=%+v", sel, prev)
	}
	if p.asked[0].Default != "stock" || p.asked[4].Default != "usb" {
		t.Fatal("fresh guided defaults must keep the UI and preselect USB nshbox")
	}
	if p.asked[2].Default != "no" {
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
	p := &scripted{answers: []any{"awtrix", "no", "yes", ErrGuidedBack, ErrGuidedBack, ErrGuidedBack, "stock", "stock", "usb", "yes"}}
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
	p := &scripted{answers: []any{"awtrix", "no", "no", "stock", "both", "yes"}}
	if _, _, err := RunGuided(context.Background(), p, cur, newFake(), time.Now); err != nil {
		t.Fatal(err)
	}
	if p.asked[0].Default != "awtrix" || p.asked[4].Default != "both" {
		t.Fatal("update must default to the current selection")
	}
}

func TestGuidedResolveFailureClassified(t *testing.T) {
	r := newFake()
	r.fail = errors.New("boom")
	p := &scripted{answers: []any{"awtrix", "no", "no", "stock", "usb"}}
	_, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), r, time.Now)
	if err == nil {
		t.Fatal("want error")
	}
}
