package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"tc002-tool/internal/installer"
)

// toolboxOptions selects the nshbox release source; tests replace it.
var toolboxOptions = func() installer.ToolboxOptions { return installer.ToolboxOptions{} }

// toolboxConfirm asks before a change; tests replace it.
var toolboxConfirm = promptConfirm

// toolboxInstaller builds the engine; tests replace it.
var toolboxInstaller = func(addr string) *installer.Installer { return newCLIInstaller(addr, true, true) }

// runToolbox installs, removes or reports the nshbox command-line tools on
// the clock's internal storage, from stock mode over Wi-Fi ADB.
//
//	toolbox install|remove|status --host IP [--yes] [--json]
func runToolbox(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	const use = "usage: tc002-tool toolbox install|remove|status --host <ip> [--yes] [--json]"
	if len(args) == 0 || (args[0] != "install" && args[0] != "remove" && args[0] != "status") {
		fmt.Fprintln(stderr, use)
		return 2
	}
	op := args[0]
	fs := flag.NewFlagSet("toolbox "+op, flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "TC002 IP or host:port (stock mode, ADB)")
	yes := fs.Bool("yes", false, "Skip the confirmation prompt (install, remove)")
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	target, err := resolveHost(*host, fs.Args())
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	if target == "" {
		fmt.Fprintln(stderr, "error: --host <ip> is required")
		return 2
	}
	if op != "status" && !*yes {
		req := installer.ConfirmRequest{Title: "Install nshbox on the clock",
			Message: "Writes " + installer.StockToolboxPath + " on the clock's internal /data partition (an existing nshbox file there is replaced). " +
				"No applet links are created; run applets as `nshbox <applet>`. Keep the clock on its power supply."}
		if op == "remove" {
			req = installer.ConfirmRequest{Title: "Remove nshbox from the clock",
				Message: "Deletes " + installer.StockToolboxPath + " from the clock's internal /data partition if it is the nshbox this tool installs. Links and other files are left alone."}
		}
		ok, err := toolboxConfirm(req)
		if err != nil || !ok {
			fmt.Fprintln(stderr, "Nothing was changed.")
			return 1
		}
	}

	inst := toolboxInstaller(target)
	opts := toolboxOptions()
	var out any
	switch op {
	case "status":
		st, err := inst.ToolboxStatus(ctx, opts)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		out = st
		if !*asJSON {
			switch {
			case st.Installed:
				fmt.Fprintf(stdout, "nshbox %s is installed at %s (SHA-256 %s).\n", st.Tag, st.Path, st.SHA256)
			case st.Kind == installer.ToolboxMissing:
				fmt.Fprintf(stdout, "nshbox is not installed (%s is absent).\n", st.Path)
			case st.Kind == installer.ToolboxFile:
				fmt.Fprintf(stdout, "%s is a different file (SHA-256 %s), not nshbox %s; install replaces it.\n", st.Path, st.SHA256, st.Tag)
			default:
				fmt.Fprintf(stdout, "%s is a %s; this tool leaves it alone.\n", st.Path, st.Kind)
			}
		}
	case "install", "remove":
		var res *installer.ToolboxResult
		if op == "install" {
			res, err = inst.InstallToolbox(ctx, opts)
		} else {
			res, err = inst.RemoveToolbox(ctx, opts)
		}
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		out = res
		if !*asJSON {
			switch {
			case op == "install" && res.Changed:
				fmt.Fprintf(stdout, "nshbox %s installed at %s. Run applets as `%s <applet>`.\n", res.State.Tag, res.State.Path, res.State.Path)
			case op == "install":
				fmt.Fprintf(stdout, "nshbox %s was already installed at %s.\n", res.State.Tag, res.State.Path)
			case res.Changed:
				fmt.Fprintf(stdout, "nshbox removed from %s.\n", installer.StockToolboxPath)
			default:
				fmt.Fprintln(stdout, "nshbox was not installed; nothing removed.")
			}
		}
	}
	if *asJSON {
		_ = jsonEncoder(stdout).Encode(out)
	}
	return 0
}

// runToolboxCmd is runToolbox on the process streams.
func runToolboxCmd(ctx context.Context, args []string) int {
	return runToolbox(ctx, args, os.Stdout, os.Stderr)
}
