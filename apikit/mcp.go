package apikit

type MCP struct {
	URL       string    `json:"url"`
	Transport string    `json:"transport"`
	Auth      string    `json:"auth"`
	Tools     []MCPTool `json:"tools"`
}

type MCPTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}
