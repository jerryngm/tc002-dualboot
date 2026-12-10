package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"tc002-tool/internal/diskwriter"
	"tc002-tool/internal/gui"
)

var toolVersion = "dev"

func main() {
	// Hidden subcommand: the elevated drive writer the app starts itself.
	if len(os.Args) > 1 && os.Args[1] == diskwriter.HelperCommand {
		os.Exit(diskwriter.HelperMain(os.Args[2:]))
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	port := flag.Int("port", 0, "Local HTTP port (zero chooses a free port)")
	noBrowser := flag.Bool("no-browser", false, "Print the local launch link without opening a window")
	flag.Parse()
	s, err := gui.NewServer(*port, toolVersion)
	if err != nil {
		return err
	}
	url := s.URL()
	if *noBrowser {
		fmt.Println(url)
	} else {
		win, err := gui.OpenWindow(url)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\nOpen this local launch link: %s\n", err, url)
		} else {
			defer win.Close()
			if win.Done != nil {
				s.WatchWindow(win.Done)
			}
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return s.Run(ctx)
}
