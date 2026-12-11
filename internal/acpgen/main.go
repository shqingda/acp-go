// Command acpgen generates the Go types of package acp from the pinned ACP
// schema in the schema directory.
//
// Usage, from package acp (go generate runs it this way):
//
//	go run ../internal/acpgen -schema ../schema -out .
//
// Before generating, acpgen checks every schema file against the sha256 in
// schema/lock.json and refuses to run on a mismatch, so the generated code
// always matches a known upstream release.
//
// To move to another release, fetch it (this rewrites the schema files and
// the lock), then generate:
//
//	go run ./internal/acpgen -schema schema -fetch schema-v2.0.0-beta.7
//	go generate ./...
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const upstreamRepo = "agentclientprotocol/agent-client-protocol"

// schemaFiles are the release assets the generator uses.
var schemaFiles = []string{"meta.json", "schema.json"}

type lockFile struct {
	Repository string               `json:"repository"`
	Tag        string               `json:"tag"`
	Files      map[string]lockEntry `json:"files"`
}

type lockEntry struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

func main() {
	schemaDir := flag.String("schema", "schema", "directory holding schema.json, meta.json and lock.json")
	outDir := flag.String("out", "acp", "directory to write the generated files to")
	fetch := flag.String("fetch", "", "download this release tag into the schema directory and update the lock, instead of generating")
	flag.Parse()

	var err error
	if *fetch != "" {
		err = fetchRelease(*schemaDir, *fetch)
	} else {
		var files map[string][]byte
		files, err = Generate(*schemaDir)
		if err == nil {
			err = writeFiles(*outDir, files)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "acpgen:", err)
		os.Exit(1)
	}
}

// Generate verifies the schema directory against its lock and returns the
// generated files by name.
func Generate(schemaDir string) (map[string][]byte, error) {
	lock, err := verifyLock(schemaDir)
	if err != nil {
		return nil, err
	}
	load := func(name string) (any, error) {
		data, err := os.ReadFile(filepath.Join(schemaDir, name))
		if err != nil {
			return nil, err
		}
		v, err := parseOrdered(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return v, nil
	}
	schema, err := load("schema.json")
	if err != nil {
		return nil, err
	}
	meta, err := load("meta.json")
	if err != nil {
		return nil, err
	}
	g, err := newGenerator(schema, meta, strings.TrimPrefix(lock.Tag, "schema-v"))
	if err != nil {
		return nil, err
	}
	return g.generate()
}

func readLock(schemaDir string) (*lockFile, error) {
	data, err := os.ReadFile(filepath.Join(schemaDir, "lock.json"))
	if err != nil {
		return nil, err
	}
	var lock lockFile
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("lock.json: %w", err)
	}
	return &lock, nil
}

func verifyLock(schemaDir string) (*lockFile, error) {
	lock, err := readLock(schemaDir)
	if err != nil {
		return nil, err
	}
	for _, name := range schemaFiles {
		entry, ok := lock.Files[name]
		if !ok {
			return nil, fmt.Errorf("lock.json has no entry for %s", name)
		}
		data, err := os.ReadFile(filepath.Join(schemaDir, name))
		if err != nil {
			return nil, err
		}
		if got := sha256Hex(data); got != entry.SHA256 {
			return nil, fmt.Errorf("%s: sha256 is %s, but lock.json pins %s (%s)", name, got, entry.SHA256, lock.Tag)
		}
	}
	return lock, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeFiles(dir string, files map[string][]byte) error {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), files[n], 0o644); err != nil {
			return err
		}
	}
	return nil
}

func fetchRelease(schemaDir, tag string) error {
	client := &http.Client{Timeout: time.Minute}
	lock := &lockFile{Repository: upstreamRepo, Tag: tag, Files: map[string]lockEntry{}}
	contents := map[string][]byte{}
	for _, name := range schemaFiles {
		url := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", upstreamRepo, tag, name)
		resp, err := client.Get(url)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %s: %s", url, resp.Status)
		}
		if !json.Valid(data) {
			return errors.New(name + " is not valid JSON")
		}
		contents[name] = data
		lock.Files[name] = lockEntry{URL: url, SHA256: sha256Hex(data)}
	}
	for name, data := range contents {
		if err := os.WriteFile(filepath.Join(schemaDir, name), data, 0o644); err != nil {
			return err
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(lock); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(schemaDir, "lock.json"), buf.Bytes(), 0o644)
}
