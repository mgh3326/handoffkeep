package store

import "slices"

// LaneDiscussion is the built-in lane for MCP discussion tasks. These tasks
// are kept out of owner-lane dots_note notifications.
const LaneDiscussion = "discussion"

// LaneAgentRequests is the built-in lane of every request to an outside agent;
// target_service says whose a request is (hk 11631).
const LaneAgentRequests = "agent-requests"

const (
	// MCPServiceDots is the ChatGPT connector's service label.
	MCPServiceDots = "dots"
	// MCPServiceDuet is the Claude app connector's service label.
	MCPServiceDuet = "duet"
	// MCPServiceMuse is the Muse connector service label.
	MCPServiceMuse = "muse"
	// MCPServicePickle is the Pickle connector service label.
	MCPServicePickle = "pickle"
	// MCPServiceGemini is the Gemini connector service label.
	MCPServiceGemini = "gemini"
)

// mcpServices is the closed list of MCP service labels. Registration:
// 1. Add the constant and the list entry here.
// 2. Add its identity rule (hk 9218).
// 3. Add a row to docs/mcp.md.
var mcpServices = []string{MCPServiceDots, MCPServiceDuet, MCPServiceMuse, MCPServicePickle, MCPServiceGemini}

// MCPServices returns the closed list of MCP service labels, in registration
// order.
func MCPServices() []string {
	return slices.Clone(mcpServices)
}

// ValidMCPService reports whether s is one registered MCP service label.
func ValidMCPService(s string) bool {
	return slices.Contains(mcpServices, s)
}
