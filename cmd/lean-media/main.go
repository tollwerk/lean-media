// Command lean-media analyzes and optimizes images, vector graphics, video
// and audio; see docs/spec.md.
package main

import (
	"context"
	"os"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/cli"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/tools"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func main() {
	app := &cli.App{Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv, Serve: cli.ListenAndServe, Version: version, Tools: tools.All}
	os.Exit(app.Run(context.Background(), os.Args[1:]))
}
