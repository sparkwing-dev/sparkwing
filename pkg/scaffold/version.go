// Package scaffold exposes constants shared between the
// `sparkwing pipeline new` scaffolder and the tooling that checks the scaffold.
package scaffold

// FallbackSDKVersion is the published Go SDK release pinned by new pipelines.
// Engine releases retain this pin until a separately published SDK changes it.
const FallbackSDKVersion = "v0.5.0"
