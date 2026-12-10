package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("promptcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)

	repoDir := fs.String("repo", ".", "path to git repository")
	baseRef := fs.String("base", "origin/main", "git ref for PR base")
	headRef := fs.String("head", "HEAD", "git ref for PR head")
	bodyFile := fs.String("body-file", "", "file containing the PR body (- for stdin)")
	bodyEnv := fs.String("body-env", "", "environment variable containing the PR body")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	body, err := readBody(*bodyFile, *bodyEnv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "prompt-eval-check: %v\n", err)

		return 2
	}

	res, err := checkRepo(ctx, *repoDir, *baseRef, *headRef, body)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "prompt-eval-check: %v\n", err)

		return 2
	}

	if !res.OK {
		_, _ = fmt.Fprintf(stderr, "prompt-eval-check: FAIL: %s\n", res.Message)

		return 1
	}

	_, _ = fmt.Fprintf(stdout, "prompt-eval-check: OK: %s\n", res.Message)

	return 0
}

func readBody(filePath, envName string) (string, error) {
	if envName != "" {
		return os.Getenv(envName), nil
	}

	if filePath == "" {
		return "", nil
	}

	if filePath == "-" {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("reading PR body from stdin: %w", err)
		}

		return string(raw), nil
	}

	// #nosec G304 -- filePath is an explicit CLI flag
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("reading PR body file: %w", err)
	}

	return string(raw), nil
}
