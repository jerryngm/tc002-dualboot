package gui

import (
	"context"
	"encoding/json"

	"tc002-tool/internal/installer"
)

// Software on the clock: the nshbox command-line tools on the clock's
// internal /data, installed over Wi-Fi from stock firmware. Internal
// Atomicstack stays on the res screen (api_res.go).
func init() {
	Register("device.toolboxStatus", deviceToolboxStatus)
	Register("device.toolboxInstall", deviceToolboxInstall)
	Register("device.toolboxRemove", deviceToolboxRemove)
}

// toolboxOptions selects the nshbox release source; tests replace it.
var toolboxOptions = func() installer.ToolboxOptions { return installer.ToolboxOptions{} }

// toolboxProgress forwards progress and marks the write critical from the
// engine's warning on: from there the step must not be interrupted. The
// clock-software screen hides Cancel at the same event.
func toolboxProgress(s *Session) installer.ProgressCallback {
	return func(e installer.ProgressEvent) {
		if e.Step == "toolbox" && e.Level == installer.LevelWarning {
			s.setCritical(true, "")
		}
		s.Progress(e)
	}
}

func deviceToolboxStatus(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req addrRequest
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	st, err := newInstaller(s, addr).ToolboxStatus(ctx, toolboxOptions())
	if err != nil {
		return nil, explain(err)
	}
	return st, nil
}

func deviceToolboxInstall(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	return toolboxChange(ctx, s, args, installer.ConfirmRequest{
		Kind: ConfirmToolboxInstall, Title: "Install the command-line tools",
		Message: "Install nshbox at " + installer.StockToolboxPath + " on the clock at ",
	}, func(in *installer.Installer, opts installer.ToolboxOptions) (*installer.ToolboxResult, error) {
		return in.InstallToolbox(ctx, opts)
	})
}

func deviceToolboxRemove(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	return toolboxChange(ctx, s, args, installer.ConfirmRequest{
		Kind: ConfirmToolboxRemove, Title: "Remove the command-line tools",
		Message: "Remove nshbox from " + installer.StockToolboxPath + " on the clock at ",
	}, func(in *installer.Installer, opts installer.ToolboxOptions) (*installer.ToolboxResult, error) {
		return in.RemoveToolbox(ctx, opts)
	})
}

// toolboxChange asks for consent before any download or connection, then
// runs change with critical-step tracking. req.Message ends with "at ": the
// clock's address completes it.
func toolboxChange(ctx context.Context, s *Session, args json.RawMessage, req installer.ConfirmRequest,
	change func(*installer.Installer, installer.ToolboxOptions) (*installer.ToolboxResult, error)) (any, error) {
	var r addrRequest
	if err := decodeArgs(args, &r); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(r.Addr)
	if err != nil {
		return nil, err
	}
	req.Message += addr + "?"
	confirmed, err := s.Confirm(req)
	if err != nil {
		return nil, explain(err)
	}
	if !confirmed {
		return nil, explain(installer.ErrConfirmationDeclined)
	}
	if err := ctx.Err(); err != nil {
		return nil, explain(err)
	}
	res, err := change(newInstallerProgress(s, addr, toolboxProgress(s)), toolboxOptions())
	if err != nil {
		return nil, explain(err)
	}
	return res, nil
}
