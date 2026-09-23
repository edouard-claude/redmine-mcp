package tools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edouard-claude/redmine-mcp/internal/redmine"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func request(args map[string]any) mcp.CallToolRequest {
	var req mcp.CallToolRequest
	req.Params.Arguments = args
	return req
}

type namedSession struct {
	plainSession
	id string
}

func (s namedSession) SessionID() string { return s.id }

func TestPendingLifecycle(t *testing.T) {
	t.Setenv("REDMINE_AUTO_WRITE", "")
	s := server.NewMCPServer("test", "0")
	ctx := s.WithContext(context.Background(), plainSession{})
	for _, scenario := range []string{"once", "expired", "wrong_session", "unconfirmed", "failed_write"} {
		t.Run(scenario, func(t *testing.T) {
			g := newWriteGate()
			now := time.Now()
			g.now = func() time.Time { return now }
			var calls atomic.Int32
			result, err := g.run(ctx, s, request(nil), "Title", "Why", []string{"Content"}, func() (*mcp.CallToolResult, error) {
				calls.Add(1)
				if scenario == "failed_write" {
					return mcp.NewToolResultError("network error"), nil
				}
				return mcp.NewToolResultText("done"), nil
			})
			if err != nil || result.IsError || calls.Load() != 0 {
				t.Fatal("draft must not write", result, err)
			}
			token := result.StructuredContent.(map[string]any)["token"].(string)
			req := request(map[string]any{"token": token, "confirmed": true})
			switch scenario {
			case "expired":
				now = now.Add(confirmTimeout)
			case "wrong_session":
				other := s.WithContext(context.Background(), namedSession{id: "other"})
				r, _ := g.confirm(other, req)
				if !r.IsError {
					t.Fatal("cross-session confirmation allowed")
				}
			case "unconfirmed":
				r, _ := g.confirm(ctx, request(map[string]any{"token": token}))
				if !r.IsError {
					t.Fatal("confirmation was not required")
				}
			}
			var wg sync.WaitGroup
			for i := 0; i < 20; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); g.confirm(ctx, req) }()
			}
			wg.Wait()
			want := int32(1)
			if scenario == "expired" {
				want = 0
			}
			if calls.Load() != want {
				t.Fatalf("writes=%d, want %d", calls.Load(), want)
			}
			r, _ := g.confirm(ctx, req)
			if !r.IsError {
				t.Fatal("token replay accepted")
			}
		})
	}
}

func TestNativeRefusalNeverCreatesDraft(t *testing.T) {
	t.Setenv("REDMINE_AUTO_WRITE", "")
	for _, action := range []mcp.ElicitationResponseAction{mcp.ElicitationResponseActionDecline, mcp.ElicitationResponseActionCancel} {
		s := server.NewMCPServer("test", "0", server.WithElicitation())
		sess := &elicitSession{result: &mcp.ElicitationResult{ElicitationResponse: mcp.ElicitationResponse{Action: action}}}
		g := newWriteGate()
		result, _ := g.run(s.WithContext(context.Background(), sess), s, request(nil), "Title", "Why", nil, func() (*mcp.CallToolResult, error) { t.Fatal("unexpected write"); return nil, nil })
		if !result.IsError || len(g.pending) != 0 || sess.calls != 1 {
			t.Fatal("refusal must abort without fallback")
		}
	}
}

func TestDraftOverridesAutoWrite(t *testing.T) {
	t.Setenv("REDMINE_AUTO_WRITE", "1")
	s := server.NewMCPServer("test", "0")
	g := newWriteGate()
	r, _ := g.run(s.WithContext(context.Background(), plainSession{}), s, request(map[string]any{"confirmation_mode": "draft"}), "Title", "Why", nil, func() (*mcp.CallToolResult, error) { t.Fatal("draft wrote despite explicit mode"); return nil, nil })
	if r.IsError || len(g.pending) != 1 {
		t.Fatal("expected draft")
	}
}

func TestRegisteredCommentDraft(t *testing.T) {
	t.Setenv("REDMINE_AUTO_WRITE", "")
	var calls atomic.Int32
	var body string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "PUT" || r.URL.Path != "/journals/42.json" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	t.Setenv("REDMINE_URL", api.URL)
	t.Setenv("REDMINE_API_KEY", "test")
	client, err := redmine.NewClient()
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("test", "0")
	RegisterAll(s, client)
	for _, name := range []string{"create_issue", "update_issue", "update_comment", "create_user", "add_project_member", "add_group_user"} {
		if _, ok := s.GetTool(name).Tool.InputSchema.Properties["confirmation_mode"]; !ok {
			t.Fatalf("missing draft mode on %s", name)
		}
	}
	ctx := s.WithContext(context.Background(), plainSession{})
	notes := strings.Repeat("é", 2000)
	args := map[string]any{"journal_id": 42, "notes": notes, "change_summary": "Replace comment"}
	draft, err := s.GetTool("update_comment").Handler(ctx, request(args))
	if err != nil || draft.IsError || calls.Load() != 0 {
		t.Fatal("draft reached API", err, draft)
	}
	data := draft.StructuredContent.(map[string]any)
	if !strings.Contains(data["preview"].(string), notes) {
		t.Fatal("preview truncated")
	}
	args["notes"] = "changed after draft"
	confirm := request(map[string]any{"token": data["token"], "confirmed": true})
	result, err := s.GetTool("confirm_pending").Handler(ctx, confirm)
	if err != nil || result.IsError || calls.Load() != 1 || !strings.Contains(body, notes) {
		t.Fatal("stored payload not executed", err, result)
	}
	s.GetTool("confirm_pending").Handler(ctx, confirm)
	if calls.Load() != 1 {
		t.Fatal("replayed write")
	}
	diagnostic, err := s.GetTool("diagnose_confirmation").Handler(ctx, request(map[string]any{"probe": true}))
	if err != nil || diagnostic.IsError || calls.Load() != 1 {
		t.Fatal("diagnostic reached API")
	}
}

func TestDiagnosticProbesEvenWithAutoWrite(t *testing.T) {
	t.Setenv("REDMINE_AUTO_WRITE", "1")
	s := server.NewMCPServer("test", "0", server.WithElicitation())
	newWriteGate().register(s)
	sess := &elicitSession{result: accepted(map[string]any{"confirm": true})}
	result, err := s.GetTool("diagnose_confirmation").Handler(s.WithContext(context.Background(), sess), request(map[string]any{"probe": true}))
	if err != nil || result.IsError || sess.calls != 1 {
		t.Fatal("diagnostic must really probe", err, result)
	}
}

func TestDraftRejectsInvalidModeAndMissingSession(t *testing.T) {
	t.Setenv("REDMINE_AUTO_WRITE", "")
	s := server.NewMCPServer("test", "0")
	for _, mode := range []string{"invalid", "draft"} {
		g := newWriteGate()
		result, _ := g.run(context.Background(), s, request(map[string]any{"confirmation_mode": mode}), "Title", "Why", nil, func() (*mcp.CallToolResult, error) { t.Fatal("unexpected write"); return nil, nil })
		if !result.IsError || len(g.pending) != 0 {
			t.Fatal("must reject invalid draft")
		}
	}
}
