package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
	"github.com/awtrix-weather/tc002-tool/internal/runlog"
	"github.com/awtrix-weather/tc002-tool/internal/setupflow"
	"github.com/awtrix-weather/tc002-tool/internal/switcher"
)

func init() {
	Register("setup.volumes", listSetupVolumes)
	Register("setup.run", runGuidedSetup)
	Register("setup.log", saveSetupLog)
}

type setupVolume struct {
	Path    string `json:"path"`
	Problem string `json:"problem,omitempty"`
}

func checkSetupVolume(path string) error {
	if err := switcher.PreflightVolume(path, false); err != nil {
		return fmt.Errorf("TC002BOOT verification failed: %w", err)
	}
	return installer.DetectProvisioningSupport(path)
}
func listSetupVolumes(ctx context.Context, _ *Session, _ json.RawMessage) (any, error) {
	roots, err := volumeCandidates(ctx)
	if err != nil {
		return nil, err
	}
	out := []setupVolume{}
	for _, root := range roots {
		v := setupVolume{Path: root}
		if err := checkSetupVolume(root); err != nil {
			v.Problem = err.Error()
		}
		out = append(out, v)
	}
	return out, nil
}

type setupRequest struct {
	Volume       string
	Experimental bool
	WebUpdate    string
}

func runGuidedSetup(ctx context.Context, s *Session, raw json.RawMessage) (any, error) {
	var req setupRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	rec := runlog.New(runlog.Options{ToolVersion: s.version})
	s.mu.Lock()
	s.setupLog = rec
	s.mu.Unlock()
	roots, err := volumeCandidates(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(roots, req.Volume) {
		return nil, errors.New("choose a currently mounted TC002BOOT drive")
	}
	deps := setupflow.Deps{Resolver: installer.GitHubResolver{}, VerifyVolume: checkSetupVolume, ToolVersion: s.version, HostTimezone: installer.HostTimezone, HomeDir: os.UserHomeDir}
	return setupOnVolume(ctx, s, rec, req, deps)
}
func setupOnVolume(ctx context.Context, s *Session, rec *runlog.Recorder, req setupRequest, deps setupflow.Deps) (any, error) {
	end := rec.Step("setup", "usb", "preflight")
	err := deps.VerifyVolume(req.Volume)
	end(err)
	if err != nil {
		return nil, fmt.Errorf("Write the current USB image: %w", err)
	}
	if req.WebUpdate != "" && req.WebUpdate != installer.AwtrixWebUpdateOff && (req.WebUpdate != installer.AwtrixWebUpdateOn || !req.Experimental) {
		return nil, errors.New("invalid experimental update selection")
	}
	base := installer.Selection{Experimental: req.Experimental, AwtrixWebUpdate: req.WebUpdate}
	base.InstalledUSBApps, err = installer.ReadInstalledUSBApps(req.Volume)
	if err != nil {
		return nil, err
	}
	base.MCUStatus, err = installer.ReadMCUStatus(req.Volume)
	if err != nil {
		return nil, err
	}
	var keys []installer.SSHPublicKey
	if home, err := deps.HomeDir(); err == nil {
		keys, _ = installer.FindSSHPublicKeys(home)
	}
	drive, err := installer.PrepareDriveSSHKey(req.Volume)
	if err == nil {
		keys = append(keys, drive.Public)
	}
	prompter := &setupPrompter{Session: s, keys: keys, experimental: req.Experimental}
	defer prompter.clear()
	sel, p, err := deps.Guided(ctx, rec, prompter, base, keys, "")
	if err != nil {
		return nil, err
	}
	defer sel.WifiPassword.Zero()
	setupflow.RecordSelection(rec, p)
	stageMessage := "Write the reviewed packages and provisioning request to " + req.Volume + "?"
	if drive != nil && sel.SSHKey == drive.Public.Line {
		stageMessage += " The clock-only SSH key is saved before package downloads and can remain on this drive if you cancel."
	}
	yes, err := s.Confirm(installer.ConfirmRequest{Kind: "stage_usb", Title: "Write to drive", Message: stageMessage})
	if err != nil {
		return nil, err
	}
	if !yes {
		return nil, installer.ErrConfirmationDeclined
	}
	if err := deps.Stage(ctx, rec, req.Volume, p, drive, func(step, msg string, current, total int64) {
		s.Progress(installer.ProgressEvent{Step: step, Message: msg, Current: current, Total: total})
	}); err != nil {
		return nil, err
	}
	text := setupflow.StageNextSteps(sel)
	if p.SSHKey != nil {
		text = append(text, deps.SSHNextSteps(p.SSHKey, setupflow.IdentityFor(keys, sel.SSHKey))...)
	}
	if len(text) == 0 {
		text = []string{"Eject the drive, plug it into the clock and boot from USB."}
	}
	return text, nil
}

type setupPrompter struct {
	*Session
	keys         []installer.SSHPublicKey
	passwords    []installer.Secret
	experimental bool
}

func (p *setupPrompter) clear() {
	for i := range p.passwords {
		p.passwords[i].Zero()
	}
}
func (p *setupPrompter) AskText(ctx context.Context, q installer.TextQuestion) (installer.Secret, error) {
	value, err := p.Session.AskText(ctx, q)
	if q.Secret {
		p.passwords = append(p.passwords, value)
	}
	return value, err
}
func (p *setupPrompter) Ask(ctx context.Context, q installer.Question) (string, error) {
	if !p.experimental && (q.ID == installer.QuestionInternalApp || q.ID == installer.QuestionToolbox) {
		q.Options = slices.DeleteFunc(q.Options, func(o installer.Option) bool { return o.Disabled })
	}
	for i, option := range q.Options {
		if q.ID == installer.QuestionToolbox && (option.Value == string(installer.ToolboxStock) || option.Value == string(installer.ToolboxBoth)) || q.ID == installer.QuestionInternalApp && option.Value == string(installer.InternalAppAtomic) {
			q.Options[i].Disabled = true
			q.Options[i].Reason = "USB setup can only stage packages on the USB drive."
		}
	}
	if q.ID == installer.QuestionSSHKey {
		for i, k := range p.keys {
			q.Options[i].Label = k.TypeLabel()
			q.Options[i].Description = k.Fingerprint
			if k.ClockOnly {
				q.Options[i].Label = "Use a clock-only key on the drive"
				q.Options[i].Description += ". " + installer.DriveKeyWarning
			}
		}
	}
	return p.Session.Ask(ctx, q)
}
func saveSetupLog(_ context.Context, s *Session, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	rec := s.setupLog
	s.mu.Unlock()
	if rec == nil {
		return nil, errors.New("no setup log available")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, ".tc002", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "setup-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".jsonl")
	return path, rec.SaveAs(path)
}
