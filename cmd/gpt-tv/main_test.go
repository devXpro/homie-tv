package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRunArgs(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), []string{"version"}, &out); err != nil || strings.TrimSpace(out.String()) != version {
		t.Errorf("version: %q, %v", out.String(), err)
	}
	for _, args := range [][]string{{"nope"}, {"serve", "extra"}} {
		if err := run(t.Context(), args, &out); err == nil {
			t.Errorf("run(%q) returned no error", args)
		}
	}
}

// TestServeOverStdio builds the binary and talks to it the way the hub does: over
// stdio, in a fresh data dir.
func TestServeOverStdio(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "gpt-tv")
	build := exec.Command("go", "build", "-o", bin, ".") //nolint:gosec // test-built binary in a temp dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	data := t.TempDir()
	cmd := exec.Command(bin, "serve") //nolint:gosec // the binary built above
	cmd.Env = append(os.Environ(), "GPT_HOME_DATA_DIR="+data, "GPT_HOME_LOG_LEVEL=error")
	cmd.Stderr = os.Stderr

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "hub", Version: "0"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if name := cs.InitializeResult().ServerInfo.Name; name != "gpt-tv" {
		t.Errorf("serverInfo.name = %q", name)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "tv_list", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Errorf("tv_list failed: %+v", res.Content)
	}
	if _, err := os.Stat(data); err != nil {
		t.Error(err)
	}
}
