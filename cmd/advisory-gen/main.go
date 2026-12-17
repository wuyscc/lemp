package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const defaultOutPath = "advisories.json"

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if err := run(ctx, os.Args[1:], DefaultConfig(), os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "advisory-gen: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, cfg Config, stderr io.Writer) error {
	fs := flag.NewFlagSet("advisory-gen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outPath := fs.String("out", defaultOutPath, "output path for generated advisories JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *outPath == "" {
		return fmt.Errorf("-out must not be empty")
	}

	feed, err := Generate(ctx, cfg)
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(feed, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling feed JSON: %w", err)
	}
	data = append(data, '\n')

	if err := writeFileAtomic(*outPath, data, 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", *outPath, err)
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}

	tmp, err := os.CreateTemp(dir, ".advisories-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
