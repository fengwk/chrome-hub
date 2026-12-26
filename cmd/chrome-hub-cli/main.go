package main

import (
	"context"
	"os"

	"github.com/fengwk/chrome-hub/internal/hubcli"
)

func main() {
	code := hubcli.Run(context.Background(), os.Args[1:], hubcli.Options{
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		LookupEnv: os.Getenv,
	})
	os.Exit(code)
}
