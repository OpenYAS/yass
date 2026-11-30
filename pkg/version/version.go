// Package version defines YASS release, capability, and IPC version metadata.
package version

// Version constants shared across the YASS library facade, yassd daemon, and IPC gateway.
const (
	// SDK is the current YASS semantic version (must match third_party/yass/VERSION).
	SDK = "0.3.0-alpha.1"
	// CapabilityAPI matches capability.APIVersion.
	CapabilityAPI = "1.0"
	// IPCProtocol describes the local HTTP-over-UNIX-socket contract revision.
	IPCProtocol = "1.1"
)

// Info describes the active YASS runtime version surface.
type Info struct {
	SDKVersion           string `json:"sdk_version"`
	CapabilityAPIVersion string `json:"capability_api_version"`
	IPCProtocolVersion   string `json:"ipc_protocol_version"`
}

// Current returns the compiled YASS version descriptor.
func Current() Info {
	return Info{
		SDKVersion:           SDK,
		CapabilityAPIVersion: CapabilityAPI,
		IPCProtocolVersion:   IPCProtocol,
	}
}
