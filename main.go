package main

import (
	"context"
	"fmt"
	"os"
)

var version = "dev"

func main() {
	app := newApp(os.Stdout, os.Stderr)
	if err := app.run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "gh-media: %v\n", err)
		os.Exit(1)
	}
}
