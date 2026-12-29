package runtimehost

import "github.com/web-casa/divemakeup/internal/ipc"

// CLIBridgeProbeResponse reports probe results for one official CLI bridge agent.
// Defined in runtimehost because internal/ipc exposes CLIBridgeRequest/CLIBridgeResponse only.
type CLIBridgeProbeResponse struct {
	SupportedOnBuild bool                     `json:"supported_on_build"`
	Agent            ipc.CLIBridgeAgentStatus `json:"agent"`
	ErrorText        string                   `json:"error_text,omitempty"`
}

// CLIBridgeTurnRequest carries a single bounded read-only CLI bridge turn request.
type CLIBridgeTurnRequest struct {
	AgentID          string `json:"agent_id"`
	ModelID          string `json:"model_id,omitempty"`
	Prompt           string `json:"prompt"`
	ImagePNG         []byte `json:"image_png,omitempty"`
	ImageSHA256      string `json:"image_sha256,omitempty"`
	AllowTier2OptIn  bool   `json:"allow_tier2_opt_in,omitempty"`
	PrivacyCertified bool   `json:"privacy_certified,omitempty"`
	RequestTag       string `json:"request_tag,omitempty"`
}

// CLIBridgeTurnResponse returns sanitized results for one CLI bridge turn.
type CLIBridgeTurnResponse struct {
	SupportedOnBuild bool   `json:"supported_on_build"`
	ReplyText        string `json:"reply_text,omitempty"`
	ModelUsed        string `json:"model_used,omitempty"`
	RequestTag       string `json:"request_tag,omitempty"`
	ErrorText        string `json:"error_text,omitempty"`
}
