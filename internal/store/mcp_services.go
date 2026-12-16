package store

import "slices"

const (
	// MCPServiceDots is the ChatGPT connector's service label.
	MCPServiceDots = "dots"
	// MCPServiceDuet is the Claude app / claude.ai connector's service label.
	MCPServiceDuet = "duet"
	// MCPServiceMuse is the Muse connector service label.
	MCPServiceMuse = "muse"
	// MCPServicePickle is the Pickle connector service label.
	MCPServicePickle = "pickle"
)

// mcpServices is the closed list of MCP service labels. Registration:
// 1. Add the constant and the list entry here.
// 2. Add its identity rule (hk 9218).
// 3. Add a row to docs/mcp.md.
var mcpServices = []string{MCPServiceDots, MCPServiceDuet, MCPServiceMuse, MCPServicePickle}

// MCPServices returns the closed list of MCP service labels, sorted.
func MCPServices() []string {
	out := slices.Clone(mcpServices)
	slices.Sort(out)
	return out
}

// ValidMCPService reports whether s is one registered MCP service label.
func ValidMCPService(s string) bool {
	return slices.Contains(mcpServices, s)
}
