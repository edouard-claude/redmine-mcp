package main

import (
	"fmt"
	"os"

	"github.com/edouard-claude/redmine-mcp/internal/cli"
	"github.com/edouard-claude/redmine-mcp/internal/redmine"
	"github.com/edouard-claude/redmine-mcp/internal/tools"
	"github.com/mark3labs/mcp-go/server"
)

var version = "2.0.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

// run dispatches between MCP stdio mode (default, or explicit "mcp"/"serve")
// and CLI mode (any other subcommand). Returns the process exit code.
func run(args []string) int {
	client, err := redmine.NewClient()
	if err != nil {
		fmt.Fprintf(os.Stderr, "redmine client: %v\n", err)
		return 1
	}

	if len(args) == 0 || args[0] == "mcp" || args[0] == "serve" {
		return runMCP(client)
	}
	return cli.Run(args, client)
}

func runMCP(client *redmine.Client) int {
	s := server.NewMCPServer(
		"redmine-mcp",
		version,
		server.WithElicitation(),
		server.WithInstructions(`Redmine access via REST API. Query and manage issues, comments, attachments, and projects.

When reading an issue with get_issue, if the issue contains a substantial description or requirements that imply implementation work, suggest entering plan mode to design the approach before coding.

Write tools ask for native elicitation or return a pending draft when unsupported. Show every draft and wait for explicit user approval in a subsequent message before confirm_pending. A token alone is not approval. Use confirmation_mode=draft explicitly for clients that cannot display elicitation. Decline/cancel may come from client policy, not the human: report it and do not retry or switch modes without new instructions. diagnose_confirmation reports capabilities and optionally probes elicitation without writing.`),
	)

	tools.RegisterAll(s, client)

	if err := server.ServeStdio(s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
