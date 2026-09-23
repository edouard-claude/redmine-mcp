package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

type pendingWrite struct {
	owner   string
	expires time.Time
	execute func() (*mcp.CallToolResult, error)
}

type writeGate struct {
	mu      sync.Mutex
	pending map[string]pendingWrite
	now     func() time.Time
}

func newWriteGate() *writeGate {
	return &writeGate{pending: make(map[string]pendingWrite), now: time.Now}
}

func withConfirmationMode() mcp.ToolOption {
	return mcp.WithString("confirmation_mode", mcp.Enum("auto", "draft"), mcp.Description("Default auto: native elicitation, or a draft if unsupported. Use draft explicitly when the client cannot display elicitation. Show the draft and wait for a new user approval before confirm_pending; never switch modes automatically after decline/cancel."))
}

func sessionOwner(ctx context.Context) string {
	if sess := server.ClientSessionFromContext(ctx); sess != nil {
		return sess.SessionID()
	}
	return ""
}

func (g *writeGate) run(ctx context.Context, s *server.MCPServer, req mcp.CallToolRequest, title, why string, fields []string, execute func() (*mcp.CallToolResult, error)) (*mcp.CallToolResult, error) {
	mode := req.GetString("confirmation_mode", "auto")
	if mode != "auto" && mode != "draft" {
		return mcp.NewToolResultError("confirmation_mode must be auto or draft"), nil
	}
	if mode == "auto" && (autoWriteEnabled() || clientSupportsElicitation(ctx)) {
		if abort := confirmWrite(ctx, s, title, why, fields); abort != nil {
			return abort, nil
		}
		return execute()
	}
	owner := sessionOwner(ctx)
	if owner == "" {
		return mcp.NewToolResultError("cannot create a draft without an active session"), nil
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return mcp.NewToolResultError("cannot generate confirmation token"), nil
	}
	token := hex.EncodeToString(random[:])
	g.mu.Lock()
	now := g.now()
	for key, entry := range g.pending {
		if !now.Before(entry.expires) {
			delete(g.pending, key)
		}
	}
	if len(g.pending) >= 1000 {
		g.mu.Unlock()
		return mcp.NewToolResultError("too many pending drafts; wait for expiry"), nil
	}
	expires := now.Add(confirmTimeout)
	g.pending[token] = pendingWrite{owner: owner, expires: expires, execute: execute}
	g.mu.Unlock()
	preview := strings.Join(append([]string{title, why}, fields...), "\n\n")
	data := map[string]any{"pending": true, "token": token, "expires_at": expires.UTC().Format(time.RFC3339), "preview": preview}
	return mcp.NewToolResultStructured(data, fmt.Sprintf("Nothing written. Show this draft to the user and wait for their explicit approval in a new message before calling confirm_pending. A token is not proof of human approval.\n\n%s\n\nToken: %s\nExpires: %s", preview, token, data["expires_at"])), nil
}

func (g *writeGate) confirm(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !req.GetBool("confirmed", false) {
		return mcp.NewToolResultError("confirmed must be true, only after the user explicitly approves the displayed draft"), nil
	}
	token := req.GetString("token", "")
	g.mu.Lock()
	entry, ok := g.pending[token]
	if !ok || entry.owner != sessionOwner(ctx) {
		g.mu.Unlock()
		return mcp.NewToolResultError("invalid token for this session"), nil
	}
	delete(g.pending, token) // Consume atomically before any network write, even if it fails.
	expired := !g.now().Before(entry.expires)
	g.mu.Unlock()
	if expired {
		return mcp.NewToolResultError("draft expired; prepare a new draft and obtain approval again"), nil
	}
	return entry.execute()
}

func (g *writeGate) register(s *server.MCPServer) {
	s.AddTool(mcp.NewTool("confirm_pending",
		mcp.WithDescription("Execute the exact stored draft once. Only call after displaying its preview and receiving explicit user approval in a subsequent message. The token alone is not approval. Tokens expire after ten minutes or server restart and are session-bound. Never retry a failed write automatically."),
		mcp.WithString("token", mcp.Required()), mcp.WithBoolean("confirmed", mcp.Required()),
		mcp.WithReadOnlyHintAnnotation(false), mcp.WithDestructiveHintAnnotation(true), mcp.WithIdempotentHintAnnotation(false)), g.confirm)
	s.AddTool(mcp.NewTool("diagnose_confirmation",
		mcp.WithDescription("Report negotiated confirmation capabilities without accessing Redmine. Set probe=true to test a harmless native elicitation; decline may come from client policy, not the human. Never writes or creates a pending action."),
		mcp.WithBoolean("probe"), mcp.WithReadOnlyHintAnnotation(true), mcp.WithDestructiveHintAnnotation(false)),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			data := map[string]any{"elicitation_advertised": clientSupportsElicitation(ctx), "auto_write": autoWriteEnabled(), "draft_supported": true, "probe_requested": req.GetBool("probe", false)}
			if sess, ok := server.ClientSessionFromContext(ctx).(server.SessionWithClientInfo); ok {
				data["client"] = sess.GetClientInfo()
				data["capabilities"] = sess.GetClientCapabilities()
			}
			if req.GetBool("probe", false) {
				if result := requestConfirmation(ctx, s, "Confirmation diagnostic (no Redmine write)", "This only tests whether the client can display a form and return your answer.", nil); result != nil {
					data["probe_result"] = result
				} else {
					data["probe_result"] = "accepted with confirm=true"
				}
			}
			return mcp.NewToolResultJSON(data)
		})
}
