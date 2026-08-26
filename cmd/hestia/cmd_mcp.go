package main

import (
	"context"
	"os"

	"github.com/shreyash-lt/Hestia/internal/mcp"
)

func init() {
	register(command{
		name:    "mcp",
		usage:   "mcp",
		summary: "stdio MCP server for Claude Code (registered by setup.sh)",
		run:     runMCP,
	})
}

// runMCP speaks JSON-RPC on stdin/stdout. Nothing else may ever be written to
// stdout here — a stray print would corrupt the protocol stream — so all
// diagnostics go to stderr.
func runMCP(ctx context.Context, args []string) error {
	return mcp.Serve(ctx, os.Stdin, os.Stdout)
}
