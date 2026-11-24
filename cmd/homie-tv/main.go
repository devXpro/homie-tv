// Command homie-tv is the Homie TV plugin.
//
//	homie-tv [serve]   speak MCP over stdio to the hub (the default)
//	homie-tv discover  search the LAN for LG webOS TVs and print them
//	homie-tv version   print the version
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/devXpro/homie/pluginkit"

	"github.com/devXpro/homie-tv/internal/discovery"
	"github.com/devXpro/homie-tv/internal/store"
	"github.com/devXpro/homie-tv/internal/tools"
	"github.com/devXpro/homie-tv/provider/lgwebos"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.0.0-dev"

const usage = `usage: homie-tv [serve | discover | version]

  serve     speak MCP over stdio; the Homie hub runs this (default)
  discover  search the LAN for LG webOS TVs and print them
  version   print the version
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "homie-tv:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	if len(args) > 1 {
		return fmt.Errorf("unexpected arguments %q\n%s", args[1:], usage)
	}
	switch cmd {
	case "serve":
		dir, err := pluginkit.DataDir()
		if err != nil {
			return err
		}
		return pluginkit.Serve(ctx, tools.New(tools.Default(store.New(dir)), version))
	case "discover":
		return discover(ctx, out)
	case "version":
		_, err := fmt.Fprintln(out, version)
		return err
	case "help", "-h", "--help":
		_, err := fmt.Fprint(out, usage)
		return err
	}
	return fmt.Errorf("unknown command %q\n%s", cmd, usage)
}

// discover prints the TVs that answer, and whether each says hello on the SSAP port.
// It only reads: no pairing, no commands.
func discover(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	devs, err := discovery.Discover(ctx)
	if err != nil {
		return err
	}
	if len(devs) == 0 {
		_, err := fmt.Fprintln(out, "No LG webOS TV answered. Is the TV on and on this network?")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "HOST\tNAME\tMODEL\tMAC\tWEBOS")
	for _, d := range devs {
		webOS := "-"
		if info, err := lgwebos.New(d.Host, "", "").Hello(ctx); err == nil {
			webOS = info.Release
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", d.Host, orDash(d.Name), orDash(d.Model), orDash(d.MAC), webOS)
	}
	return w.Flush()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
