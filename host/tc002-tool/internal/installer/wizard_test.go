package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"tc002-tool/internal/installer/packages"
	"tc002-tool/internal/runlog"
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
	p := &scripted{answers: []any{"awtrix", "yes", "no", "usb", "keep", "yes"}, texts: []string{"HomeNet", "short", "correct horse"}}
	sel, prev, err := RunGuided(context.Background(), p, withStockChip(DefaultGuidedSelection()), newFake(), time.Now)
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
	p := &scripted{answers: []any{"awtrix", "no", "no", "usb", "keep", "yes"}}
	base := DefaultGuidedSelection()
	base.MCUStatus = stockChip()
	sel, prev, err := RunGuided(context.Background(), p, base, newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	want := []QuestionID{QuestionUSBApps, QuestionWifi, QuestionMCUUpdate, QuestionToolbox, QuestionRootfs, QuestionConfirm}
	if got := ids(p.asked); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("asked %v", got)
	}
	if !sel.HasUSBApp(USBAppAwtrix) || len(sel.USBApps) != 1 || sel.USBDefault != USBDefaultAwtrix || sel.MCUUpdate ||
		prev == nil || len(prev.Packages) != 2 {
		t.Fatalf("sel=%+v prev=%+v", sel, prev)
	}
	if p.asked[0].Default != "none" || p.asked[3].Default != "usb" {
		t.Fatal("fresh guided defaults must keep the drive's apps and preselect USB nshbox")
	}
	if p.asked[2].Default != "no" {
		t.Fatal("MCU update must default to no")
	}
	if labels := optionLabels(p.asked[0]); labels != "AWTRIX NG (latest stable)|Atomicstack v0.3.8|Both|None" {
		t.Fatalf("app options %s", labels)
	}
	for _, o := range p.asked[0].Options {
		if o.Disabled {
			t.Fatalf("USB app option %q must not be gated", o.Value)
		}
	}
}

func optionLabels(q Question) string {
	var l []string
	for _, o := range q.Options {
		l = append(l, o.Label)
	}
	return strings.Join(l, "|")
}

func TestGuidedBothAsksDefaultAndTimezone(t *testing.T) {
	// Both, default Atomicstack, time zone (empty keeps the detected one),
	// Wi-Fi no, MCU no, toolbox neither, confirm.
	p := &scripted{answers: []any{"both", "atomicstack", "no", "no", "neither", "keep", "yes"}, texts: []string{""}}
	sel, prev, err := RunGuidedWith(context.Background(), p, withStockChip(DefaultGuidedSelection()), newFake(), time.Now,
		GuidedOptions{Timezone: "Australia/Sydney"})
	if err != nil {
		t.Fatal(err)
	}
	want := []QuestionID{QuestionUSBApps, QuestionUSBDefault, QuestionWifi, QuestionMCUUpdate, QuestionToolbox, QuestionRootfs, QuestionConfirm}
	if got := ids(p.asked); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("asked %v", got)
	}
	if q := p.asked[1]; q.Default != "awtrix" || !strings.Contains(q.Help, ":8088") {
		t.Fatalf("default question %+v", q)
	}
	if fmt.Sprint(sel.USBApps) != "[awtrix atomicstack]" || sel.USBDefault != USBDefaultAtomic ||
		sel.AtomicstackTimezone != "Australia/Sydney" || sel.AtomicstackNTP != DefaultAtomicstackNTP {
		t.Fatalf("sel %+v", sel)
	}
	if len(prev.Packages) != 2 || !strings.HasPrefix(prev.USBBoot, "Atomicstack v0.3.8") || !strings.Contains(prev.USBBoot, ":8088") {
		t.Fatalf("preview %+v", prev)
	}
}

func TestGuidedAtomicstackOnly(t *testing.T) {
	// An invalid zone is asked again; then Wi-Fi no, toolbox usb, confirm.
	p := &scripted{answers: []any{"atomicstack", "no", "usb", "keep", "yes"}, texts: []string{"not a zone!", "Europe/Berlin"}}
	tp := &textRecorder{scripted: p}
	sel, prev, err := RunGuidedWith(context.Background(), tp, DefaultGuidedSelection(), newFake(), time.Now,
		GuidedOptions{Timezone: "Australia/Sydney"})
	if err != nil {
		t.Fatal(err)
	}
	want := []QuestionID{QuestionUSBApps, QuestionWifi, QuestionToolbox, QuestionRootfs, QuestionConfirm}
	if got := ids(p.asked); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("asked %v (MCU and default questions must be skipped)", got)
	}
	if len(tp.texts) != 2 || tp.texts[0].Default != "Australia/Sydney" || tp.texts[0].Error != "" || tp.texts[1].Error == "" ||
		tp.texts[0].Secret {
		t.Fatalf("time zone questions %+v", tp.texts)
	}
	if fmt.Sprint(sel.USBApps) != "[atomicstack]" || sel.USBDefault != USBDefaultAtomic || sel.AtomicstackTimezone != "Europe/Berlin" {
		t.Fatalf("sel %+v", sel)
	}
	if prev.Packages[0].Repo != packages.AtomicstackPinned.Repo {
		t.Fatalf("packages %+v", prev.Packages)
	}
}

// textRecorder records text questions on top of a scripted prompter.
type textRecorder struct {
	*scripted
	texts []TextQuestion
}

func (r *textRecorder) AskText(ctx context.Context, q TextQuestion) (Secret, error) {
	r.texts = append(r.texts, q)
	return r.scripted.AskText(ctx, q)
}

func TestGuidedSkipsMCUAndWifiForNone(t *testing.T) {
	p := &scripted{answers: []any{"none", "neither", "keep", "yes"}}
	sel, prev, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range p.asked {
		if q.ID == QuestionMCUUpdate || q.ID == QuestionWifi || q.ID == QuestionUSBDefault {
			t.Fatalf("%s asked without a USB app", q.ID)
		}
	}
	if sel.Toolbox != ToolboxNeither || len(sel.USBApps) != 0 || sel.USBDefault != USBDefaultKeep {
		t.Fatalf("sel %+v", sel)
	}
	if prev.USBBoot != "No change to the USB apps (the drive keeps its current app)" {
		t.Fatalf("usb boot %q", prev.USBBoot)
	}
}

func TestGuidedBackClearsMCUWhenAppChanges(t *testing.T) {
	// awtrix -> wifi no -> MCU yes -> toolbox: back, back(MCU), back(wifi) -> none -> toolbox -> confirm
	// MCU confirm is answered yes too; going back over it and the MCU question must clear both.
	p := &scripted{answers: []any{"awtrix", "no", "yes", "yes", ErrGuidedBack, ErrGuidedBack, ErrGuidedBack, ErrGuidedBack, "none", "usb", "keep", "yes"}}
	base := DefaultGuidedSelection()
	base.MCUStatus = stockChip()
	sel, _, err := RunGuided(context.Background(), p, base, newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if sel.MCUUpdate || sel.MCUClock != "" || len(sel.USBApps) != 0 {
		t.Fatalf("MCU consent must not survive switching away from AWTRIX: %+v", sel)
	}
}

func TestGuidedBackFromTimezoneReturnsToApps(t *testing.T) {
	p := &scripted{answers: []any{"atomicstack", "awtrix", "no", "no", "neither", "keep", "yes"}}
	tp := &backOnce{scripted: p}
	sel, _, err := RunGuided(context.Background(), tp, withStockChip(DefaultGuidedSelection()), newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sel.USBApps) != "[awtrix]" || sel.AtomicstackTimezone != "" || sel.AtomicstackNTP != "" {
		t.Fatalf("Atomicstack settings must not survive switching to AWTRIX: %+v", sel)
	}
}

// backOnce answers the first text question with ErrGuidedBack.
type backOnce struct {
	*scripted
	done bool
}

func (b *backOnce) AskText(ctx context.Context, q TextQuestion) (Secret, error) {
	if !b.done {
		b.done = true
		return Secret{}, ErrGuidedBack
	}
	return b.scripted.AskText(ctx, q)
}

func TestGuidedToolboxOffersOnlyUSBAndPointsToTheClock(t *testing.T) {
	p := &scripted{answers: []any{"none", string(ToolboxStock)}}
	_, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("want ErrInvalidAnswer, got %v", err)
	}
	q := p.asked[1]
	if q.ID != QuestionToolbox || optionValues(q) != "usb|neither" {
		t.Fatalf("toolbox question %+v", q)
	}
	if !strings.Contains(q.Help, "Software on the clock") || !strings.Contains(q.Help, "tc002-tool toolbox install") {
		t.Fatalf("help %q", q.Help)
	}
	if runlog.Classify(err) != runlog.ReasonInvalidSelection {
		t.Fatalf("classify %v", runlog.Classify(err))
	}
	for _, id := range ids(p.asked) {
		if id == "internalApp" {
			t.Fatal("USB setup must not ask about the internal app")
		}
	}
}

func optionValues(q Question) string {
	var v []string
	for _, o := range q.Options {
		v = append(v, o.Value)
	}
	return strings.Join(v, "|")
}

func TestGuidedCancelAtConfirm(t *testing.T) {
	p := &scripted{answers: []any{"none", "usb", "keep", "no"}}
	_, prev, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if !errors.Is(err, ErrGuidedCancelled) || prev != nil {
		t.Fatalf("want cancel, got %v", err)
	}
	if runlog.Classify(err) != runlog.ReasonCancelled {
		t.Fatal("cancel must classify as cancelled")
	}
}

func TestGuidedUpdateKeepsCurrentSelection(t *testing.T) {
	cur := Selection{USBApps: []USBAppChoice{USBAppAwtrix}, InternalApp: InternalAppStock, Toolbox: ToolboxNeither}
	p := &scripted{answers: []any{"awtrix", "no", "no", "neither", "keep", "yes"}}
	if _, _, err := RunGuided(context.Background(), p, withStockChip(cur), newFake(), time.Now); err != nil {
		t.Fatal(err)
	}
	if p.asked[0].Default != "awtrix" || p.asked[3].Default != "neither" {
		t.Fatal("update must default to the current selection")
	}
}

// A previous selection that placed software on internal storage starts from
// the nearest USB choice instead of failing.
func TestGuidedMapsInternalStorageSelections(t *testing.T) {
	for from, want := range map[ToolboxTarget]string{ToolboxBoth: "usb", ToolboxStock: "neither"} {
		cur := Selection{InternalApp: InternalAppAtomic, Experimental: true, Toolbox: from}
		p := &scripted{answers: []any{"none", want, "keep", "yes"}}
		sel, _, err := RunGuided(context.Background(), p, cur, newFake(), time.Now)
		if err != nil {
			t.Fatalf("%s: %v", from, err)
		}
		if p.asked[1].ID != QuestionToolbox || p.asked[1].Default != want || sel.Toolbox != ToolboxTarget(want) || sel.InternalApp != InternalAppStock {
			t.Fatalf("%s: default %q, sel %+v", from, p.asked[1].Default, sel)
		}
	}
}

func TestGuidedResolveFailureClassified(t *testing.T) {
	r := newFake()
	r.fail = errors.New("boom")
	p := &scripted{answers: []any{"awtrix", "no", "no", "usb"}}
	_, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), r, time.Now)
	if err == nil {
		t.Fatal("want error")
	}
}

func TestGuidedNoneAsksWhichInstalledAppStarts(t *testing.T) {
	base := DefaultGuidedSelection()
	base.InstalledUSBApps = []USBAppChoice{USBAppAwtrix, USBAppAtomic}
	p := &scripted{answers: []any{"none", "atomicstack", "neither", "keep", "yes"}}
	sel, prev, err := RunGuided(context.Background(), p, base, newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if sel.USBDefault != USBDefaultAtomic || len(sel.USBApps) != 0 {
		t.Fatalf("sel %+v", sel)
	}
	if !strings.HasPrefix(prev.USBBoot, "Atomicstack (already on the drive)") {
		t.Fatalf("usb boot %q", prev.USBBoot)
	}
	if q := p.asked[1]; q.ID != QuestionUSBDefault || len(q.Options) != 3 || q.Default != string(USBDefaultKeep) {
		t.Fatalf("default question %+v", q)
	}
}

// withStockChip reports a stock, updatable microphone chip, so the MCU
// question is asked.
func withStockChip(s Selection) Selection {
	s.MCUStatus = stockChip()
	return s
}

func TestGuidedRootfsQuestionDefaultsToKeepAndFollowsToolbox(t *testing.T) {
	p := &scripted{answers: []any{"none", "usb", "persistent", "yes"}}
	sel, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	got := ids(p.asked)
	if n := len(got); n < 3 || got[n-3] != QuestionToolbox || got[n-2] != QuestionRootfs || got[n-1] != QuestionConfirm {
		t.Fatalf("order = %v", got)
	}
	q := GuidedQuestion(QuestionRootfs, DefaultGuidedSelection().Normalize())
	if q.Default != RootfsKeep || len(q.Options) != 3 || q.Options[0].Value != RootfsKeep ||
		q.Options[1].Value != RootfsClean || q.Options[2].Value != RootfsPersistent {
		t.Fatalf("question = %+v", q)
	}
	if sel.Rootfs != RootfsPersistent {
		t.Fatalf("rootfs = %q", sel.Rootfs)
	}
	if (Selection{Rootfs: "overlay"}).Normalize().Validate() == nil {
		t.Fatal("invalid rootfs accepted")
	}
}
