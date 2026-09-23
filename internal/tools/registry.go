package tools

import (
	"github.com/edouard-claude/redmine-mcp/internal/redmine"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterAll registers all MCP tools on the server.
func RegisterAll(s *server.MCPServer, client *redmine.Client) {
	gate := newWriteGate()
	gate.register(s)
	registerGetIssue(s, client)
	registerSearchIssues(s, client)
	registerGetComments(s, client)
	registerGetSubtasks(s, client)
	registerGetAttachments(s, client)
	registerDownloadAttachment(s, client)
	registerListProjects(s, client)
	registerSearchUsers(s, client)
	registerListRoles(s, client)
	registerListGroups(s, client)
	registerListProjectMembers(s, client)
	registerCreateIssue(s, client, gate)
	registerUpdateIssue(s, client, gate)
	registerUpdateComment(s, client, gate)
	registerCreateUser(s, client, gate)
	registerAddProjectMember(s, client, gate)
	registerAddGroupUser(s, client, gate)
}
