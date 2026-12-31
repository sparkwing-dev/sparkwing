// Package wingwire defines JSON data shared by the local controller HTTP API,
// admission clients, and queue views. HTTP transport and peer authentication live
// in the controller and client implementations.
package wingwire

import (
	"encoding/base64"
)

// BuildIdentity changes when two builds can no longer work together. It lets
// source and installed builds compiled from the same protocol implementation
// recognize each other even when their display versions differ.
const BuildIdentity = "wingwire-v4-durable-http-host-only"

// NodeHostParticipant is the [AdmissionRequest].RunID of the lease a node of
// runID takes for its own host capacity.
func NodeHostParticipant(runID, nodeID string) HolderRef {
	return HolderRef(runID + "/node-host/" + base64.RawURLEncoding.EncodeToString([]byte(nodeID)))
}
