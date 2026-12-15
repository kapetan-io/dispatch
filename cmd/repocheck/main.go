// Command repocheck fails when files the repo commits disagree with the Go code or with each other,
// or when a Go test reads a repo file that is not Go source, test data or shipped product.
package main

import (
	"context"
	"os"

	"github.com/kapetan-io/dispatch/internal/repocheck"
)

func main() {
	os.Exit(repocheck.Run(context.Background(), os.Args[1:], repocheck.Options{Stdout: os.Stdout, Stderr: os.Stderr}))
}
