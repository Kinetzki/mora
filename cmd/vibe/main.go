// Command vibe coordinates AI coding agents across a team. See docs/flow.md.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"vibe-team/internal/cli"
)

func main() {
	env, err := cli.OSEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "vibe:", err)
		os.Exit(cli.ExitError)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli.Main(ctx, env, os.Args[1:])
	stop()
	os.Exit(code)
}
